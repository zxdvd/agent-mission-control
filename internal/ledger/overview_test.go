package ledger_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestDeliverySummarySeparatesOwnershipAndScopeCoverage(t *testing.T) {
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "5m")
	t.Setenv("PMC_GITLAB_USER", "reviewer")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	coverage := "unconfigured"
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return coverage, nil }))

	initial := request(t, app, http.MethodGet, "/navigation/counts", "", http.StatusOK)
	if initial["delivery"] != nil || initial["delivery_coverage"] != "unconfigured" {
		t.Fatalf("unconfigured SCM appeared to confirm a count: %v", initial)
	}

	at := time.Now().UTC()
	mine := createMR(t, app, 1, "")
	observe(t, db, mine, ledger.Observation{
		ObservedAt: at.Format(time.RFC3339Nano), Snapshot: json.RawMessage(`{"revision":"one","merge":"open","mergeability":"eligible","review":"approved"}`),
	})
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var reviewerIDs [2]string
	for i := range reviewerIDs {
		uri := fmt.Sprintf("https://gitlab.example.org/review/peer/-/merge_requests/%d", i+10)
		record, err := ledger.RegisterArtifact(context.Background(), tx,
			ledger.ArtifactInput{URI: uri, DiscoveryReasons: []string{"review_requested"}})
		if err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		reviewerIDs[i] = record.ID
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for i, id := range reviewerIDs {
		observe(t, db, id, ledger.Observation{
			ObservedAt: at.Add(time.Duration(-i) * time.Hour).Format(time.RFC3339Nano),
			Snapshot:   json.RawMessage(`{"revision":"peer","merge":"open","mergeability":"eligible","review":"pending","review_assignment":"assigned","review_assignment_account":"reviewer"}`),
		})
	}
	coverage = "confirmed"
	result := request(t, app, http.MethodGet, "/delivery/summary", "", http.StatusOK)
	expect := func(scope, metric string, value float64, state string) {
		t.Helper()
		scoped := result[scope].(map[string]any)
		if scoped["counts"].(map[string]any)[metric] != value || scoped["coverage"].(map[string]any)["state"] != state {
			t.Fatalf("scope %s expected %s=%v with %s coverage, got %v", scope, metric, value, state, scoped)
		}
	}
	expect("mine", "ready", 1, "confirmed")
	expect("review", "ready", 0, "partial")
	expect("review", "open", 1, "partial")
	expect("all", "ready", 1, "partial")
	expect("all", "pending", 1, "partial")
	final := request(t, app, http.MethodGet, "/navigation/counts", "", http.StatusOK)
	if final["delivery"] != float64(1) || final["delivery_coverage"] != "confirmed" {
		t.Fatalf("reviewer work entered the sidebar ownership scope: %v", final)
	}
}

