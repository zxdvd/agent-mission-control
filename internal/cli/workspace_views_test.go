package cli_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkspaceFiltersAndDeliveryCoverageAreAvailableFromCLI(t *testing.T) {
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	for _, tc := range []struct {
		name, path, query string
		args              []string
	}{
		{"plan adjustments", "/api/v1/activity", "category=planning&order=desc", []string{"activity", "--category", "planning", "--order", "desc"}},
		{"delivery coverage", "/api/v1/delivery/summary", "environment=production", []string{"delivery", "summary", "--environment", "production"}},
		{"open work desk", "/api/v1/overview/desk", "limit=3&offset=6&state=waiting", []string{"overview", "desk", "--state", "waiting", "--limit", "3", "--offset", "6"}},
		{"plan entries", "/api/v1/plans/P_123/entries", "cursor=PE_456&limit=3", []string{"plan", "entry", "list", "P_123", "--cursor", "PE_456", "--limit", "3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != tc.path || r.URL.RawQuery != tc.query {
					t.Errorf("unexpected view request %s %s", r.Method, r.URL)
				}
				io.WriteString(w, `{"items":[]}`)
			}))
			defer server.Close()
			code, stdout, stderr := invoke(t, "", append([]string{"--server", server.URL, "--json"}, tc.args...)...)
			if code != 0 || stdout != "{\"items\":[]}\n" || stderr != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}
