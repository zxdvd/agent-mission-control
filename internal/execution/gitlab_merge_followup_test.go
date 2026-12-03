package execution_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestGitLabMergeFollowupReportsBackToOriginalWorkWithoutHarness(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_HC_BIN", t.TempDir()+"/absent")
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Review fixture delivery","continuation_md":"Wait for the merge","acceptance_md":"Verify the test environment"}`, "", 201)["id"].(string)
	const uri = "https://gitlab.example.test/fixture/widget/-/merge_requests/21"
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q,"relation":"produces"}`, uri, work), "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	schedule := request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)["id"].(string)
	const next = "Ask the test owner for the staging evidence"
	saved := request(t, router, "PATCH", "/work/"+work, fmt.Sprintf(`{"continuation_md":%q}`, next), "", 200)
	merged := time.Now().UTC()
	mergedAt := merged.Format("2006-01-02T15:04:05.000000000Z")
	setSCMDetail(t, db, artifact, merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, mergedAt))
	// A newer Watch can temporarily lose the merge timestamp.
	setSCMDetail(t, db, artifact, merged, `{"provider":"gitlab","merge":"merged"}`)
	unconfirmed := lookupPending(t, router, "/pending?target="+work)
	if len(unconfirmed) != 1 || unconfirmed[0].(map[string]any)["waiting"].(map[string]any)["code"] != "merge_detail_unconfirmed" {
		t.Fatalf("missing merge proof must leave the scheduled input waiting: %v", unconfirmed)
	}
	// Waiting for the original Work to become available may outlast the feed window.
	// A fresh Watch of the same merge keeps the original provider timestamp.
	t.Setenv("PMC_SCM_HISTORY", "1ns")
	setSCMDetail(t, db, artifact, merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, mergedAt))
	if queued := lookupPending(t, router, "/pending?target="+work); len(queued) != 1 || queued[0].(map[string]any)["waiting"] != nil {
		t.Fatalf("fresh confirmation of this pending merge must be eligible without a native harness: %v", queued)
	}
	checkout := t.TempDir()
	request(t, router, "POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","cwd":%q,"prompt":"Review test evidence"}`, work, checkout), "", 202)
	stop := startWorker(t, db)
	defer stop()
	var runID string
	waitFor(t, func() bool {
		row := request(t, router, "GET", "/schedules/"+schedule, "", "", 200)
		if latest, ok := row["latest_run"].(map[string]any); ok && latest["status"] == "finished" {
			runID = latest["id"].(string)
			return true
		}
		return false
	})
	run := request(t, router, "GET", "/runs/"+runID, "", "", 200)
	if run["work_id"] != work || run["profile"] != "pmc-readonly" || run["session_id"] != nil || run["attach"] != nil || run["model_selection"] != nil {
		t.Fatalf("server-side follow-up reported incorrect execution identity: %v", run)
	}
	result := run["checkpoint"].(map[string]any)
	summary := result["summary"].(string)
	if !strings.Contains(summary, uri) || !strings.Contains(summary, mergedAt) || result["next"] != next {
		t.Fatalf("handoff missing exact MR, merge evidence or current instructions: %v", result)
	}
	got := request(t, router, "GET", "/work/"+work, "", "", 200)
	if got["revision"] != saved["revision"] || got["continuation_md"] != next || got["acceptance_md"] != "Verify the test environment" || got["status"] != "open" {
		t.Fatalf("the receipt changed the original Work: %v", got)
	}
	latest := got["progress"].(map[string]any)["latest"].([]any)
	if len(latest) != 1 || latest[0].(map[string]any)["id"] != runID || latest[0].(map[string]any)["summary"] != summary {
		t.Fatalf("missing follow-up in Work progress: %v", latest)
	}
	handled := lookupPending(t, router, "/pending?target="+work+"&state=handled")
	if len(handled) != 1 || handled[0].(map[string]any)["schedule_id"] != schedule {
		t.Fatalf("merge receipt did not settle the single scheduled input: %v", handled)
	}
	stop()
	// A later continuation must still inherit the operator's native binding.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	continued, err := execution.QueueChatWork(context.Background(), tx, "fixture-continuation", execution.Dispatch{Target: work, Prompt: "Continue verification"}, runID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if continued.Profile != "dsh" || continued.CWD != checkout {
		t.Fatalf("read-only receipt replaced the prior native binding: %#v", continued.Dispatch)
	}
}