func TestOverviewDeskAndWorkFilterShareLiveOperationalFacts(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "true")
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), ledger.Migration, mission.Migration, execution.Migration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	ledger.Register(app, db)
	mission.Register(app, db)
	execution.Register(app, db)
	createWork := func(title, status string) string {
		t.Helper()
		return request(t, app, http.MethodPost, "/work", fmt.Sprintf(`{"title":%q,"status":%q}`, title, status),
			http.StatusCreated)["id"].(string)
	}
	waitingIDs := []string{createWork("Wait for reply", "open"), createWork("Wait for schedule", "open")}
	request(t, app, http.MethodPost, "/attentions", fmt.Sprintf(`{"question":"Proceed?","target_type":"work","target_id":%q}`, waitingIDs[0]), http.StatusCreated)
	request(t, app, http.MethodPost, "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"role":"worker","after":"48h","prompt":"Inspect after shipping"}`, waitingIDs[1]), http.StatusCreated)
	queued := createWork("Queue a worker", "open")
	request(t, app, http.MethodPost, "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"role":"worker","prompt":"Continue shipping"}`, queued), http.StatusAccepted)
	createWork("Unarranged", "open")
	createWork("Paused", "paused")

	now := time.Now().UTC()
	week := request(t, app, http.MethodPost, "/plans", fmt.Sprintf(`{"title":"Current week","scope":"week","period_start":%q,"period_end":%q,"status":"active"}`,
		now.AddDate(0, 0, -2).Format("2006-01-02"), now.AddDate(0, 0, 4).Format("2006-01-02")), http.StatusCreated)
	request(t, app, http.MethodPost, "/plans/"+week["id"].(string)+"/entries", fmt.Sprintf(
		`{"target_type":"work","target_id":%q,"title":"This week's focus","status":"committed","focus_order":1}`, queued), http.StatusCreated)

	desk := request(t, app, http.MethodGet, "/overview/desk?state=waiting&limit=1", "", http.StatusOK)
	counts := desk["counts"].(map[string]any)
	ops := desk["operations"].(map[string]any)
	if counts["all"] != float64(4) || counts["waiting"] != float64(2) || counts["queued"] != float64(1) ||
		ops["queued"] != float64(1) || desk["next_offset"] != float64(1) {
		t.Fatalf("work lifecycle or distinct pending count mismatch: %v", desk)
	}
	focus := desk["focus"].([]any)
	if len(focus) != 1 || focus[0].(map[string]any)["target_id"] != queued {
		t.Fatalf("missing linked weekly focus: %v", focus)
	}

	first := request(t, app, http.MethodGet, "/work?status=open&operational=waiting&limit=1", "", http.StatusOK)
	cursor := first["next_cursor"].(string)
	second := request(t, app, http.MethodGet, "/work?status=open&operational=waiting&limit=1&cursor="+url.QueryEscape(cursor), "", http.StatusOK)
	items := append(first["items"].([]any), second["items"].([]any)...)
	if len(items) != 2 || items[0].(map[string]any)["id"] == items[1].(map[string]any)["id"] {
		t.Fatalf("work cursor repeated or omitted a waiting row: %v", items)
	}
	for _, raw := range items {
		row := raw.(map[string]any)
		if row["operational"] != "waiting" || row["operational_reason"] == "" {
			t.Fatalf("work filter and badge disagree: %v", row)
		}
	}
}

func TestOverviewDeskResumesManualWorkFromRecordedEvidence(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)

	createWork := func(title, status, continuation string) string {
		t.Helper()
		return request(t, app, http.MethodPost, "/work", fmt.Sprintf(
			`{"title":%q,"status":%q,"continuation_md":%q}`, title, status, continuation), http.StatusCreated)["id"].(string)
	}
	id := createWork("Validate release manually", "open", "Compare the staging logs")
	update := request(t, app, http.MethodPost, "/updates", fmt.Sprintf(
		`{"target_type":"work","target_id":%q,"kind":"result","summary":"Staging deploy completed"}`, id), http.StatusCreated)
	request(t, app, http.MethodPost, "/updates", fmt.Sprintf(
		`{"target_type":"work","target_id":%q,"kind":"progress","summary":"Still working on this"}`, id), http.StatusCreated)
	createWork("Nothing recorded", "open", "")
	createWork("Already done", "done", "Old handoff")
	blocked := createWork("Needs a decision", "open", "Pause on the question")
	request(t, app, http.MethodPost, "/attentions", fmt.Sprintf(
		`{"target_type":"work","target_id":%q,"question":"Which path should we take?"}`, blocked), http.StatusCreated)

	desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
	items, ok := desk["resume"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("expected one actionable handoff, got %v", desk["resume"])
	}
	row := items[0].(map[string]any)
	if row["id"] != id || row["continuation"] != "Compare the staging logs" {
		t.Fatalf("manual handoff was lost: %v", row)
	}
	evidence, ok := row["evidence"].(map[string]any)
	if !ok || evidence["kind"] != "update" || evidence["id"] != update["id"] || evidence["summary"] != "Staging deploy completed" {
		t.Fatalf("recorded evidence was lost: %v", row)
	}
	if desk["attention_count"] != float64(1) {
		t.Fatalf("decision was lost from the existing attention list: %v", desk)
	}
}

