package execution_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestOldRunCannotRetryAnObservationReboundAndHandledByAnotherWork(t *testing.T) {
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	first := request(t, router, "POST", "/work", `{"title":"Original owner"}`, "", 201)["id"].(string)
	second := request(t, router, "POST", "/work", `{"title":"New owner"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/114"}`, "", 201)["id"].(string)
	bind := func(work string) {
		t.Helper()
		request(t, router, "PATCH", "/artifacts/"+artifact,
			fmt.Sprintf(`{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":%q}`, work), "", 200)
	}
	bind(first)
	setSCMDetail(t, db, artifact, time.Now(), `{"merge":"open","revision":"head","feedback":[{"key":"comment","message":"Check this review note"}]}`)
	worker := startWorker(t, db)
	var oldRun string
	waitFor(t, func() bool {
		runs := request(t, router, "GET", "/runs?status=running&target="+first, "", "", 200)["items"].([]any)
		if len(runs) == 0 {
			return false
		}
		oldRun = runs[0].(map[string]any)["id"].(string)
		return true
	})
	worker()
	request(t, router, "POST", "/runs/"+oldRun+"/reconcile", `{"confirmed_inactive":true}`, "", 200)
	parked := lookupPending(t, router, "/pending?target="+first+"&state=parked")
	if len(parked) != 1 {
		t.Fatalf("expected original run to retain one unhandled observation, got %v", parked)
	}
	original := parked[0].(map[string]any)
	bind(second)
	replacements := lookupPending(t, router, "/pending?target="+second+"&state=queued")
	if len(replacements) != 1 {
		t.Fatalf("one replacement should belong to the new work: %v", replacements)
	}
	replacement := replacements[0].(map[string]any)
	if original["event_id"] != replacement["event_id"] || original["id"] == replacement["id"] {
		t.Fatalf("rebind should preserve the event and issue a distinct input: %v %v", original, replacement)
	}
	if stale := lookupPending(t, router, "/pending?target="+first+"&state=parked"); len(stale) != 0 {
		t.Fatalf("rebind left a parked input in the old scope: %v", stale)
	}
	// Use a settled replacement receipt so only the historical parked row
	// could bring the observation back after returning to its original owner.
	fixture(t, db, `UPDATE pending_events SET state='handled' WHERE id=?`, replacement["id"])
	bind(first)
	for range 2 {
		request(t, router, "POST", "/runs/"+oldRun+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", 200)
	}
	if queued := lookupPending(t, router, "/pending?target="+first+"&state=queued"); len(queued) != 0 {
		t.Fatalf("the old run requeued an observation already handled by its new owner: %v", queued)
	}
	// An upgraded database may still have the parked row left by an older
	// Rebind. Its replacement receipt must also win after restart.
	fixture(t, db, `UPDATE pending_events SET state='parked' WHERE id=?`, original["id"])
	request(t, router, "POST", "/runs/"+oldRun+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", 200)
	if queued := lookupPending(t, router, "/pending?target="+first+"&state=queued"); len(queued) != 0 {
		t.Fatalf("the old run requeued its superseded legacy input: %v", queued)
	}
	history := lookupPending(t, router, "/pending?target="+first+"&state=cancelled")
	if len(history) != 1 || history[0].(map[string]any)["id"] != original["id"] {
		t.Fatalf("the old run must preserve the superseded input for inspection: %v", history)
	}
}

func TestDueArtifactScheduleKeepsItsRequestWhenPrimaryWorkChanges(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(t.TempDir()+"/pmc.db", ledger.Migration, mission.Migration, execution.Migration, execution.ScheduleReceiptsMigration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	ledger.Register(r, db)
	execution.Register(r, db)
	a := request(t, r, http.MethodPost, "/work", `{"title":"Original owner"}`, "", 201)["id"].(string)
	b := request(t, r, http.MethodPost, "/work", `{"title":"New owner"}`, "", 201)["id"].(string)
	artifact := request(t, r, http.MethodPost, "/artifacts", `{"uri":"https://gitlab.example.com/project/api/-/merge_requests/34"}`, "", 201)["id"].(string)
	manage := func(work string) {
		t.Helper()
		request(t, r, http.MethodPatch, "/artifacts/"+artifact, `{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":"`+work+`"}`, "", 200)
	}
	manage(a)
	setSCMDetail(t, db, artifact, time.Now(), `{"merge":"open","revision":"head"}`)
	schedule := request(t, r, http.MethodPost, "/schedules", `{"target_kind":"artifact","target":"`+artifact+`","prompt":"Follow up on this review","at":"2020-01-01T00:00:00Z"}`, "", 201)
	stop := startWorker(t, db)
	defer stop()
	pending := func(work string) []any {
		return request(t, r, http.MethodGet, "/pending?scope=work:"+work, "", "", 200)["items"].([]any)
	}
	waitFor(t, func() bool { return len(pending(a)) == 1 })
	id := pending(a)[0].(map[string]any)["id"]
	manage(b)
	newer := pending(b)
	if len(pending(a)) != 0 || len(newer) != 1 {
		t.Fatalf("request did not move to new scope: old=%v new=%v", pending(a), newer)
	}
	input := newer[0].(map[string]any)
	if input["id"] != id || input["schedule_id"] != schedule["id"] || input["target"] != artifact || input["state"] != "queued" {
		t.Fatalf("queued request changed its identity or schedule: %v", newer)
	}
}
