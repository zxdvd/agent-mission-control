package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestFeishuPairingUsesTheServerAndRevisionGuards(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/feishu/status":
			io.WriteString(w, `{"configured":false,"enabled":false}`)
		case "GET /api/v1/feishu/bindings":
			io.WriteString(w, `{"items":[{"id":"F_fixture","label":"Local test chat","enabled":true,"revision":5}]}`)
		case "POST /api/v1/feishu/pairing":
			var fields map[string]any
			if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
				t.Error(err)
			}
			want := map[string]any{"label": "Local test chat", "profile": "codex", "cwd": "/work/fixture"}
			if !reflect.DeepEqual(fields, want) {
				t.Errorf("pairing fields = %#v, want %#v", fields, want)
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"command":"/pmc pair synthetic-only","expires_at":"2026-12-02T13:10:00Z"}`)
		case "PATCH /api/v1/feishu/bindings/F_fixture":
			var patch struct {
				Enabled  *bool `json:"enabled"`
				Revision int   `json:"revision"`
			}
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Error(err)
			}
			if patch.Enabled == nil || *patch.Enabled || patch.Revision != 5 {
				t.Errorf("wrong control fields: %+v", patch)
			}
			io.WriteString(w, `{"id":"F_fixture","enabled":false,"revision":6}`)
		case "DELETE /api/v1/feishu/bindings/F_fixture":
			if r.URL.Query().Get("revision") != "6" {
				t.Errorf("missing expected revision: %s", r.URL.RawQuery)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"status"}, `"enabled":false`},
		{[]string{"bindings"}, `"id":"F_fixture"`},
		{[]string{"pair", "--label", "Local test chat", "--profile", "codex", "--cwd", "/work/fixture"}, "/pmc pair synthetic-only"},
		{[]string{"update", "F_fixture", "--enabled=false", "--revision", "5"}, `"revision":6`},
		{[]string{"unbind", "F_fixture", "--revision", "6"}, "{}"},
	} {
		t.Run(test.args[0], func(t *testing.T) {
			args := append([]string{"--server", server.URL, "--json", "feishu"}, test.args...)
			code, out, errOut := invoke(t, "", args...)
			if code != 0 || errOut != "" || !json.Valid([]byte(out)) || !strings.Contains(out, test.want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
			}
		})
	}
}
