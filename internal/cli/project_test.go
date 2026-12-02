package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProjectCreateRecordsDefaultDirectory(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/missions" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var input struct {
			Title      string `json:"title"`
			Kind       string `json:"kind"`
			DefaultCWD string `json:"default_cwd"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input.Title != "Mobile build" || input.Kind != "project" || input.DefaultCWD != "/Users/test/Mobile build" {
			t.Errorf("unexpected project creation: %+v", input)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":"M_mobile","kind":"project","default_cwd":"/Users/test/Mobile build"}`)
	}))
	defer server.Close()
	code, stdout, stderr := invoke(t, "", "--server", server.URL, "project", "create", "--title", "Mobile build",
		"--default-cwd", "/Users/test/Mobile build", "--json")
	if code != 0 || stdout != "{\"id\":\"M_mobile\",\"kind\":\"project\",\"default_cwd\":\"/Users/test/Mobile build\"}\n" || stderr != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestProjectListGetAndDirectoryUpdate(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	type directoryEdit struct {
		DefaultCWD       *string `json:"default_cwd"`
		ExpectedRevision int     `json:"expected_revision"`
	}
	updated := make(chan directoryEdit, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/missions":
			if r.URL.Query().Get("kind") != "project" || r.URL.Query().Get("limit") != "2" {
				t.Errorf("project list sent a wrong filter: %s", r.URL.RawQuery)
			}
			io.WriteString(w, `{"items":[{"id":"M_mobile","kind":"project"}],"next_cursor":"M_later"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/missions/M_mobile":
			io.WriteString(w, `{"id":"M_mobile","kind":"project","default_cwd":"/old","revision":7}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/missions/M_goal":
			io.WriteString(w, `{"id":"M_goal","kind":"goal","revision":4}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/missions/M_mobile":
			var edit directoryEdit
			if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
				t.Error(err)
			}
			updated <- edit
			io.WriteString(w, `{"id":"M_mobile","kind":"project","revision":8}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	run := func(wantExit int, wantText string, args ...string) {
		t.Helper()
		code, stdout, stderr := invoke(t, "", append([]string{"--server", server.URL, "--json"}, args...)...)
		if code != wantExit || !strings.Contains(stdout, wantText) || stderr != "" {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
	run(0, `"next_cursor":"M_later"`, "project", "list", "--limit", "2")
	run(0, `"default_cwd":"/old"`, "project", "get", "M_mobile")
	run(0, `"revision":8`, "project", "update", "M_mobile", "--default-cwd", "/new project", "--expected-revision", "7")
	run(0, `"revision":8`, "project", "update", "M_mobile", "--clear-default-cwd")
	run(1, `"code":"not_a_project"`, "project", "get", "M_goal")
	run(1, `"code":"not_a_project"`, "project", "update", "M_goal", "--clear-default-cwd")
	run(1, `"code":"revision_conflict"`, "project", "update", "M_mobile", "--clear-default-cwd", "--expected-revision", "8")
	run(2, `"code":"invalid_arguments"`, "project", "update", "M_mobile", "--clear-default-cwd", "--default-cwd", "/ambiguous")
	if len(updated) != 2 {
		t.Fatalf("expected exactly two project mutations, got %d", len(updated))
	}
	first, second := <-updated, <-updated
	if first.DefaultCWD == nil || *first.DefaultCWD != "/new project" || second.DefaultCWD == nil ||
		*second.DefaultCWD != "" || first.ExpectedRevision != 7 || second.ExpectedRevision != 7 {
		t.Fatalf("wrong edits: %+v, %+v", first, second)
	}
}

func TestWorkProjectFlagsLinkAndListWork(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/work":
			if r.URL.Query().Get("mission_id") != "M_mobile" || r.URL.Query().Get("operational") != "waiting" {
				t.Errorf("incorrect list filters: %s", r.URL.RawQuery)
			}
			io.WriteString(w, `{"items":[{"id":"W_build","mission_id":"M_mobile"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/work", r.Method == http.MethodPatch && r.URL.Path == "/api/v1/work/W_build":
			var edit struct {
				MissionID *string `json:"mission_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
				t.Error(err)
			}
			want := "M_mobile"
			if r.Method == http.MethodPatch {
				want = ""
			}
			if edit.MissionID == nil || *edit.MissionID != want {
				t.Errorf("%s mission_id = %v, expected explicit %q", r.Method, edit.MissionID, want)
			}
			io.WriteString(w, `{"id":"W_build"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, args := range [][]string{
		{"work", "add", "--title", "Build mobile", "--project", "M_mobile"},
		{"work", "list", "--project", "M_mobile", "--operational", "waiting"},
		{"work", "update", "W_build", "--project=", "--expected-revision", "2"},
	} {
		code, stdout, stderr := invoke(t, "", append([]string{"--server", server.URL, "--json"}, args...)...)
		if code != 0 || !strings.Contains(stdout, `"id":"W_build"`) || stderr != "" {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
}
