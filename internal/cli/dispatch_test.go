package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManagerDispatchSendsIndependentOnlyWhenRequested(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	for _, test := range []struct {
		name string
		flag string
		want string
	}{
		{name: "separate manual run", flag: "--independent", want: "true"},
		{name: "normal dispatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/runs" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				var payload map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if string(payload["target_kind"]) != `"manager"` || string(payload["target"]) != `"default"` ||
					string(payload["prompt"]) != `"Review the plan"` || string(payload["request_id"]) != `"plan-review-1"` {
					t.Errorf("unexpected Manager dispatch: %s", payload)
				}
				if got := string(payload["independent"]); got != test.want {
					t.Errorf("independent = %q, want %q", got, test.want)
				}
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, `{"id":"R-1"}`)
			}))
			defer server.Close()
			args := []string{"--server", server.URL, "run", "dispatch", "--manager", "default", "--prompt", "Review the plan", "--request-id", "plan-review-1", "--json"}
			if test.flag != "" {
				args = append(args, test.flag)
			}
			code, out, errOut := invoke(t, "", args...)
			if code != 0 || out != "{\"id\":\"R-1\"}\n" || errOut != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
			}
		})
	}
}

func TestManagerDispatchSendsProjectAndDirectoryOverride(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/runs" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var payload struct {
			ProjectID  string `json:"project_id"`
			CWD        string `json:"cwd"`
			Target     string `json:"target"`
			TargetKind string `json:"target_kind"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.ProjectID != "M_mobile" || payload.CWD != "/Users/test/other checkout" || payload.TargetKind != "manager" || payload.Target != "default" {
			t.Errorf("wrong project Manager dispatch: %+v", payload)
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"R_mobile","project_id":"M_mobile"}`)
	}))
	defer server.Close()
	code, stdout, stderr := invoke(t, "", "--server", server.URL, "run", "dispatch", "--manager", "default", "--project", "M_mobile",
		"--cwd", "/Users/test/other checkout", "--prompt", "Review build steps", "--json")
	if code != 0 || stdout != "{\"id\":\"R_mobile\",\"project_id\":\"M_mobile\"}\n" || stderr != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestScheduleAddWaitsForTheSelectedGitLabArtifact(t *testing.T) {
	checkModelCommands(t, []modelCommand{{
		name: "wait for GitLab merge", method: "POST", path: "/api/v1/schedules",
		args: []string{"schedule", "add", "--work", "W_release", "--when-gitlab-merged", "A_review"},
		body: `{"target_kind":"work","target":"W_release","when_gitlab_merged":"A_review"}`,
	}, {
		name: "project Manager requests Gerrit merge receipt", method: "POST", path: "/api/v1/schedules",
		args: []string{"schedule", "add", "--work", "W_release", "--when-gerrit-merged", "A_review", "--return-to-manager"},
		body: `{"target_kind":"work","target":"W_release","when_gerrit_merged":"A_review","return_to_manager":true}`,
	}})
}
