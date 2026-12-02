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
	"time"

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
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration,
		platform.WorkIdentifierMigration)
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
	// The synthetic provider includes an update timestamp in successful details.
	if o.Status != "error" && o.ExternalUpdatedAt == "" {
		o.ExternalUpdatedAt = o.ObservedAt
		if o.ExternalUpdatedAt == "" {
			o.ExternalUpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
	}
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

func TestDeliveryReadyUsesFreshExplicitEligibilityForMyArtifacts(t *testing.T) {
	t.Setenv("PMC_GITLAB_USER", "reviewer")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	ledger.Register(app, db, ledger.WithSCMCoverage(func(_ context.Context, provider string) (string, error) {
		if provider == "gerrit" {
			return "unconfigured", nil
		}
		return "confirmed", nil
	}))
	at := time.Now().UTC()
	ready := createMR(t, app, 31, "")
	stale := createMR(t, app, 32, "")
	review := createMR(t, app, 33, "")
	unknown := createMR(t, app, 34, "")
	for id, ob := range map[string]ledger.Observation{
		ready:   {Snapshot: json.RawMessage(`{"merge":"open","mergeability":"eligible","review":"approved","revision":"head"}`)},
		stale:   {ObservedAt: at.Add(-48 * time.Hour).Format(time.RFC3339Nano), Snapshot: json.RawMessage(`{"merge":"open","mergeability":"eligible","review":"approved","revision":"old"}`)},
		review:  {DiscoveryReasons: []string{"review_requested"}, Snapshot: json.RawMessage(`{"merge":"open","mergeability":"eligible","review":"pending","review_assignment":"assigned","review_assignment_account":"reviewer","revision":"head"}`)},
		unknown: {Snapshot: json.RawMessage(`{"merge":"open","review":"approved","revision":"head"}`)},
	} {
		observe(t, db, id, ob)
	}
	selected := request(t, app, http.MethodGet, "/delivery?view=ready&platform=gitlab&freshness=fresh", "", http.StatusOK)
	if items := selected["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != ready {
		t.Fatalf("ready included stale, unknown or another person's review: %v", selected)
	}
	pending := request(t, app, http.MethodGet, "/delivery?audience=review&view=pending", "", http.StatusOK)
	if items := pending["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != review {
		t.Fatalf("pending review should use its own audience: %v", pending)
	}
	empty := request(t, app, http.MethodGet, "/delivery?view=ready&platform=gerrit", "", http.StatusOK)
	if c := empty["coverage"].(map[string]any); c["state"] != "unconfigured" || c["confirmed_zero"] != false {
		t.Fatalf("missing SCM coverage claimed a confirmed zero: %v", empty)
	}
	partial := request(t, app, http.MethodGet, "/delivery?view=ready&platform=gitlab&project=no-match", "", http.StatusOK)
	if c := partial["coverage"].(map[string]any); c["state"] != "partial" || c["confirmed_zero"] != false {
		t.Fatalf("unknown and stale rows should keep a ready count unconfirmed: %v", partial)
	}
}

func TestReviewAppliesOnlyToRecordedSubjectAndCoveredScope(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	a := createMR(t, app, 201, "")
	b := createMR(t, app, 202, "")
	for _, id := range []string{a, b} {
		observe(t, db, id, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"open","revision":"same-head","base_revision":"same-base"}`)})
	}
	full := request(t, app, http.MethodPost, "/verifications", `{"target":"`+a+`","kind":"independent_review","independence":"verified","verdict":"passed","summary":"Reviewed one change","subject":{"uri":"https://gitlab.example.org/search/backend/-/merge_requests/201?diff=split","revision":"same-head","base_revision":"same-base","scope":"full_diff"}}`, http.StatusCreated)
	request(t, app, http.MethodPost, "/verifications/"+full["id"].(string)+"/targets/"+b, "", http.StatusOK)
	if got := delivery(t, app, a, "production")["verification"]; got != "passed" {
		t.Fatalf("the actual reviewed artifact lost its evidence: %v", got)
	}
	if got := delivery(t, app, b, "production")["verification"]; got != "unknown" {
		t.Fatalf("shared head and base made the wrong artifact pass: %v", got)
	}
	request(t, app, http.MethodPost, "/verifications", `{"target":"`+b+`","kind":"independent_review","independence":"verified","verdict":"passed","summary":"Reviewed SearchService.java","subject":{"revision":"same-head","base_revision":"same-base","scope":"module:search"}}`, http.StatusCreated)
	if got := delivery(t, app, b, "production")["verification"]; got != "partial" {
		t.Fatalf("module review was treated as full review: %v", got)
	}
}

func TestTakingOverTrackedArtifactDoesNotReplayResolvedFeedback(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	id := createMR(t, app, 45, "")
	providerTime := time.Now().Add(-time.Minute)
	stamp := func(delta time.Duration) string { return providerTime.Add(delta).Format(time.RFC3339Nano) }
	observe(t, db, id, ledger.Observation{ObservedAt: stamp(0 * time.Second), ExternalUpdatedAt: stamp(0 * time.Second), Snapshot: json.RawMessage(`{"merge":"open","revision":"head","feedback":[{"key":"note:42","kind":"comment","body":"Please add a test"}]}`)})
	observe(t, db, id, ledger.Observation{ObservedAt: stamp(1 * time.Second), ExternalUpdatedAt: stamp(1 * time.Second), Snapshot: json.RawMessage(`{"merge":"open","revision":"head","feedback":[]}`)})
	request(t, app, http.MethodPatch, "/artifacts/"+id, `{"management_mode":"managed","primary_followup_ref":"self"}`, http.StatusOK)
	pending := request(t, app, http.MethodGet, "/pending?target="+id, "", http.StatusOK)
	if len(pending["items"].([]any)) != 0 {
		t.Fatalf("taking over replayed a resolved note: %v", pending)
	}
	observe(t, db, id, ledger.Observation{ObservedAt: stamp(2 * time.Second), ExternalUpdatedAt: stamp(2 * time.Second), Snapshot: json.RawMessage(`{"merge":"open","revision":"head","feedback":[{"key":"note:43","kind":"comment","body":"Please fix the new regression"}]}`)})
	pending = request(t, app, http.MethodGet, "/pending?target="+id, "", http.StatusOK)
	if items := pending["items"].([]any); len(items) != 1 || items[0].(map[string]any)["kind"] != "artifact.feedback" {
		t.Fatalf("a fresh note did not become pending: %v", pending)
	}
}

func TestSchedulesKeepWorkArrangedAndSurviveArtifactRedirect(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	work := request(t, app, http.MethodPost, "/work", `{"title":"Stay current"}`, http.StatusCreated)
	workID := work["id"].(string)
	initial := request(t, app, http.MethodGet, "/work?unarranged=true", "", http.StatusOK)
	if len(initial["items"].([]any)) != 1 {
		t.Fatalf("unarranged work was missing: %v", initial)
	}
	request(t, app, http.MethodPost, "/schedules", `{"target_kind":"work","target":"`+workID+`","after":"1h","prompt":"Check the work"}`, http.StatusCreated)
	arranged := request(t, app, http.MethodGet, "/work?unarranged=true", "", http.StatusOK)
	if len(arranged["items"].([]any)) != 0 {
		t.Fatalf("an active schedule was ignored: %v", arranged)
	}
	oldID := createMR(t, app, 301, "")
	schedule := request(t, app, http.MethodPost, "/schedules", `{"target_kind":"artifact","target":"`+oldID+`","after":"1h","prompt":"Check the change"}`, http.StatusCreated)
	newID := request(t, app, http.MethodPost, "/artifacts", `{"uri":"https://gitlab.example.org/moved/repo/-/merge_requests/301"}`, http.StatusCreated)["id"].(string)
	for _, id := range []string{newID, oldID} {
		observe(t, db, id, ledger.Observation{CanonicalKey: "gitlab:https://gitlab.example.org/17!301", Snapshot: json.RawMessage(`{"merge":"open","revision":"head"}`)})
	}
	got := request(t, app, http.MethodGet, "/schedules/"+schedule["id"].(string), "", http.StatusOK)
	if got["target"] != newID || got["next_due_at"] != schedule["next_due_at"] {
		t.Fatalf("merge changed or stranded the artifact's scheduled check: %v", got)
	}
	if patched := request(t, app, http.MethodPatch, "/artifacts/"+oldID, `{"labels_add":["watch"]}`, http.StatusOK); patched["id"] != newID {
		t.Fatalf("old artifact reference did not follow canonical identity for writes: %v", patched)
	}
}

func TestDeliveryAttentionAndRepositorySortAcrossPages(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	register := func(repo, title, iid string) string {
		return request(t, app, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q,"title":%q}`, "https://gitlab.example.org/"+repo+"/-/merge_requests/"+iid, title), http.StatusCreated)["id"].(string)
	}
	ready := register("z/repository", "Deploy", "1")
	issues := register("a/repository", "Zulu", "1")
	feedback := register("a/repository", "Alpha", "2")
	observe(t, db, ready, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"open","mergeability":"eligible","revision":"head"}`)})
	observe(t, db, feedback, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"open","mergeability":"blocked","review":"feedback","revision":"head"}`)})
	for _, order := range []struct {
		sort string
		ids  []string
	}{
		{"attention", []string{ready, issues, feedback}},
		{"repo", []string{feedback, issues, ready}},
	} {
		cursor := ""
		for _, want := range order.ids {
			page := request(t, app, http.MethodGet, "/delivery?limit=1&sort="+order.sort+"&cursor="+cursor, "", http.StatusOK)
			got := page["items"].([]any)
			if len(got) != 1 || got[0].(map[string]any)["id"] != want {
				t.Fatalf("sort %s did not retain ordering across pages: %v", order.sort, page)
			}
			cursor = page["next_cursor"].(string)
		}
		if cursor != "" {
			t.Fatalf("unneeded next cursor for %s: %q", order.sort, cursor)
		}
	}
}
