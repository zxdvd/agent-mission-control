package ledger_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestArtifactRegistrationIsDurableAndWorkCountsOnlyOutputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	app, closeDB := appAt(t, path)
	work := request(t, app, http.MethodPost, "/work", `{"title":"Improve search"}`, http.StatusCreated)
	workID := work["id"].(string)
	a := request(t, app, http.MethodPost, "/artifacts", `{"uri":"https://gitlab.example.org/search/backend/-/merge_requests/128?from=queue","work_id":"`+workID+`"}`, http.StatusCreated)
	id := a["id"].(string)
	b := request(t, app, http.MethodPost, "/artifacts", `{"uri":"https://gitlab.example.org/search/backend/-/merge_requests/128#notes"}`, http.StatusOK)
	if a["uri"] != "https://gitlab.example.org/search/backend/-/merge_requests/128" || a["project"] != "search/backend" {
		t.Fatalf("registration corrupted the provider's canonical URI or project: %v", a)
	}
	if b["id"] != id || b["management_mode"] != "tracked" || b["sync_status"] != "pending_initial_sync" {
		t.Fatalf("re-registration changed identity or management: %v", b)
	}
	request(t, app, http.MethodPost, "/artifacts", `{"uri":"https://example.org/notes","work_id":"`+workID+`","relation":"reference"}`, http.StatusCreated)
	closeDB()
	app, closeDB = appAt(t, path)
	defer closeDB()
	detail := request(t, app, http.MethodGet, "/work/"+workID, "", http.StatusOK)
	if got := detail["delivery"].(map[string]any)["total"]; got != float64(1) {
		t.Fatalf("counted reference as code output: %v", detail)
	}
	found := request(t, app, http.MethodGet, "/artifacts/"+id, "", http.StatusOK)
	if found["id"] != id {
		t.Fatalf("restarted app returned wrong artifact: %v", found)
	}
}

func appAt(t *testing.T, path string) (http.Handler, func()) {
	t.Helper()
	r, db := openApp(t, path)
	return r, func() { db.Close() }
}

func openApp(t *testing.T, path string) (http.Handler, *sql.DB) {
	t.Helper()
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	ledger.Register(r, db)
	mission.Register(r, db)
	execution.Register(r, db)
	return r, db
}

func request(t *testing.T, app http.Handler, method, path, body string, want int) map[string]any {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s got %d, wanted %d: %s", method, path, w.Code, want, w.Body)
	}
	var result map[string]any
	if w.Body.Len() != 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
	}
	return result
}