func TestOverviewDeskReconcilesSavedMergeHandoffWithLinkedLifecycle(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)

	const handoff = "MR !407 待人工评审合并"
	work := request(t, app, http.MethodPost, "/work", fmt.Sprintf(
		`{"title":"Ship the release","continuation_md":%q}`, handoff), http.StatusCreated)["id"].(string)
	change := createMR(t, app, 407, work)
	readHandoff := func() map[string]any {
		t.Helper()
		desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
		resume := desk["resume"].([]any)
		if len(resume) != 1 || resume[0].(map[string]any)["id"] != work {
			t.Fatalf("expected the release work on the desk: %v", resume)
		}
		return resume[0].(map[string]any)
	}
	at := time.Now().UTC()
	observe(t, db, change, ledger.Observation{ObservedAt: at.Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"open","review":"pending"}`)})
	if row := readHandoff(); row["continuation"] != handoff || row["next_step"] != nil {
		t.Fatalf("the recorded review is still relevant while the MR is open: %v", row)
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ledger.MergeDiscoveryEvidence(context.Background(), tx, change, ledger.DiscoveryEvidence{
		Merge: "merged", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	observe(t, db, change, ledger.Observation{
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), ExternalUpdatedAt: at.Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"open","review":"pending"}`),
	})
	request(t, app, http.MethodPatch, "/work/"+work, `{"title":"Ship the release safely"}`, http.StatusOK)
	row := readHandoff()
	next, ok := row["next_step"].(map[string]any)
	if !ok || next["kind"] != "merged" || next["artifact_id"] != change || next["source"] != "discovery" || next["recorded_at"] == "" {
		t.Fatalf("the next step should follow authoritative linked lifecycle evidence: %v", row)
	}
	detail := request(t, app, http.MethodGet, "/work/"+work, "", http.StatusOK)
	if detail["continuation_md"] != handoff || detail["status"] != "open" {
		t.Fatalf("the saved handoff and business status must be retained: %v", detail)
	}
	if detail["next_step"].(map[string]any)["artifact_id"] != change || detail["delivery"].(map[string]any)["merged"] != float64(1) {
		t.Fatalf("the same evidence should govern Work detail and its delivery count: %v", detail)
	}
	items := request(t, app, http.MethodGet, "/work?status=open", "", http.StatusOK)["items"].([]any)
	if items[0].(map[string]any)["next_step"].(map[string]any)["artifact_id"] != change {
		t.Fatalf("the work list should expose the same current step: %v", items)
	}
	worker := request(t, app, http.MethodGet, "/context?work_id="+work, "", http.StatusOK)
	workerStep, ok := worker["next_step"].(map[string]any)
	linked := worker["artifacts"].([]any)[0].(map[string]any)["snapshot"].(map[string]any)
	if !ok || workerStep["artifact_id"] != change || worker["continuation_md"] != handoff || linked["merge"] != "merged" || linked["merge_source"] != "discovery" {
		t.Fatalf("Worker context should preserve the saved instructions alongside the updated evidence: %v", worker)
	}
}

func TestOverviewDeskKeepsNewerHandoffAfterUnchangedLifecycleRefresh(t *testing.T) {
	for _, initialSource := range []string{"discovery", "detail"} {
		t.Run(initialSource, func(t *testing.T) {
			testOverviewNewerHandoff(t, initialSource)
		})
	}
}

