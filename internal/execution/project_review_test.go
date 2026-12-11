package execution_test

import "testing"

func TestPausePurposefulReviewWithdrawsItsDueInput(t *testing.T) {
	db, router, _ := projectCWDRouter(t)
	s := request(t, router, "POST", "/schedules",
		`{"target_kind":"manager","target":"fixture","role":"manager","after":"1h","prompt":"Check the sample mailbox"}`, "", 201)
	id := s["id"].(string)
	// Capture the scheduler seam after due processing and before worker claim.
	fixture(t, db, "UPDATE schedules SET state='completed',next_due_at='' WHERE id=?", id)
	fixture(t, db, `INSERT INTO events(id,source_key,kind,observed_at)
		VALUES ('E_review','project-review:fixture','manager.project_review',?)`, pageTestTime)
	fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,schedule_id,schedule_revision,created_at,updated_at)
		VALUES ('P_review','E_review','fixture','manager','fixture',?,1,?,?)`, id, pageTestTime, pageTestTime)

	path := "/schedules/" + id
	paused := request(t, router, "POST", path+"/pause", `{"revision":1}`, "", 200)
	if paused["state"] != "paused" || paused["revision"] != float64(2) {
		t.Fatalf("pause did not replace the authorized schedule revision: %v", paused)
	}
	pending := request(t, router, "GET", "/pending?state=cancelled&target=fixture", "", "", 200)["items"].([]any)
	if len(pending) != 1 || pending[0].(map[string]any)["id"] != "P_review" {
		t.Fatalf("pause did not withdraw the unclaimed occurrence: %v", pending)
	}
	request(t, router, "POST", path+"/resume", `{"revision":2}`, "", 409)
}

func TestFailedCheckpointCannotKeepPurposefulReview(t *testing.T) {
	db, router, run, schedule := failedManagerHandoff(t)
	fixture(t, db, `INSERT INTO events(id,source_key,kind,observed_at)
		VALUES ('E_review','project-review:fixture','manager.project_review',?)`, pageTestTime)
	fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,schedule_id,schedule_revision,state,created_at,updated_at)
		VALUES ('P_review','E_review','fixture','manager','batch',?,1,'parked',?,?)`, schedule, pageTestTime, pageTestTime)
	projectCWDRequest(t, router, "POST", "/runs/"+run+"/reconcile", map[string]any{
		"confirmed_inactive": true, "keep_schedule_id": schedule, "keep_schedule_revision": 1,
	}, 409)
	if state := request(t, router, "GET", "/runs/"+run, "", "", 200); state["needs_review"] != true {
		t.Fatalf("rejected keep request altered the unresolved execution: %v", state)
	}
}