func TestHistoricalReviewAndDeploymentCoverActualVersionsAndTargets(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	work := request(t, app, http.MethodPost, "/work", `{"title":"Ship the product"}`, http.StatusCreated)
	workID := work["id"].(string)
	artifactA := createMR(t, app, 128, workID)
	artifactB := createMR(t, app, 129, workID)
	observe(t, db, artifactA, ledger.Observation{CanonicalKey: "gitlab:https://gitlab.example.org/9!128", ObservedAt: "2026-12-01T12:00:00Z", Snapshot: json.RawMessage(`{"revision":"sha1","base_revision":"base1","merge":"open"}`)})
	review := request(t, app, http.MethodPost, "/verifications", `{"target":"`+artifactA+`","kind":"independent_review","independence":"reported","verdict":"passed","summary":"A complete review","subject":{"revision":"sha1","base_revision":"base1","scope":"full_diff"}}`, http.StatusCreated)
	if got := delivery(t, app, artifactA, "production")["verification"]; got != "passed" {
		t.Fatalf("the exact review was not shown as applicable: %v", got)
	}
	observe(t, db, artifactA, ledger.Observation{ObservedAt: "2026-12-01T12:00:01Z", Snapshot: json.RawMessage(`{"revision":"sha2","base_revision":"base1","merge":"merged"}`)})
	if got := delivery(t, app, artifactA, "production")["verification"]; got != "historical" {
		t.Fatalf("a passed review leaked across versions: %v", got)
	}
	history := request(t, app, http.MethodGet, "/verifications/"+review["id"].(string), "", http.StatusOK)
	if history["applicability"] != "historical" || history["verdict"] != "passed" {
		t.Fatalf("historical evidence was lost or changed: %v", history)
	}
	deployment := `{"kind":"deployment","target_refs":["` + artifactA + `"],"source_work":"` + workID + `","environment":"production","summary":"First artifact shipped","evidence_refs":["https://example.org/pipeline/1"],"observed_at":"2026-12-01T12:01:00Z","verdict":"confirmed","request_id":"first-deploy"}`
	first := request(t, app, http.MethodPost, "/verifications", deployment, http.StatusCreated)
	if retry := request(t, app, http.MethodPost, "/verifications", deployment, http.StatusOK); retry["id"] != first["id"] {
		t.Fatalf("deployment retry did not return the same evidence: %v", retry)
	}
	if got := delivery(t, app, artifactA, "production")["deployment"]; got != "confirmed" {
		t.Fatalf("confirmed result was missing: %v", got)
	}
	if got := delivery(t, app, artifactB, "production")["deployment"]; got != "unconfirmed" {
		t.Fatalf("confirmation spread to uncovered artifact: %v", got)
	}
	if got := delivery(t, app, artifactA, "staging")["deployment"]; got != "unconfirmed" {
		t.Fatalf("confirmation spread to the wrong environment: %v", got)
	}
	request(t, app, http.MethodPost, "/verifications", `{"kind":"deployment","target_refs":["`+artifactA+`"],"environment":"production","summary":"Rollback confirmed","evidence_refs":["https://example.org/pipeline/2"],"observed_at":"2026-12-01T12:02:00Z","verdict":"rolled_back"}`, http.StatusCreated)
	request(t, app, http.MethodPost, "/verifications", strings.ReplaceAll(strings.ReplaceAll(deployment, "12:01:00Z", "12:00:59Z"), "first-deploy", "late-deploy"), http.StatusCreated)
	got := delivery(t, app, artifactA, "production")
	if got["deployment"] != "rolled_back" || got["ever_deployed"] != true {
		t.Fatalf("late record overwrote rollback or lost history: %v", got)
	}
}