func testOverviewNewerHandoff(t *testing.T, initialSource string) {
	t.Helper()
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, http.MethodPost, "/work", `{"title":"Ship the update","continuation_md":"Wait for review"}`, http.StatusCreated)["id"].(string)
	change := createMR(t, app, 409, work)
	listed := func(state string) {
		t.Helper()
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := ledger.MergeDiscoveryEvidence(context.Background(), tx, change, ledger.DiscoveryEvidence{Merge: state, UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if initialSource == "detail" {
		observe(t, db, change, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"merged"}`)})
	} else {
		listed("merged")
	}
	const later = "Check the canary's latency"
	request(t, app, http.MethodPatch, "/work/"+work, fmt.Sprintf(`{"continuation_md":%q}`, later), http.StatusOK)
	listed("merged")
	desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
	row := desk["resume"].([]any)[0].(map[string]any)
	if row["continuation"] != later || row["next_step"] != nil {
		t.Fatalf("unchanged Discovery lifecycle replaced an intentional post-merge handoff: %v", row)
	}
	observe(t, db, change, ledger.Observation{
		Snapshot: json.RawMessage(`{"merge":"merged","review":"approved"}`),
	})
	desk = request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
	row = desk["resume"].([]any)[0].(map[string]any)
	if row["continuation"] != later || row["next_step"] != nil {
		t.Fatalf("unchanged provider lifecycle replaced an intentional post-merge handoff: %v", row)
	}
}

func TestLateGitLabDetailKeepsPostMergeHandoff(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, http.MethodPost, "/work", `{"title":"Check release health","continuation_md":"Read the production canary"}`, http.StatusCreated)["id"].(string)
	id := createMR(t, app, 476, work)
	// The first detail arrives after this handoff and reflects a subsequent label edit.
	// Its actual merge predates the handoff.
	now := time.Now().UTC()
	snapshot := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, now.Add(-24*time.Hour).Format(time.RFC3339Nano))
	observe(t, db, id, ledger.Observation{ObservedAt: now.Format(time.RFC3339Nano), ExternalUpdatedAt: now.Format(time.RFC3339Nano), Snapshot: json.RawMessage(snapshot)})
	desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
	row := desk["resume"].([]any)[0].(map[string]any)
	detail := request(t, app, http.MethodGet, "/work/"+work, "", http.StatusOK)
	if row["next_step"] != nil || detail["next_step"] != nil || row["continuation"] != "Read the production canary" || detail["delivery"].(map[string]any)["merged"] != float64(1) {
		t.Fatalf("a later source edit displaced the saved post-merge action: desk=%v detail=%v", row, detail["next_step"])
	}
}

func TestOverviewDeskScopesPartialMergeEvidenceToWorkOutputs(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, http.MethodPost, "/work", `{"title":"Release a set of changes","continuation_md":"Continue review"}`, http.StatusCreated)["id"].(string)
	reference := request(t, app, http.MethodPost, "/artifacts", fmt.Sprintf(
		`{"uri":"https://gerrit.example.org/c/team/docs/+/410","work_id":%q,"relation":"reference"}`, work), http.StatusCreated)["id"].(string)
	hidden := createMR(t, app, 411, work)
	request(t, app, http.MethodPatch, "/artifacts/"+hidden, `{"hidden":true}`, http.StatusOK)
	merged := createMR(t, app, 412, work)
	open := createMR(t, app, 413, work)
	createMR(t, app, 414, work)
	observe(t, db, reference, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"merged"}`)})
	observe(t, db, hidden, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"merged"}`)})
	readRow := func() map[string]any {
		t.Helper()
		desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
		return desk["resume"].([]any)[0].(map[string]any)
	}
	if row := readRow(); row["next_step"] != nil || row["continuation"] != "Continue review" {
		t.Fatalf("reference-only or hidden evidence displaced the saved handoff: %v", row)
	}
	observe(t, db, merged, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"merged"}`)})
	observe(t, db, open, ledger.Observation{Snapshot: json.RawMessage(`{"merge":"open"}`)})
	row := readRow()
	step, ok := row["next_step"].(map[string]any)
	if !ok || step["artifact_id"] != merged || step["source"] != "detail" || step["merged"] != float64(1) || step["open"] != float64(1) || step["unknown"] != float64(1) || step["closed"] != float64(0) {
		t.Fatalf("each observed and unknown linked status should remain distinct: %v", row)
	}
}

