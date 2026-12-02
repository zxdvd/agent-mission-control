package execution_test

import (
	"net/http"
	"os"
	"path/filepath"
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
	if retained["status"] != "unknown" || retained["needs_review"] != true || retained["retryable_parked_inputs"] != nil {
		t.Fatalf("unconfirmed result was altered: %v", retained)
	}
	reconciled := request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true}`, "", http.StatusOK)
	if reconciled["status"] != "failed" || reconciled["needs_review"] != false {
		t.Fatalf("operator confirmation did not resolve the unknown state: %v", reconciled)
	}
	parked := request(t, router, http.MethodGet, "/pending?target=weekly&state=parked", "", "", http.StatusOK)["items"].([]any)
	if len(parked) != 1 {
		t.Fatalf("reconciliation without retry must retain the original input: %v", parked)
	}
	available := request(t, router, http.MethodGet, path, "", "", http.StatusOK)
	if available["retryable_parked_inputs"] != float64(1) {
		t.Fatalf("the archived run did not expose its retryable parked input: %v", available)
	}
	retried := request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", http.StatusOK)
	if retried["requeued_inputs"] != float64(1) || request(t, router, http.MethodGet, path, "", "", http.StatusOK)["retryable_parked_inputs"] != nil {
		t.Fatalf("the archived run must report its successful requeue only once: %v", retried)
	}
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

	replayed := request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", http.StatusOK)
	if replayed["requeued_inputs"] != float64(0) {
		t.Fatalf("the retry response must report that nothing was requeued: %v", replayed)
	}
	claimed := request(t, router, http.MethodGet, "/pending?target=weekly&state=claimed", "", "", http.StatusOK)["items"].([]any)
	if len(claimed) != 1 || claimed[0].(map[string]any)["id"] != inputID {
		t.Fatalf("replaying the old reconciliation altered the new run's input: %v", claimed)
	}
}

func TestOldRunCannotRetryAParkedInputFromACancelledSchedule(t *testing.T) {
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Scheduled responsibility"}`, "", 201)["id"].(string)
	schedule := request(t, router, "POST", "/schedules", `{"target_kind":"work","target":"`+work+`","prompt":"Inspect the result","at":"2020-01-01T00:00:00Z"}`, "", 201)["id"].(string)
	worker := startWorker(t, db)
	var run string
	waitFor(t, func() bool {
		entries := request(t, router, "GET", "/runs?status=running&target="+work, "", "", 200)["items"].([]any)
		if len(entries) == 0 {
			return false
		}
		run = entries[0].(map[string]any)["id"].(string)
		return true
	})
	worker()
	runPath := "/runs/" + run + "/reconcile"
	request(t, router, "POST", runPath, `{"confirmed_inactive":true}`, "", 200)
	parked := lookupPending(t, router, "/pending?target="+work+"&state=parked")
	if len(parked) != 1 || parked[0].(map[string]any)["schedule_id"] != schedule {
		t.Fatalf("expected an unprocessed occurrence held for later retry: %v", parked)
	}
	inputID := parked[0].(map[string]any)["id"]
	request(t, router, "POST", "/schedules/"+schedule+"/cancel", "", "", 200)
	assertCancelled := func() {
		t.Helper()
		active := lookupPending(t, router, "/pending?target="+work)
		cancelled := lookupPending(t, router, "/pending?target="+work+"&state=cancelled")
		if len(active) != 0 || len(cancelled) != 1 || cancelled[0].(map[string]any)["id"] != inputID {
			t.Fatalf("obsolete schedule occurrence did not remain cancelled in history: active=%v cancelled=%v", active, cancelled)
		}
	}
	assertCancelled()
	// Older versions changed the schedule revision but left its input parked.
	fixture(t, db, `UPDATE pending_events SET state='parked' WHERE id=?`, inputID)
	available := request(t, router, http.MethodGet, "/runs/"+run, "", "", http.StatusOK)
	if available["retryable_parked_inputs"] != nil {
		t.Fatalf("the archived run advertised an obsolete schedule occurrence for retry: %v", available)
	}
	request(t, router, "POST", runPath, `{"confirmed_inactive":true,"retry":true}`, "", 200)
	assertCancelled()
}

func TestActiveCancellationKeepsItsHoldUntilRuntimeConfirmsExit(t *testing.T) {
	db, router := pagingRouter(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	hc := filepath.Join(root, "fixture-hc")
	script := `#!/bin/sh
case "$1" in
ls) printf '{"terminals":[{"address":"local:one"}]}' ;;
get)
	if [ -f "$PMC_TEST_CTL_DIR/finished" ]; then status=finished; else status=live; fi
	printf '{"address":"local:one","state":"%s"}' "$status" ;;
kill) printf 'requested' > "$PMC_TEST_CTL_DIR/stop" ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(hc, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_HC_BIN", hc)
	t.Setenv("PMC_TEST_CTL_DIR", root)

	run := request(t, router, http.MethodPost, "/runs", `{"target_kind":"manager","target":"weekly","prompt":"Review deliveries"}`, "", http.StatusAccepted)
	id := run["id"].(string)
	path := "/runs/" + id
	fixture(t, db, `UPDATE runs SET status='running',attempt=1,execution_host=?,execution_ref='local:one',slot='manager' WHERE id=?`, host, id)

	request(t, router, http.MethodPost, path+"/cancel", "", "", http.StatusConflict)
	if _, err := os.Stat(filepath.Join(root, "stop")); err != nil {
		t.Fatal("runtime did not receive a stop request")
	}
	held := request(t, router, http.MethodGet, path, "", "", http.StatusOK)
	if held["status"] != "running" || held["manual_hold"] != true {
		t.Fatalf("unconfirmed cancellation released the active run: %v", held)
	}
	request(t, router, http.MethodPost, path+"/resume", "", "", http.StatusConflict)

	if err := os.WriteFile(filepath.Join(root, "finished"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cancelled := request(t, router, http.MethodPost, path+"/cancel", "", "", http.StatusOK)
	if cancelled["status"] != "cancelled" || cancelled["needs_review"] != true {
		t.Fatalf("terminal exit incorrectly completed the work: %v", cancelled)
	}
	reconciled := request(t, router, http.MethodPost, path+"/reconcile", `{"confirmed_inactive":true}`, "", http.StatusOK)
	if reconciled["manual_hold"] != false || reconciled["needs_review"] != false {
		t.Fatalf("confirmed reconciliation did not release the hold: %v", reconciled)
	}
}