func TestGitLabMergeInputStaysSeparateFromNativeWorkAndHonorsCancellation(t *testing.T) {
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Isolated fixture check"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/fixture/widget/-/merge_requests/42","work_id":%q}`, work), "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	schedule := request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)["id"].(string)
	request(t, router, "POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"pmc-readonly","prompt":"Arbitrary native instruction"}`, work), "", 400)
	native := request(t, router, "POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"Read the operator's separate note"}`, work), "", 202)["id"].(string)
	request(t, router, "POST", "/runs/"+native+"/takeover", "", "", 200)
	merged := time.Now().UTC()
	setSCMDetail(t, db, artifact, merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.Format(time.RFC3339Nano)))
	inputForSchedule := func(state string) map[string]any {
		t.Helper()
		for _, raw := range lookupPending(t, router, "/pending?target="+work+"&state="+state) {
			row := raw.(map[string]any)
			if row["schedule_id"] == schedule {
				return row
			}
		}
		return nil
	}
	if wait := inputForSchedule("queued")["waiting"].(map[string]any); wait["code"] != "manual_hold" || wait["run_id"] != native {
		t.Fatalf("operator hold did not reserve this Work: %v", wait)
	}
	stop := startWorker(t, db)
	defer stop()
	request(t, router, "POST", "/runs/"+native+"/resume", "", "", 200)
	waitFor(t, func() bool {
		row := request(t, router, "GET", "/runs/"+native, "", "", 200)
		return row["status"] == "running"
	})
	row := inputForSchedule("queued")
	if row == nil || row["waiting"].(map[string]any)["run_id"] != native {
		t.Fatalf("native Work captured the merge input: %v", row)
	}
	request(t, router, "POST", "/schedules/"+schedule+"/cancel", "", "", 200)
	if got := inputForSchedule("cancelled"); got == nil {
		t.Fatalf("cancelling a queued follow-up did not cancel its scoped input")
	}
	if receipt := request(t, router, "GET", "/schedules/"+schedule, "", "", 200)["latest_run"]; receipt != nil {
		t.Fatalf("cancelled follow-up acquired a Run: %v", receipt)
	}
}