func TestOverviewDeskShowsLinkedChangeAndDistinguishesUpdatesDuringWaiting(t *testing.T) {
	app := chi.NewRouter()
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, http.MethodPost, "/work",
		`{"title":"Track the release change","status":"open","continuation_md":"Recheck the review after CI"}`, http.StatusCreated)
	id := work["id"].(string)
	change := request(t, app, http.MethodPost, "/artifacts", fmt.Sprintf(
		`{"uri":"https://gerrit.example.org/c/release/service/+/44","title":"Release check CR","work_id":%q}`, id), http.StatusCreated)
	changeID := change["id"].(string)
	readEvidence := func() map[string]any {
		t.Helper()
		desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
		rows, ok := desk["resume"].([]any)
		if !ok || len(rows) != 1 {
			t.Fatalf("expected the release handoff: %v", desk["resume"])
		}
		evidence, ok := rows[0].(map[string]any)["evidence"].(map[string]any)
		if !ok || evidence["kind"] != "artifact" || evidence["id"] != changeID || evidence["summary"] != "Release check CR" {
			t.Fatalf("linked CR was lost: %v", rows)
		}
		return evidence
	}

	request(t, app, http.MethodPost, "/schedules", fmt.Sprintf(
		`{"target_kind":"work","target":%q,"role":"worker","after":"48h","prompt":"Recheck the release"}`, id), http.StatusCreated)
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(`{
		"revision":"original","merge":"open","review":"feedback",
		"feedback":[{"key":"gerrit:comment:existing","kind":"comment","actor":"reviewer","body":"Already present","path":"README.md","unresolved":true}]
	}`)})
	if evidence := readEvidence(); evidence["fact"] != "linked_change" || evidence["changed_while_waiting"] == true {
		t.Fatalf("first observation should link the existing CR without claiming a change: %v", evidence)
	}
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(`{"revision":"amended","merge":"open","review":"feedback"}`)})
	changed := readEvidence()
	if changed["fact"] != "artifact.revision" || changed["recorded_at"] == "" || changed["changed_while_waiting"] != true {
		t.Fatalf("a new revision during the active wait was not surfaced: %v", changed)
	}
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(`{"revision":"amended","merge":"open","review":"feedback"}`)})
	if again := readEvidence(); again["recorded_at"] != changed["recorded_at"] {
		t.Fatalf("an unchanged poll refreshed the change timestamp: before=%v after=%v", changed, again)
	}
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(`{"feedback":[
		{"key":"gerrit:comment:existing","kind":"comment","actor":"reviewer","body":"Already present","path":"README.md","unresolved":true},
		{"key":"gerrit:comment:new","kind":"comment","actor":"reviewer","body":"Please check the staging logs","path":"README.md","unresolved":true}
	]}`)})
	if feedback := readEvidence(); feedback["fact"] != "artifact.feedback" || feedback["value"] != "new" || feedback["changed_while_waiting"] != true {
		t.Fatalf("a new comment after the first complete observation should surface during the wait: %v", feedback)
	}
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(
		`{"ci":{"revision":"amended","status":"running","id":15}}`)})
	if running := readEvidence(); running["fact"] != "artifact.ci" || running["value"] != "running" {
		t.Fatalf("the first CI status for a tracked revision was lost: %v", running)
	}
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(
		`{"ci":{"revision":"amended","status":"success","id":15}}`)})
	if completed := readEvidence(); completed["fact"] != "artifact.ci" || completed["value"] != "passed" {
		t.Fatalf("the observed CI outcome should be readable from the desk: %v", completed)
	}
	observe(t, db, changeID, ledger.Observation{Snapshot: json.RawMessage(
		`{"merge":"merged","mergeability":"blocked"}`)})
	if merged := readEvidence(); merged["fact"] != "artifact.merge" || merged["value"] != "merged" {
		t.Fatalf("a confirmed merge should surface its lifecycle state: %v", merged)
	}
}

func TestOverviewDeskUsesRecentDeliveryEvidenceWithoutRevivingOldObservations(t *testing.T) {
	app := chi.NewRouter()
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, http.MethodPost, "/work", `{"title":"Check the release"}`, http.StatusCreated)["id"].(string)
	change := createMR(t, app, 301, work)
	recordDeployment := func(summary, observedAt string) map[string]any {
		t.Helper()
		return request(t, app, http.MethodPost, "/verifications", fmt.Sprintf(
			`{"kind":"deployment","target_refs":[%q],"environment":"production","summary":%q,"observed_at":%q,
			"evidence_refs":["https://example.org/pipeline"],"verdict":"confirmed"}`, change, summary, observedAt), http.StatusCreated)
	}
	recordDeployment("Last month's release", time.Now().AddDate(0, -1, 0).UTC().Format(time.RFC3339Nano))
	before := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
	if len(before["resume"].([]any)) != 0 {
		t.Fatalf("an old observation should stay in delivery history: %v", before["resume"])
	}
	deployment := recordDeployment("Production deployment confirmed", time.Now().UTC().Format(time.RFC3339Nano))
	desk := request(t, app, http.MethodGet, "/overview/desk", "", http.StatusOK)
	rows := desk["resume"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != work {
		t.Fatalf("recent delivery should surface the work it covers: %v", rows)
	}
	evidence, ok := rows[0].(map[string]any)["evidence"].(map[string]any)
	if !ok || evidence["kind"] != "verification" || evidence["id"] != deployment["id"] || evidence["fact"] != "deployment" {
		t.Fatalf("the current delivery record was lost: %v", rows)
	}
}

