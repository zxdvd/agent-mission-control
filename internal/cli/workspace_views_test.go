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
		name, path, query, response string
		args                        []string
	}{
		{"plan adjustments", "/api/v1/activity", "category=planning&order=desc", `{"items":[]}`, []string{"activity", "--category", "planning", "--order", "desc"}},
		{"delivery coverage", "/api/v1/delivery/summary", "environment=production", `{"items":[]}`, []string{"delivery", "summary", "--environment", "production"}},
		{"open work desk", "/api/v1/overview/desk", "limit=3&offset=6&state=waiting", `{"items":[]}`, []string{"overview", "desk", "--state", "waiting", "--limit", "3", "--offset", "6"}},
		{"plan entries", "/api/v1/plans/P_123/entries", "cursor=PE_456&limit=3", `{"items":[]}`, []string{"plan", "entry", "list", "P_123", "--cursor", "PE_456", "--limit", "3"}},
		{"plan related missions", "/api/v1/missions", "after=M_456&limit=3&plan_id=P_123", `{"items":[]}`, []string{"mission", "list", "--plan-id", "P_123", "--cursor", "M_456", "--limit", "3"}},
		{"plan related projects", "/api/v1/missions", "kind=project&plan_id=P_123", `{"items":[]}`, []string{"project", "list", "--plan-id", "P_123"}},
		{"plan entry", "/api/v1/plans/P_123/entries/PE_456", "", `{"id":"PE_456","revision":2}`, []string{"plan", "entry", "get", "P_123", "PE_456"}},
		{"overview counts", "/api/v1/navigation/counts", "", `{"work":3,"attentions":1,"delivery":null,"delivery_coverage":"partial"}`, []string{"overview", "counts"}},
		{"health", "/api/v1/healthz", "", `{"status":"ok"}`, []string{"health"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != tc.path || r.URL.RawQuery != tc.query {
					t.Errorf("unexpected view request %s %s", r.Method, r.URL)
				}
				io.WriteString(w, tc.response)
			}))
			defer server.Close()
			code, stdout, stderr := invoke(t, "", append([]string{"--server", server.URL, "--json"}, tc.args...)...)
			if code != 0 || stdout != tc.response+"\n" || stderr != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}
