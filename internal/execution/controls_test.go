package execution_test

import (
	"net/http"
	"testing"
)

func TestQueuedRunCanBeTakenOverResumedAndCancelled(t *testing.T) {
	db, router := pagingRouter(t)
	run := request(t, router, http.MethodPost, "/runs", `{"target_kind":"manager","target":"weekly","prompt":"Review deliveries"}`, "", http.StatusAccepted)
	id := run["id"].(string)
	path := "/runs/" + id

	held := request(t, router, http.MethodPost, path+"/takeover", "", "", http.StatusOK)
	if held["manual_hold"] != true || held["status"] != "queued" {
		t.Fatalf("takeover changed the execution state: %v", held)
	}
	resumed := request(t, router, http.MethodPost, path+"/resume", "", "", http.StatusOK)
	if resumed["manual_hold"] != false || resumed["status"] != "queued" {
		t.Fatalf("resume did not release the queued run: %v", resumed)
	}

	fixture(t, db, `INSERT INTO events(id,source_key,kind,observed_at) VALUES('E_external','external-one','test_event',?)`, pageTestTime)
	fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,created_at,updated_at)
		VALUES('P_external','E_external','manager:weekly','manager','weekly',?,?)`, pageTestTime, pageTestTime)
	cancelled := request(t, router, http.MethodPost, path+"/cancel", "", "", http.StatusOK)
	if cancelled["status"] != "cancelled" || cancelled["manual_hold"] != false {
		t.Fatalf("invalid cancellation: %v", cancelled)
	}
	request(t, router, http.MethodPost, path+"/cancel", "", "", http.StatusOK)
	pending := request(t, router, http.MethodGet, "/pending?target=weekly", "", "", http.StatusOK)["items"].([]any)
	if len(pending) != 1 || pending[0].(map[string]any)["id"] != "P_external" {
		t.Fatalf("cancellation did not preserve unrelated input: %v", pending)
	}
}

func TestUnknownRunMustBeConfirmedInactiveBeforeRetry(t *testing.T) {
	db, router := pagingRouter(t)
	run := request(t, router, http.MethodPost, "/runs", `{"target_kind":"manager","target":"weekly","prompt":"Review deliveries"}`, "", http.StatusAccepted)
	id := run["id"].(string)
	path := "/runs/" + id
	fixture(t, db, `UPDATE runs SET status='unknown',needs_review=1,slot='manager' WHERE id=?`, id)
	fixture(t, db, `INSERT INTO run_inputs(run_id,pending_id) SELECT ?,id FROM pending_events WHERE preferred_run=?`, id, id)
	fixture(t, db, `UPDATE pending_events SET state='claimed' WHERE preferred_run=?`, id)

	request(t, router, http.MethodPost, path+"/resume", "", "", http.StatusConflict)
	request(t, router, http.MethodPost, path+"/reconcile", `{"retry":true}`, "", http.StatusConflict)
	retained := request(t, router, http.MethodGet, path, "", "", http.StatusOK)
	if retained["status"] != "unknown" || retained["needs_review"] != true {
		t.Fatalf("unconfirmed result was altered: %v", retained)
	}
	reconciled := request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", http.StatusOK)
	if reconciled["status"] != "failed" || reconciled["needs_review"] != false {
		t.Fatalf("operator confirmation did not resolve the unknown state: %v", reconciled)
	}
	request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", http.StatusOK)
	pending := request(t, router, http.MethodGet, "/pending?target=weekly&state=queued", "", "", http.StatusOK)["items"].([]any)
	if len(pending) != 1 {
		t.Fatalf("retry did not queue exactly the original input: %v", pending)
	}

	// Model the coordinator claiming this same durable input in its next run.
	current := request(t, router, http.MethodPost, "/runs", `{"target_kind":"manager","target":"weekly","prompt":"Review deliveries"}`, "", http.StatusAccepted)
	nextID := current["id"].(string)
	inputID := pending[0].(map[string]any)["id"].(string)
	fixture(t, db, `UPDATE runs SET status='running',slot='manager' WHERE id=?`, nextID)
	fixture(t, db, `INSERT INTO run_inputs(run_id,pending_id) VALUES(?,?)`, nextID, inputID)
	fixture(t, db, `UPDATE pending_events SET state='claimed' WHERE id=?`, inputID)

	request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", http.StatusOK)
	claimed := request(t, router, http.MethodGet, "/pending?target=weekly&state=claimed", "", "", http.StatusOK)["items"].([]any)
	if len(claimed) != 1 || claimed[0].(map[string]any)["id"] != inputID {
		t.Fatalf("replaying the old reconciliation altered the new run's input: %v", claimed)
	}
}
