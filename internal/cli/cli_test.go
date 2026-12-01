package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/cli"
)

func invoke(t *testing.T, input string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Run(t.Context(), args, strings.NewReader(input), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestDoctorUsesHTTPAndReportsServerErrors(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "local-token")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/doctor" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer local-token" {
			t.Error("missing configured authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":{"code":"database_unavailable","message":"database is unavailable"}}`)
	}))
	defer server.Close()
	code, stdout, stderr := invoke(t, "", "--server", server.URL, "doctor", "--json")
	if code != 1 || stderr != "" || !json.Valid([]byte(stdout)) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var response struct {
		Error struct{ Code string }
	}
	if err := json.Unmarshal([]byte(stdout), &response); err != nil || response.Error.Code != "database_unavailable" {
		t.Fatalf("lost server error: %q", stdout)
	}
}

func TestArtifactRegistrationStreamsBatchResultsAndReturnsPartialFailure(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/artifacts":
			if r.Method != "POST" {
				t.Errorf("method=%s", r.Method)
			}
			var payload struct {
				URI, Title string
				WorkID     string `json:"work_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if payload.URI != "https://example.com/a" || payload.Title != "Spec" || payload.WorkID != "W-23" {
				t.Errorf("wrong registration %+v", payload)
			}
			io.WriteString(w, `{"id":"A-12"}`)
		case "/api/v1/artifacts/bulk":
			if r.Method != "POST" {
				t.Errorf("method=%s", r.Method)
			}
			var payload []struct{ URI string }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if len(payload) != 2 || payload[0].URI != "https://example.com/a" || payload[1].URI != "invalid" {
				t.Errorf("wrong batch %+v", payload)
			}
			io.WriteString(w, `{"items":[{"index":0,"ok":true,"data":{"id":"A-12"}},{"index":1,"ok":false,"error":{"code":"invalid_uri","message":"an absolute URI is required"}}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	code, stdout, stderr := invoke(t, "", "artifact", "add", "https://example.com/a", "--title", "Spec", "--work", "W-23", "--server="+server.URL, "--json")
	if code != 0 || stdout != "{\"id\":\"A-12\"}\n" || stderr != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = invoke(t, `[{"uri":"https://example.com/a"},{"uri":"invalid"}]`, "artifact", "add", "--input", "-", "--server", server.URL, "--json")
	if code != 3 || !json.Valid([]byte(stdout)) || !strings.Contains(stdout, "invalid_uri") || stderr != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestCheckpointKeepsTheInjectedContextBoundToItsServer(t *testing.T) {
	machineCalls := 0
	machine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		machineCalls++
		if r.Method != "POST" || r.URL.Path != "/api/v1/checkpoint" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("X-PMC-Execution-Context") != "run-A-context" || r.Header.Get("Authorization") != "Bearer runtime-token" {
			t.Error("missing machine credentials")
		}
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if string(payload["summary"]) != `"Checked the service"` || string(payload["next"]) != `"Recheck"` || string(payload["after"]) != `"10m"` || payload["run_id"] != nil {
			t.Errorf("unexpected checkpoint input %+v", payload)
		}
		io.WriteString(w, `{"run_id":"R-A"}`)
	}))
	defer machine.Close()
	foreignCalls := 0
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignCalls++
		if r.URL.Path != "/api/v1/context" {
			t.Errorf("unexpected request to alternate server %s", r.URL)
		}
		if r.Header.Get("X-PMC-Execution-Context") != "" || r.Header.Get("Authorization") != "" {
			t.Error("transmitted machine credentials to a different server")
		}
		io.WriteString(w, `{"items":[]}`)
	}))
	defer foreign.Close()

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PMC_SERVER", machine.URL+"/")
	t.Setenv("PMC_EXECUTION_CONTEXT", "run-A-context")
	t.Setenv("PMC_API_TOKEN", "runtime-token")
	if code, out, errOut := invoke(t, "", "config", "set", "server", foreign.URL); code != 0 {
		t.Fatalf("config set exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if code, out, errOut := invoke(t, "", "checkpoint", "--summary", "Checked the service", "--next", "Recheck", "--after", "10m", "--json"); code != 0 || !strings.Contains(out, "R-A") {
		t.Fatalf("checkpoint exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if code, out, errOut := invoke(t, "", "--server", foreign.URL, "context", "--json"); code != 0 {
		t.Fatalf("context exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if code, out, errOut := invoke(t, "", "--server", foreign.URL, "checkpoint", "--summary", "Checked the service", "--json"); code != 2 || !strings.Contains(out, "execution_context_required") || errOut != "" {
		t.Fatalf("alternate checkpoint exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if machineCalls != 1 || foreignCalls != 1 {
		t.Fatalf("machine received %d calls, alternate server received %d calls", machineCalls, foreignCalls)
	}
}

func TestDecisionBatchIsOneAtomicRequestWithAnExplicitRevision(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/decisions/batch" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		var payload struct {
			RequestID string `json:"request_id"`
			Decisions []struct {
				ID       string `json:"attention_id"`
				Revision int    `json:"expected_revision"`
				State    string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.RequestID != "response-7" || len(payload.Decisions) != 2 ||
			payload.Decisions[0].ID != "N-7" || payload.Decisions[0].Revision != 2 || payload.Decisions[1].State != "withdrawn" {
			t.Errorf("unexpected decision request %+v", payload)
		}
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":{"code":"revision_conflict","message":"attention changed"},"current":{"id":"N-7","revision":3}}`)
	}))
	defer server.Close()

	code, stdout, stderr := invoke(t, `[{"attention_id":"N-7","expected_revision":2,"state":"resolved","answer":"Keep it"},{"attention_id":"N-8","expected_revision":1,"state":"withdrawn","reason":"No longer needed"}]`,
		"attention", "resolve", "--input", "-", "--request-id", "response-7", "--server", server.URL, "--json")
	if code != 1 || !strings.Contains(stdout, `"current":{"id":"N-7","revision":3}`) || stderr != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
