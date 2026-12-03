package execution_test

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func failedManagerHandoff(t *testing.T) (*sql.DB, http.Handler, string, string) {
	t.Helper()
	db, router, cwd := projectCWDRouter(t)
	projectCWDRequest(t, router, "POST", "/schedules", map[string]any{
		"target_kind": "manager", "target": "batch", "role": "manager", "profile": "codex", "cwd": cwd, "prompt": "Inspect two receipts", "at": "2020-01-01T00:00:00Z",
	}, 201)
	stop := startWorker(t, db)
	var token, rid string
	waitFor(t, func() bool {
		runs := request(t, router, "GET", "/runs?target=batch&status=running", "", "", 200)["items"].([]any)
		if len(runs) != 1 {
			return false
		}
		rid = runs[0].(map[string]any)["id"].(string)
		v, err := os.ReadFile(filepath.Join(cwd, strings.ToLower(rid)+".context"))
		token = string(v)
		return err == nil && len(token) == 64 && request(t, router, "GET", "/runs/"+rid, "", "", 200)["status"] == "running"
	})
	cp := request(t, router, "POST", "/checkpoint", `{"summary":"Two receipts saved","next":"Inspect the results","after":"1h"}`, token, 200)
	stop()
	fixture(t, db, "UPDATE runs SET status='failed',needs_review=1,ended_at=?,slot='' WHERE id=?", pageTestTime, rid)
	return db, router, rid, cp["handoff_schedule_id"].(string)
}

func TestReconcilePreservesReviewedManagerHandoff(t *testing.T) {
	db, router, rid, sid := failedManagerHandoff(t)
	schedulePath, reconcile := "/schedules/"+sid, "/runs/"+rid+"/reconcile"
	edited := request(t, router, "PATCH", schedulePath, `{"at":"2020-01-02T00:00:00Z","revision":1}`, "", 200)
	keep := map[string]any{"confirmed_inactive": true, "keep_schedule_id": sid, "keep_schedule_revision": edited["revision"]}
	t.Run("concurrent confirmations", func(t *testing.T) {
		for _, name := range []string{"first", "second"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := projectCWDRequest(t, router, "POST", reconcile, keep, 200)
				if r["needs_review"] != false || r["status"] != "failed" {
					t.Fatalf("expected confirmed failed Manager, got %v", r)
				}
			})
		}
	})

	retry := request(t, router, "POST", reconcile, `{"confirmed_inactive":true,"retry":true}`, "", 200)
	if retry["requeued_inputs"] != float64(0) {
		t.Fatalf("retried input with a preserved handoff: %v", retry)
	}
	s := request(t, router, "GET", schedulePath, "", "", 200)
	if s["state"] != "active" || s["revision"] != edited["revision"] || s["next_due_at"] != edited["next_due_at"] {
		t.Fatalf("reviewed handoff changed: %v", s)
	}
	parked := lookupPending(t, router, "/pending?target=batch&state=parked")
	if len(parked) != 1 {
		t.Fatalf("original inputs: %v", parked)
	}
	startWorker(t, db)
	waitFor(t, func() bool {
		return len(lookupPending(t, router, "/pending?target=batch&state=claimed")) == 1
	})
	next := lookupPending(t, router, "/pending?target=batch&state=claimed")[0].(map[string]any)
	if next["schedule_id"] != sid || next["id"] == parked[0].(map[string]any)["id"] {
		t.Fatalf("claimed wrong successor: %v", next)
	}
	runs := request(t, router, "GET", "/runs?target=batch", "", "", 200)["items"].([]any)
	if len(runs) != 2 {
		t.Fatalf("expected original and one successor Run: %v", runs)
	}

}

