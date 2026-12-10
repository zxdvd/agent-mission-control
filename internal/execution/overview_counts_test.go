package execution_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestOverviewExecutionCountsMatchFilteredListsAcrossPages(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "true")
	db, err := platform.Open(":memory:", ledger.Migration, mission.Migration, execution.Migration,
		execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	router := chi.NewRouter()
	platform.Register(router, db)
	execution.Register(router, db)

	for _, state := range []string{"starting", "running", "queued", "completed"} {
		fixture(t, db, `INSERT INTO runs(id,scope,role,target_kind,target,status,prompt,created_at,updated_at)
			VALUES(?,'manager:fixture','manager','manager','fixture',?,?,?,?)`, "R_"+state, state, state, pageTestTime, pageTestTime)
	}
	fixture(t, db, `UPDATE runs SET manual_hold=1,error='cancellation requested. Verify that the execution stopped' WHERE status='running'`)
	for _, state := range []string{"queued", "parked", "claimed", "consumed"} {
		fixture(t, db, `INSERT INTO events(id,source_key,kind,observed_at) VALUES(?,?,'manual',?)`, "E_"+state, state, pageTestTime)
		fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,state,preferred_run,created_at,updated_at)
			VALUES(?,?,'manager:fixture','manager','fixture',?,'R_queued',?,?)`, "P_"+state, "E_"+state, state, pageTestTime, pageTestTime)
	}
	fixture(t, db, `INSERT INTO events(id,source_key,kind,observed_at) VALUES('E_extra','extra','manual',?)`, pageTestTime)
	fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,state,preferred_run,created_at,updated_at)
		VALUES('P_extra','E_extra','manager:fixture','manager','fixture','queued','R_queued',?,?)`, pageTestTime, pageTestTime)

	read := func(path string) map[string]any {
		t.Helper()
		return request(t, router, http.MethodGet, path, "", "", http.StatusOK)
	}
	check := func(metric, path string, expected ...string) {
		t.Helper()
		operations := read("/overview/desk")["operations"].(map[string]any)
		if n := operations[metric]; n != float64(len(expected)) {
			t.Errorf("overview %s = %v, want %d", metric, n, len(expected))
		}
		cursor := ""
		for _, id := range expected {
			p := read(path + "&limit=1&cursor=" + cursor)
			items := p["items"].([]any)
			if p["total_count"] != float64(len(expected)) || len(items) != 1 || items[0].(map[string]any)["id"] != id {
				t.Fatalf("want %s and total %d on %s, got %v", id, len(expected), path, p)
			}
			cursor = p["next_cursor"].(string)
		}
		if cursor != "" {
			t.Fatalf("unexpected extra page for %s", path)
		}
	}
	check("waiting_inputs", "/pending?state=queued", "P_extra", "P_queued")
	unsettled := read("/pending")
	if unsettled["total_count"] != float64(4) {
		t.Fatalf("unsettled list should include parked and claimed inputs: %v", unsettled)
	}
	for index, id := range []string{"P_claimed", "P_extra", "P_parked", "P_queued"} {
		if input := unsettled["items"].([]any)[index].(map[string]any); input["id"] != id {
			t.Errorf("unsettled list omitted %s: %v", id, unsettled)
		}
	}
	check("active", "/runs?in_progress=true", "R_running", "R_starting")
	check("reconcile", "/runs?reconcile=true", "R_running")

	fixture(t, db, `UPDATE pending_events SET state='claimed' WHERE id='P_queued'`)
	fixture(t, db, `UPDATE runs SET status='completed' WHERE id='R_starting'`)
	check("waiting_inputs", "/pending?state=queued", "P_extra")
	check("active", "/runs?in_progress=true", "R_running")
}

func TestReconciledRetainedInputDoesNotLeaveOpenWorkQueued(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "true")
	db, err := platform.Open(":memory:", ledger.Migration, mission.Migration, execution.Migration,
		mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	router := chi.NewRouter()
	platform.Register(router, db)
	ledger.Register(router, db)
	mission.Register(router, db)
	execution.Register(router, db)

	work := request(t, router, http.MethodPost, "/work", `{"title":"Continue tracking what shipped","health":"blocked","health_reason":"Await the independent environment measurement","continuation_md":"Old handoff"}`, "", http.StatusCreated)["id"].(string)
	run := request(t, router, http.MethodPost, "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"Verify what shipped"}`, work), "", http.StatusAccepted)["id"].(string)
	fixture(t, db, `UPDATE runs SET status='failed', needs_review=1 WHERE id=?`, run)
	fixture(t, db, `INSERT INTO run_inputs(run_id,pending_id) SELECT ?,id FROM pending_events WHERE preferred_run=?`, run, run)
	fixture(t, db, `UPDATE pending_events SET state='claimed' WHERE preferred_run=?`, run)
	get := func(path string) map[string]any {
		t.Helper()
		return request(t, router, http.MethodGet, path, "", "", http.StatusOK)
	}
	reconcile := func(retry bool) {
		t.Helper()
		request(t, router, http.MethodPost, "/runs/"+run+"/reconcile",
			fmt.Sprintf(`{"confirmed_inactive":true,"retry":%t}`, retry), "", http.StatusOK)
	}
	checkWork := func(state, reason string) {
		t.Helper()
		desk := get("/overview/desk?state=" + state)
		rows := desk["items"].([]any)
		if desk["counts"].(map[string]any)[state] != float64(1) || len(rows) != 1 || rows[0].(map[string]any)["id"] != work || rows[0].(map[string]any)["reason"] != reason {
			t.Errorf("overview should show %s as %s (%s): %v", work, state, reason, desk)
		}
		workList := get("/work?status=open&operational=" + state)["items"].([]any)
		if len(workList) != 1 || workList[0].(map[string]any)["id"] != work || workList[0].(map[string]any)["operational_reason"] != reason {
			t.Errorf("work list should show %s as %s (%s): %v", work, state, reason, workList)
		}
	}
	checkWork("reconcile", "reconcile")
	reconcile(false)
	checkWork("waiting", "parked")
	parked := get("/overview/desk?state=waiting")["items"].([]any)[0].(map[string]any)
	if parked["blocked_reason"] != "Await the independent environment measurement" || parked["continuation"] != "Old handoff" || parked["attention_question"] != nil {
		t.Errorf("parked Work lost its explicit blocker or gained an operator question: %v", parked)
	}
	if wait := get("/pending?state=queued")["total_count"]; wait != float64(0) {
		t.Errorf("parked input appears in queue: %v", wait)
	}
	if retained := get("/pending?state=parked")["total_count"]; retained != float64(1) {
		t.Errorf("reconciliation lost the parked input: %v", retained)
	}
	reconcile(true)
	checkWork("queued", "pending")
}