func TestAuthoritativeIdentityKeepsLinksEvidenceAndLatestFacts(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	work := request(t, app, http.MethodPost, "/work", `{"title":"Search repair"}`, http.StatusCreated)
	workID := work["id"].(string)
	oldID := createMR(t, app, 256, workID)
	request(t, app, http.MethodPatch, "/artifacts/"+oldID, `{"labels_add":["focus"]}`, http.StatusOK)
	verify := request(t, app, http.MethodPost, "/verifications", `{"target":"`+oldID+`","kind":"test","verdict":"passed","summary":"Search regression test"}`, http.StatusCreated)
	attention := request(t, app, http.MethodPost, "/attentions", fmt.Sprintf(`{"target_type":"artifact","target_id":%q,"question":"Retain the compatibility fallback?","evidence_refs":[%q]}`, oldID, oldID), http.StatusCreated)
	attentionPath := "/attentions/" + attention["id"].(string)
	plan := request(t, app, http.MethodPost, "/plans", `{"period_start":"2026-12-01","period_end":"2026-12-07"}`, http.StatusCreated)
	entriesPath := "/plans/" + plan["id"].(string) + "/entries"
	entry := request(t, app, http.MethodPost, entriesPath, fmt.Sprintf(`{"target_type":"artifact","target_id":%q}`, oldID), http.StatusCreated)
	update := request(t, app, http.MethodPost, "/updates", fmt.Sprintf(`{"target_type":"artifact","target_id":%q,"kind":"fact","summary":"Search regression test passed","evidence_refs":[%q]}`, oldID, oldID), http.StatusCreated)
	newer := request(t, app, http.MethodPost, "/artifacts", `{"uri":"https://gitlab.example.org/renamed/backend/-/merge_requests/256"}`, http.StatusCreated)
	newID := newer["id"].(string)
	key := "gitlab:https://gitlab.example.org/9!256"
	observe(t, db, newID, ledger.Observation{CanonicalKey: key, ObservedAt: "2026-12-01T12:10:00Z", Snapshot: json.RawMessage(`{"revision":"sha2","merge":"merged"}`)})
	observe(t, db, oldID, ledger.Observation{CanonicalKey: key, ObservedAt: "2026-12-01T12:00:00Z", Snapshot: json.RawMessage(`{"revision":"sha1","merge":"open"}`)})
	observe(t, db, newID, ledger.Observation{Status: "error", Error: "SCM connection timed out", ObservedAt: "2026-12-01T12:11:00Z"})
	got := request(t, app, http.MethodGet, "/artifacts/"+oldID, "", http.StatusOK)
	if got["id"] != newID || got["sync_status"] != "error" || got["delivery"].(map[string]any)["merge"] != "merged" || got["labels"].([]any)[0] != "focus" {
		t.Fatalf("identity merge or failed polling lost data: %v", got)
	}
	work = request(t, app, http.MethodGet, "/work/"+workID, "", http.StatusOK)
	if work["delivery"].(map[string]any)["total"] != float64(1) || work["artifacts"].([]any)[0].(map[string]any)["artifact_id"] != newID {
		t.Fatalf("work relationship was not preserved: %v", work)
	}
	verify = request(t, app, http.MethodGet, "/verifications/"+verify["id"].(string), "", http.StatusOK)
	if verify["target"] != newID {
		t.Fatalf("evidence relationship was not preserved: %v", verify)
	}
	request(t, app, http.MethodPatch, attentionPath, `{"expected_revision":1,"context":"A stale edit"}`, http.StatusConflict)
	attention = request(t, app, http.MethodPatch, attentionPath, `{"expected_revision":2,"context":"Checked the redirected evidence"}`, http.StatusOK)
	if attention["target_id"] != newID || attention["evidence_refs"].([]any)[0] != oldID {
		t.Fatalf("attention did not retain redirectable historical evidence: %v", attention)
	}
	currentEntry := request(t, app, http.MethodGet, entriesPath+"/"+entry["id"].(string), "", http.StatusOK)
	if currentEntry["target_id"] != newID || currentEntry["revision"] != float64(2) {
		t.Fatalf("rollup entry did not follow the redirect: %v", currentEntry)
	}
	updates := request(t, app, http.MethodGet, "/updates?target_type=artifact&target_id="+oldID, "", http.StatusOK)["items"].([]any)
	if len(updates) != 1 || updates[0].(map[string]any)["id"] != update["id"] || updates[0].(map[string]any)["target_id"] != newID {
		t.Fatalf("updates could not be looked up by the original artifact ID: %v", updates)
	}
	newUpdate := request(t, app, http.MethodPost, "/updates", fmt.Sprintf(`{"target_type":"artifact","target_id":%q,"summary":"Checked the new artifact snapshot"}`, oldID), http.StatusCreated)
	if newUpdate["target_id"] != newID {
		t.Fatalf("fresh writes following the old reference did not use the canonical ID: %v", newUpdate)
	}
}

func TestBulkWorkReportsRevisionConflictsPerItem(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	work := request(t, app, http.MethodPost, "/work", `{"title":"Search repair","outcome":"Results arrive quickly"}`, http.StatusCreated)
	id := work["id"].(string)
	changes := `[{"id":"` + id + `","expected_revision":1,"phase":"development"},{"id":"` + id + `","expected_revision":1,"status":"cancelled"}]`
	result := request(t, app, http.MethodPost, "/work/bulk", changes, http.StatusOK)
	items := result["items"].([]any)
	if items[0].(map[string]any)["ok"] != true || items[1].(map[string]any)["error"].(map[string]any)["code"] != "conflict" {
		t.Fatalf("unexpected item outcomes: %v", result)
	}
	got := request(t, app, http.MethodGet, "/work/"+id, "", http.StatusOK)
	if got["phase"] != "development" || got["status"] != "open" || got["outcome"] != "Results arrive quickly" {
		t.Fatalf("accepted patch did not preserve unrelated fields: %v", got)
	}
}

func createMR(t *testing.T, app http.Handler, number int, workID string) string {
	t.Helper()
	body := fmt.Sprintf(`{"uri":"https://gitlab.example.org/search/backend/-/merge_requests/%d","work_id":%q}`, number, workID)
	return request(t, app, http.MethodPost, "/artifacts", body, http.StatusCreated)["id"].(string)
}

func delivery(t *testing.T, app http.Handler, id, environment string) map[string]any {
	t.Helper()
	a := request(t, app, http.MethodGet, "/artifacts/"+id+"?environment="+environment, "", http.StatusOK)
	return a["delivery"].(map[string]any)
}

func observe(t *testing.T, db *sql.DB, id string, o ledger.Observation) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := ledger.Observe(ctx, tx, id, o); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