func TestKeepHandoffRejectsStaleOrIneligibleRecovery(t *testing.T) {
	db, router, rid, sid := failedManagerHandoff(t)
	rpath, spath := "/runs/"+rid, "/schedules/"+sid
	edited := request(t, router, "PATCH", spath, `{"after":"2h","revision":1}`, "", 200)
	keep := func(body map[string]any, status int) {
		t.Helper()
		projectCWDRequest(t, router, "POST", rpath+"/reconcile", body, status)
		if len(lookupPending(t, router, "/pending?target=batch&state=claimed")) != 1 || request(t, router, "GET", rpath, "", "", 200)["needs_review"] != true {
			t.Fatal("rejected recovery changed the original Run or input")
		}
	}
	keep(map[string]any{"confirmed_inactive": true, "keep_schedule_id": nil, "keep_schedule_revision": nil}, 400)
	body := map[string]any{"confirmed_inactive": true, "keep_schedule_id": sid, "keep_schedule_revision": 1}
	keep(body, 409)
	if got := request(t, router, "GET", spath, "", "", 200); got["next_due_at"] != edited["next_due_at"] || got["revision"] != edited["revision"] {
		t.Fatalf("lost operator edit: %v", got)
	}
	body["keep_schedule_revision"] = edited["revision"]
	body["retry"] = true
	keep(body, 400)
	delete(body, "retry")
	body["confirmed_inactive"] = false
	keep(body, 409)
	body["confirmed_inactive"] = true
	body["keep_schedule_id"] = request(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"batch","after":"1h","prompt":"Other arrangement"}`, "", 201)["id"]
	keep(body, 409)
	delete(body, "keep_schedule_id")
	keep(body, 400)
	body["keep_schedule_id"] = sid
	fixture(t, db, "UPDATE runs SET status='unknown' WHERE id=?", rid)
	keep(body, 409)
	fixture(t, db, "UPDATE runs SET status='failed', manual_hold=1 WHERE id=?", rid)
	keep(body, 409)
	fixture(t, db, "UPDATE runs SET manual_hold=0 WHERE id=?", rid)
	fixture(t, db, "UPDATE sessions SET paused=1 WHERE id=(SELECT session_id FROM runs WHERE id=?)", rid)
	keep(body, 409)
	fixture(t, db, "UPDATE sessions SET paused=0 WHERE id=(SELECT session_id FROM runs WHERE id=?)", rid)
	for _, action := range []string{"pause", "cancel"} {
		s := request(t, router, "POST", spath+"/"+action, "", "", 200)
		body["keep_schedule_revision"] = s["revision"]
		keep(body, 409)
		if got := request(t, router, "GET", spath, "", "", 200); got["state"] != s["state"] || got["revision"] != s["revision"] {
			t.Fatalf("revived schedule: %v", got)
		}
	}
}

func TestDefaultReconcileStillWithdrawsManagerHandoff(t *testing.T) {
	_, router, rid, sid := failedManagerHandoff(t)
	request(t, router, "POST", "/runs/"+rid+"/reconcile", `{"confirmed_inactive":true}`, "", 200)
	if s := request(t, router, "GET", "/schedules/"+sid, "", "", 200); s["state"] != "cancelled" {
		t.Fatalf("default reconcile left the handoff active: %v", s)
	}
	retried := request(t, router, "POST", "/runs/"+rid+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", 200)
	if retried["requeued_inputs"] != float64(1) {
		t.Fatalf("default reconciliation lost its retry: %v", retried)
	}
}

func TestKeepHandoffHonorsWithdrawalOfTheOriginatingSchedule(t *testing.T) {
	_, router, rid, sid := failedManagerHandoff(t)
	claimed := lookupPending(t, router, "/pending?target=batch&state=claimed")
	source := claimed[0].(map[string]any)["schedule_id"].(string)
	request(t, router, "POST", "/schedules/"+source+"/cancel", "", "", 200)
	projectCWDRequest(t, router, "POST", "/runs/"+rid+"/reconcile", map[string]any{"confirmed_inactive": true, "keep_schedule_id": sid, "keep_schedule_revision": 1}, 409)
	if run := request(t, router, "GET", "/runs/"+rid, "", "", 200); run["needs_review"] != true {
		t.Fatalf("released the withdrawn batch: %v", run)
	}
}

func TestKeepHandoffRejectsRetargetedOrMissingCheckout(t *testing.T) {
	_, router, rid, sid := failedManagerHandoff(t)
	path := "/schedules/" + sid
	for _, edit := range []map[string]any{
		{"target": "other-manager"},
		{"target": "batch", "session_id": "", "cwd": filepath.Join(t.TempDir(), "removed-checkout")},
	} {
		s := projectCWDRequest(t, router, "PATCH", path, edit, 200)
		projectCWDRequest(t, router, "POST", "/runs/"+rid+"/reconcile", map[string]any{
			"confirmed_inactive": true, "keep_schedule_id": sid, "keep_schedule_revision": s["revision"],
		}, 409)
		if run := request(t, router, "GET", "/runs/"+rid, "", "", 200); run["needs_review"] != true {
			t.Fatalf("released invalid handoff: %v", run)
		}
	}
}