func TestReadyCoverageIgnoresUnavailableExternalReviewStatus(t *testing.T) {
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) {
		return "confirmed", nil
	}))
	id := createMR(t, app, 99, "")
	observe(t, db, id, ledger.Observation{
		Snapshot: json.RawMessage(`{"revision":"head","merge":"open","mergeability":"blocked"}`),
	})
	queue := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)
	coverage := queue["coverage"].(map[string]any)
	if len(queue["items"].([]any)) != 0 || coverage["state"] != "confirmed" || coverage["confirmed_zero"] != true {
		t.Fatalf("explicit blocked status should confirm an empty ready queue: %v", queue)
	}
	summary := request(t, app, http.MethodGet, "/delivery/summary", "", http.StatusOK)
	for _, name := range []string{"mine", "all"} {
		scope := summary[name].(map[string]any)
		ready := scope["ready_coverage"].(map[string]any)
		if scope["counts"].(map[string]any)["ready"] != float64(0) ||
			ready["state"] != coverage["state"] || ready["confirmed_zero"] != coverage["confirmed_zero"] {
			t.Fatalf("ready coverage disagrees with the queue (%s): %v", name, scope)
		}
		if scope["coverage"].(map[string]any)["state"] != "partial" {
			t.Fatalf("generic coverage hid the unknown external review field (%s): %v", name, scope)
		}
	}
}

func TestLegacyOwnershipUsesIdentifiedOwnerAndKeepsOpaqueRowsUncertain(t *testing.T) {
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GERRIT_USER", "alice")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) {
		return "confirmed", nil
	}))
	for _, tc := range []struct {
		uri, snapshot string
	}{
		{"https://gitlab.example.org/t/r/-/merge_requests/1", `{"revision":"head","merge":"open","mergeability":"eligible","author":{"username":"Alice"}}`},
		{"https://gerrit.example.org/c/t/r/+/2", `{"revision":"head","merge":"open","mergeability":"eligible","owner":{"username":"Alice"}}`},
		{"https://gerrit.example.org/c/t/r/+/3", `{"revision":"head","merge":"open","mergeability":"eligible","owner":{"name":"Unidentified Reviewer"}}`},
	} {
		row := request(t, app, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, tc.uri), http.StatusCreated)
		observe(t, db, row["id"].(string), ledger.Observation{
			Account: "alice", DiscoveryReasons: []string{"owned"}, Snapshot: json.RawMessage(tc.snapshot),
		})
	}
	items := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("recorded usernames should verify two legacy owners: %v", items)
	}
	t.Setenv("PMC_GITLAB_USER", "bob")
	t.Setenv("PMC_GERRIT_USER", "bob")
	queue := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)
	if len(queue["items"].([]any)) != 0 || queue["coverage"].(map[string]any)["state"] != "partial" ||
		queue["coverage"].(map[string]any)["confirmed_zero"] == true {
		t.Fatalf("historical actors leaked into the new account or opaque ownership confirmed zero: %v", queue)
	}
}

