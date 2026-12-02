package ledger_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestEnvironmentObservationApplicabilityUsesTheTargetVersion(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	target := createMR(t, app, 1801, "")
	other := createMR(t, app, 1802, "")
	for _, artifactID := range []string{target, other} {
		observe(t, db, artifactID, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"merged","revision":"current-head","base_revision":"current-base"}`)})
	}
	for _, tc := range []struct {
		environment, uri, head, base, scope, want string
	}{
		{"staging", "", "old-head", "current-base", "health endpoint", "historical"},
		{"production", "", "current-head", "", "health endpoint", "current"},
		{"canary", "", "current-head", "other-base", "health endpoint", "historical"},
		{"preview", "", "", "", "", "unknown"},
		{"test", "", "current-head", "current-base", "", "partial"},
		{"matching-change", "https://gitlab.example.org/search/backend/-/merge_requests/1801?diff=split", "current-head", "current-base", "health endpoint", "current"},
		{"other-change", "https://gitlab.example.org/search/backend/-/merge_requests/1802", "current-head", "current-base", "health endpoint", "different_subject"},
		{"endpoint-only", "https://service.example.invalid/health", "current-head", "", "health endpoint", "unknown"},
	} {
		t.Run(tc.environment, func(t *testing.T) {
			body := fmt.Sprintf(`{"target":%q,"kind":"production_check","environment":%q,"verdict":"passed","summary":"Verified response behavior","subject":{"uri":%q,"revision":%q,"base_revision":%q,"scope":%q}}`, target, tc.environment, tc.uri, tc.head, tc.base, tc.scope)
			created := request(t, app, http.MethodPost, "/verifications", body, http.StatusCreated)
			result := request(t, app, http.MethodGet, "/verifications?target="+target+"&kind=production_check&environment="+tc.environment+"&limit=1", "", http.StatusOK)
			items := result["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("scoped observation missing: %v", result)
			}
			found := items[0].(map[string]any)
			detail := request(t, app, http.MethodGet, "/verifications/"+created["id"].(string), "", http.StatusOK)
			if found["id"] != created["id"] || found["applicability"] != tc.want || detail["applicability"] != tc.want || detail["verdict"] != "passed" {
				t.Fatalf("observation applicability should be %s with its recorded verdict preserved: list=%v detail=%v", tc.want, found, detail)
			}
		})
	}
}