func TestQueuedGitLabMergeRechecksOriginalArmAndSubsequentOpenWatch(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Verify chronology"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/fixture/widget/-/merge_requests/44","work_id":%q}`, work), "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Hour), `{"provider":"gitlab","merge":"open"}`)
	schedule := request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)["id"].(string)
	merged := time.Now().UTC()
	facts := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.Format(time.RFC3339Nano))
	setSCMDetail(t, db, artifact, merged, facts)
	assertBlocked := func() {
		t.Helper()
		rows := lookupPending(t, router, "/pending?target="+work)
		if len(rows) != 1 {
			t.Fatalf("expected one durable input: %v", rows)
		}
		wait, _ := rows[0].(map[string]any)["waiting"].(map[string]any)
		if wait["code"] != "merge_detail_unconfirmed" {
			t.Fatalf("contradictory timeline should block the queued merge receipt: %v", rows)
		}
	}
	// A repaired/imported arm receipt must agree with the baseline captured by the input.
	changeBaseline := func(source string) {
		t.Helper()
		_, err := db.Exec(`UPDATE events SET payload=json_set(payload,'$.baseline_at',?) WHERE kind='schedule.gitlab_merge_armed' AND json_extract(payload,'$.schedule_id')=?`, source, schedule)
		if err != nil {
			t.Fatal(err)
		}
	}
	original := lookupPending(t, router, "/pending?target="+work)[0].(map[string]any)["payload"].(map[string]any)["baseline_at"].(string)
	changeBaseline(merged.Add(-30 * time.Minute).Format("2006-01-02T15:04:05.000000000Z"))
	assertBlocked()
	changeBaseline(original)
	setSCMDetail(t, db, artifact, time.Now(), `{"provider":"gitlab","merge":"open"}`)
	setSCMDetail(t, db, artifact, time.Now(), facts)
	assertBlocked()
}

func TestUnconfirmedGitLabMergeReceiptsDoNotStarveNativeDispatch(t *testing.T) {
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	artifact := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/fixture/widget/-/merge_requests/50"}`, "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	for range 500 {
		work := request(t, router, "POST", "/work", `{"title":"Fixture delivery follow-up"}`, "", 201)["id"].(string)
		request(t, router, "POST", "/work/"+work+"/artifacts/"+artifact, `{"relation":"produces"}`, "", 200)
		request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)
	}
	merged := time.Now()
	setSCMDetail(t, db, artifact, merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.Format(time.RFC3339Nano)))
	setSCMDetail(t, db, artifact, merged, `{"provider":"gitlab","merge":"merged"}`)
	work := request(t, router, "POST", "/work", `{"title":"Independent fixture assignment"}`, "", 201)["id"].(string)
	native := request(t, router, "POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"Read the assignment"}`, work), "", 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool { return request(t, router, "GET", "/runs/"+native, "", "", 200)["status"] == "running" })
	stop()
	// The native assignment must receive a turn before the scheduler individually
	// defers all 500 unconfirmed inputs, even on a fast test machine.
	var untouched bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
		WHERE e.kind='schedule.gitlab_merged' AND p.state='queued' AND p.updated_at=p.created_at)`).Scan(&untouched); err != nil {
		t.Fatal(err)
	}
	if !untouched {
		t.Fatal("native dispatch waited for every stale merge input to be rechecked")
	}
}

func TestDeskResumesAfterMergeReceiptForTheOriginalDelivery(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_HC_BIN", t.TempDir()+"/absent")
	db, router := scmWindowRouter(t)
	platform.Register(router.(chi.Router), db)
	const original = "Implement the remaining fix in A"
	work := request(t, router, "POST", "/work", fmt.Sprintf(`{"title":"Verify A and B","continuation_md":%q}`, original), "", 201)["id"].(string)
	create := func(n int) string {
		t.Helper()
		id := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/sample/demo/-/merge_requests/%d","relation":"produces","work_id":%q}`, n, work), "", 201)["id"].(string)
		setSCMDetail(t, db, id, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
		return id
	}
	a, b := create(71), create(72)
	resume := func() map[string]any {
		t.Helper()
		rows := request(t, router, "GET", "/overview/desk", "", "", 200)["resume"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != work {
			t.Fatalf("want original Work, got %v", rows)
		}
		return rows[0].(map[string]any)
	}
	expectHandoff := func(text string) {
		t.Helper()
		if row := resume(); row["next_step"] != nil || row["continuation"] != text {
			t.Fatalf("want current handoff %q, got %v", text, row)
		}
	}
	observeMerge := func(id string) {
		t.Helper()
		at := time.Now().UTC()
		setSCMDetail(t, db, id, at, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, at.Format(time.RFC3339Nano)))
	}
	arm := func(id string) string {
		t.Helper()
		return request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, id), "", 201)["id"].(string)
	}
	settle := func(id, sched string) {
		t.Helper()
		observeMerge(id)
		waitFor(t, func() bool {
			run, _ := request(t, router, "GET", "/schedules/"+sched, "", "", 200)["latest_run"].(map[string]any)
			return run["status"] == "finished"
		})
	}
	stop := startWorker(t, db)
	defer stop()
	expectHandoff(original)
	settle(b, arm(b))
	mixed := resume()
	partial, _ := mixed["next_step"].(map[string]any)
	if partial["artifact_id"] != b || partial["open"] != float64(1) || mixed["continuation"] != original {
		t.Fatalf("want B merge evidence and saved A instructions, got %v", mixed)
	}
	settle(a, arm(a))
	step, _ := resume()["next_step"].(map[string]any)
	if step["kind"] != "merged" || step["artifact_id"] != a || step["merged"] != float64(2) {
		t.Fatalf("want post-merge check for A, got %v", resume())
	}
	setSCMDetail(t, db, b, time.Now(), `{"provider":"gitlab","merge":"open"}`)
	pendingB := arm(b)
	const later = "Verify A in production"
	request(t, router, "PATCH", "/work/"+work, fmt.Sprintf(`{"continuation_md":%q}`, later), "", 200)
	expectHandoff(later)
	settle(b, pendingB)
	expectHandoff(later)
	if got := request(t, router, "GET", "/work/"+work, "", "", 200); got["status"] != "open" {
		t.Fatalf("Work was settled: %v", got)
	}
	runs := lookupPending(t, router, "/runs?target="+work)
	if len(runs) != 3 {
		t.Fatalf("want one receipt per wait, got %v", runs)
	}
	for _, r := range runs {
		if run := r.(map[string]any); run["profile"] != platform.MergeCheckProfile || run["status"] != "finished" {
			t.Fatalf("unexpected execution: %v", run)
		}
	}
}