func TestOverviewOmitsListConfirmedTerminalChangesWhileWatchIsPending(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	merged := createMR(t, handler, 101, "")
	open := createMR(t, handler, 102, "")
	updated := time.Now().UTC().Format(time.RFC3339Nano)
	for id, state := range map[string]string{merged: "merged", open: "open"} {
		_, err := db.Exec(`UPDATE artifacts SET snapshot_json=json_object('discovered_merge',?,
			'discovered_merge_updated_at',?) WHERE id=?`, state, updated, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	platform.Register(r, db)
	ledger.Register(r, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return "confirmed", nil }))
	nav := request(t, r, http.MethodGet, "/navigation/counts", "", http.StatusOK)
	if nav["delivery"] != float64(1) || nav["delivery_coverage"] != "confirmed" {
		t.Fatalf("sidebar should count one listed open change while details are pending: %v", nav)
	}
	artifacts := request(t, r, http.MethodGet, "/overview", "", http.StatusOK)["artifacts"].([]any)
	if len(artifacts) != 1 || artifacts[0].(map[string]any)["id"] != open {
		t.Fatalf("unexpected active artifacts while detail is pending: %+v", artifacts)
	}
}

func TestDeskResumesOriginalActionsBeforeLimitingEvidence(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "resume.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	create := func(title, next string) string {
		return request(t, app, "POST", "/work", fmt.Sprintf(
			`{"title":%q,"continuation_md":%q}`, title, next), 201)["id"].(string)
	}
	run := func(work, profile, next string) {
		t.Helper()
		at := time.Now().UTC().Format(time.RFC3339Nano)
		id := "R_" + work + profile
		if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,status,checkpoint,created_at,updated_at)
			VALUES(?,'work',?,'work:'||?,'worker',?,'finished',json_object('summary','核对完成','next',?),?,?)`,
			id, work, work, profile, next, at, at); err != nil {
			t.Fatal(err)
		}
		if profile != platform.MergeCheckProfile {
			if _, err := db.Exec("INSERT INTO continuations(scope,text,run_id,updated_at) VALUES('work:'||?,?,?,?)", work, next, id, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	release := create("发布", "发布后无需后续")
	run(release, "codex", "发布后无需后续")
	mr := createMR(t, app, 702, release)
	observe(t, db, mr, ledger.Observation{Snapshot: json.RawMessage(`{"provider":"gitlab","merge":"merged"}`)})
	run(release, platform.MergeCheckProfile, "发布后无需后续")
	accept := create("灰度验收", "")
	const action = "由发布负责人核对灰度采样"
	request(t, app, "POST", "/verifications", fmt.Sprintf(
		`{"kind":"acceptance","target_refs":[%q],"environment":"canary","summary":"样本已备好","verdict":"pending","observed_at":%q,"details":{"next_owner":"human","next_action":%q}}`,
		accept, time.Now().AddDate(0, 0, -20).UTC().Format(time.RFC3339Nano), action), 201)
	run(accept, platform.MergeCheckProfile, "")
	request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"finding","summary":"补核对记录的链接"}`, accept), 201)
	echo := create("旧只读回执", "无需后续")
	run(echo, platform.MergeCheckProfile, "无需后续")
	for i := 0; i < 8; i++ {
		only := create(fmt.Sprintf("旧核对 %d", i), "")
		run(only, platform.MergeCheckProfile, "")
		request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"finding","summary":"补历史链接"}`, only), 201)
	}
	terminal := create("已交接", "无需后续")
	run(terminal, "codex", "无需后续")
	rows := request(t, app, "GET", "/overview/desk", "", 200)["resume"].([]any)
	got := map[string]any{}
	for _, value := range rows {
		row := value.(map[string]any)
		got[row["id"].(string)] = row["continuation"]
		if row["id"] == release && row["next_step"] != nil {
			t.Fatalf("merge evidence displaced the release action: %v", row)
		}
	}
	if len(got) != 2 || got[release] != "发布后无需后续" || got[accept] != action {
		t.Fatalf("expected original release and acceptance actions, got %v", got)
	}
	request(t, app, "PATCH", "/work/"+accept, `{"continuation_md":"先进行小流量发布"}`, 200)
	var displayed string
	for _, value := range request(t, app, "GET", "/overview/desk", "", 200)["resume"].([]any) {
		row := value.(map[string]any)
		if row["id"] == accept {
			displayed = row["continuation"].(string)
		}
	}
	if displayed != "先进行小流量发布" {
		t.Fatalf("new action on original Work: %q", displayed)
	}
	progress := request(t, app, "GET", "/work/"+accept, "", 200)["progress"].(map[string]any)
	if progress["next_action"] == action {
		t.Fatalf("detail still prioritizes old acceptance: %v", progress)
	}
	detail := request(t, app, "GET", "/work/"+terminal, "", 200)
	if detail["status"] != "open" || detail["continuation_md"] != "无需后续" {
		t.Fatal(detail)
	}
}

func TestUnarrangedPaginatesOnlyWorkStillNeedingAnArrangement(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "unarranged.db"))
	defer db.Close()
	create := func(title string) string {
		return request(t, app, "POST", "/work", fmt.Sprintf(`{"title":%q}`, title), 201)["id"].(string)
	}
	untouched := create("待处理的导入责任")
	unknown := create("普通执行结束，仍未安排")
	record := func(id, profile string) {
		t.Helper()
		at := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,status,checkpoint,created_at,updated_at)
		 VALUES(?,'work',?,'work:'||?,'worker',?,'finished','{"summary":"无需后续"}',?,?)`, "R_"+id, id, id, profile, at, at); err != nil {
			t.Fatal(err)
		}
	}
	record(unknown, "codex")
	receipt := create("已核对的合入")
	record(receipt, platform.MergeCheckProfile)
	started := create("已手动开工")
	request(t, app, "PATCH", "/work/"+started, `{"start_work":true}`, 200)
	assigned := create("有独立验收人")
	request(t, app, "POST", "/verifications", fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"environment":"qa","summary":"等待抽样","verdict":"pending","details":{"next_owner":"human","next_action":"检查样本"}}`, assigned), 201)
	submitted := create("等待评审和发布验证")
	request(t, app, "PATCH", "/work/"+submitted, `{"phase":"review","continuation_md":"评审通过后验证发布"}`, 200)
	detail := request(t, app, "GET", "/work/"+submitted, "", 200)
	if detail["operational"] != "other" || detail["operational_reason"] != "unarranged" {
		t.Fatalf("operational view changed: %v", detail)
	}
	path := "/work?unarranged=true&limit=1"
	var got []string
	for {
		page := request(t, app, "GET", path, "", 200)
		for _, raw := range page["items"].([]any) {
			got = append(got, raw.(map[string]any)["id"].(string))
		}
		cursor, _ := page["next_cursor"].(string)
		if cursor == "" {
			break
		}
		path = "/work?unarranged=true&limit=1&cursor=" + url.QueryEscape(cursor)
	}
	if len(got) != 2 || got[0] != unknown || got[1] != untouched {
		t.Fatalf("unarranged Work pages: %v", got)
	}
	if all := request(t, app, "GET", "/work", "", 200)["items"].([]any); len(all) != 6 {
		t.Fatalf("full list: %v", all)
	}
}

func TestResumeOrderIgnoresPassiveActivityOnAnOlderHandoff(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "rank.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	var ids []string
	for i := range 4 {
		id := request(t, app, "POST", "/work", fmt.Sprintf(`{"title":"合成交接 %d","continuation_md":"核对发布批次 %d"}`, i, i), 201)["id"].(string)
		ids = append(ids, id)
		if _, err := db.Exec("UPDATE activity SET created_at=? WHERE kind=? AND object_id=?", time.Now().Add(time.Duration(i-24)*time.Hour).UTC().Format(time.RFC3339Nano), platform.WorkHandoffSaved, id); err != nil {
			t.Fatal(err)
		}
	}
	change := createMR(t, app, 701, ids[0])
	now := time.Now().UTC()
	observe(t, db, change, ledger.Observation{ObservedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), Snapshot: json.RawMessage(`{"merge":"open"}`)})
	observe(t, db, change, ledger.Observation{ObservedAt: now.Format(time.RFC3339Nano), Snapshot: json.RawMessage(`{"merge":"merged"}`)})
	request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"finding","summary":"补历史记录"}`, ids[0]), 201)
	rows := request(t, app, "GET", "/overview/desk", "", 200)["resume"].([]any)
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	for i, raw := range rows {
		if got := raw.(map[string]any)["id"]; got != ids[3-i] {
			t.Fatalf("expected original handoff order, got %v", rows)
		}
	}
}
