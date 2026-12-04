package execution_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
)

func waitForLaunchFixture(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fixture did not reach %s", filepath.Base(path))
}

func putLaunchFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
		t.Fatal(err)
	}
}

func startLaunchFixture(t *testing.T, db *sql.DB, release string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := execution.Start(ctx, db)
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0600)
		cancel()
		<-done
	})
}

func steerLaunchFixture(t *testing.T, db *sql.DB, workID, runID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("could not steer while runtime call was blocked: %v", err)
	}
	defer tx.Rollback()
	blocking, err := execution.SteerChatWork(ctx, tx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if blocking != runID {
		t.Fatalf("steering saw %q instead of the active attempt %q", blocking, runID)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestChatStopConfirmationWaitsForInFlightLaunch(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_LAUNCH_FIXTURE", root)
	hc := filepath.Join(root, "launch-hc")
	putLaunchFixture(t, hc, `#!/bin/sh
case "$1" in
run)
  printf 'run\n' >> "$PMC_LAUNCH_FIXTURE/calls"
  touch "$PMC_LAUNCH_FIXTURE/entered"
  until test -f "$PMC_LAUNCH_FIXTURE/release"; do sleep 0.02; done
  printf '%s\n' '{"address":"t1","state":"live"}'
  ;;
ls)
  touch "$PMC_LAUNCH_FIXTURE/inspected"
  printf '%s\n' '{"terminals":[{"address":"t1"}]}'
  ;;
get) printf '%s\n' '{"address":"t1","state":"finished","exit_code":1}' ;;
*) exit 1 ;;
esac
`)
	t.Setenv("PMC_HC_BIN", hc)
	work := request(t, router, "POST", "/work", `{"title":"Launch gate"}`, "", 201)
	old := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "work", "target": work["id"], "profile": "codex", "prompt": "Original assignment",
	}, 202)
	runID := old["id"].(string)
	release := filepath.Join(root, "release")
	startLaunchFixture(t, db, release)
	waitForLaunchFixture(t, filepath.Join(root, "entered"))
	steerLaunchFixture(t, db, work["id"].(string), runID)

	started, finished := make(chan struct{}), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		close(started)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/runs/"+runID+"/cancel", nil))
		finished <- response
	}()
	<-started
	select {
	case response := <-finished:
		t.Fatalf("stop returned ahead of the in-flight launch: %d %s", response.Code, response.Body)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(root, "inspected")); !os.IsNotExist(err) {
		t.Fatalf("runtime was inspected before its launch returned: %v", err)
	}
	putLaunchFixture(t, release, "")
	select {
	case response := <-finished:
		if response.Code != http.StatusOK {
			t.Fatalf("confirmation returned %d: %s", response.Code, response.Body)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("confirmed stop did not release its attempt")
	}
	stopped := request(t, router, "GET", "/runs/"+runID, "", "", 200)
	if stopped["status"] != "cancelled" || stopped["manual_hold"] == true {
		t.Fatalf("terminal stop did not release the execution: %+v", stopped)
	}
	calls, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil || string(calls) != "run\n" {
		t.Fatalf("old attempt launched more than once: %q (%v)", calls, err)
	}
}

func TestChatStopDuringFailedPreparationSettlesWithoutRuntimeLaunch(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_LAUNCH_FIXTURE", root)
	dsh := filepath.Join(root, "prepare-dsh")
	putLaunchFixture(t, dsh, `#!/bin/sh
touch "$PMC_LAUNCH_FIXTURE/preparing"
until test -f "$PMC_LAUNCH_FIXTURE/release"; do sleep 0.02; done
exit 70
`)
	hc := filepath.Join(root, "prepare-hc")
	putLaunchFixture(t, hc, `#!/bin/sh
case "$1" in
ls) printf '%s\n' '{"terminals":[]}' ;;
run) touch "$PMC_LAUNCH_FIXTURE/unexpected-launch"; exit 1 ;;
*) exit 1 ;;
esac
`)
	t.Setenv("PMC_DSH_BIN", dsh)
	t.Setenv("PMC_HC_BIN", hc)
	work := request(t, router, "POST", "/work", `{"title":"Preparation gate"}`, "", 201)
	old := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "work", "target": work["id"], "profile": "dsh", "prompt": "Original assignment",
		"model": "deepseek-flash",
	}, 202)
	runID := old["id"].(string)
	release := filepath.Join(root, "release")
	startLaunchFixture(t, db, release)
	waitForLaunchFixture(t, filepath.Join(root, "preparing"))
	steerLaunchFixture(t, db, work["id"].(string), runID)
	putLaunchFixture(t, release, "")

	var status map[string]any
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		status = request(t, router, "GET", "/runs/"+runID, "", "", 200)
		if status["status"] == "cancelled" || status["needs_review"] == true {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status["status"] != "cancelled" || status["manual_hold"] == true || status["needs_review"] == true {
		t.Fatalf("preparation never launched but still blocks the Work scope: %+v", status)
	}
	if _, err := os.Stat(filepath.Join(root, "unexpected-launch")); !os.IsNotExist(err) {
		t.Fatalf("superseded preparation reached runtime launch: %v", err)
	}
}

func TestFirstPreparationFailureReleasesOnlyItsWorkScope(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_AGENT_CWD", root)
	dsh := filepath.Join(root, "failing-dsh")
	putLaunchFixture(t, dsh, "#!/bin/sh\nexit 1\n")
	t.Setenv("PMC_DSH_BIN", dsh)
	launches := filepath.Join(root, "launches")
	t.Setenv("PMC_TEST_LAUNCHES", launches)
	putLaunchFixture(t, os.Getenv("PMC_HC_BIN"), `#!/bin/sh
case "$1" in
run) echo "$*" >> "$PMC_TEST_LAUNCHES"; exit 1 ;;
ls) echo '{"terminals":[]}' ;;
*) exit 1 ;;
esac
`)
	work := request(t, router, "POST", "/work", `{"title":"Check a synthetic input"}`, "", 201)["id"].(string)
	dispatch := func(prompt, model string) string {
		return projectCWDRequest(t, router, "POST", "/runs", map[string]any{
			"target_kind": "work", "target": work, "profile": "dsh", "prompt": prompt, "model": model,
		}, 202)["id"].(string)
	}
	old := dispatch("Original input", "fixture-model")
	startWorker(t, db)
	var failed map[string]any
	waitFor(t, func() bool {
		failed = request(t, router, "GET", "/runs/"+old, "", "", 200)
		return failed["status"] == "failed"
	})
	if _, err := os.Stat(launches); !os.IsNotExist(err) {
		t.Fatalf("HC run was reached before preparation succeeded: %v", err)
	}
	if failed["needs_review"] != false || failed["retryable_parked_inputs"] != float64(1) ||
		failed["execution_ref"] != nil || failed["ended_at"] == nil || !strings.Contains(failed["error"].(string), "Runtime preparation failed") {
		t.Fatalf("unlaunched attempt did not retain its failure and park its input: %v", failed)
	}
	// New authorization reaches HC. Once launch is called, even a missing
	// receipt with no execution_ref must keep its review and claimed input.
	next := dispatch("New authorized input", "")
	waitFor(t, func() bool {
		run := request(t, router, "GET", "/runs/"+next, "", "", 200)
		return run["status"] == "unknown" && run["needs_review"] == true && run["execution_ref"] == nil
	})
	calls, err := os.ReadFile(launches)
	if err != nil || strings.Count(string(calls), "\n") != 1 || !strings.Contains(string(calls), "pmc.run_id="+next+" ") {
		t.Fatalf("expected only the new launch, got %q (%v)", calls, err)
	}
	if got := request(t, router, "GET", "/runs/"+old, "", "", 200); got["status"] != "failed" || got["retryable_parked_inputs"] != float64(1) {
		t.Fatalf("new dispatch replayed the original input: %v", got)
	}
}

func TestReminderPreparationFailureKeepsClaimedInputForReview(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_AGENT_CWD", root)
	// The Worker completes its first turn without a checkpoint. Reject only
	// the reminder's preparation by making its attempt directory unavailable.
	putLaunchFixture(t, os.Getenv("PMC_CODEX_BIN"), `#!/bin/sh
echo '{"type":"thread.started","thread_id":"fixture-thread"}'
echo '{"type":"turn.completed"}'
`)
	putLaunchFixture(t, os.Getenv("PMC_HC_BIN"), `#!/bin/sh
case "$1" in
run) until test "$1" = --; do shift; done; shift; "$@" >/dev/null && echo '{"address":"t1","state":"live"}' ;;
ls) echo '{"terminals":[{"address":"t1"}]}' ;;
get) echo '{"address":"t1","state":"finished","exit_code":0}' ;;
esac
`)
	work := request(t, router, "POST", "/work", `{"title":"Reminder preparation"}`, "", 201)["id"].(string)
	id := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "work", "target": work, "profile": "codex", "prompt": "Collect evidence",
	}, 202)["id"].(string)
	dir := filepath.Join(os.Getenv("PMC_RUNTIME_DIR"), id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	putLaunchFixture(t, filepath.Join(dir, "2"), "")
	startWorker(t, db)
	var run map[string]any
	waitFor(t, func() bool {
		run = request(t, router, "GET", "/runs/"+id, "", "", 200)
		return run["status"] == "failed"
	})
	if run["attempt"] != float64(2) || run["needs_review"] != true || !strings.Contains(run["error"].(string), "Runtime preparation failed") {
		t.Fatalf("failed reminder lost review of the already launched turn: %v", run)
	}
	if items := request(t, router, "GET", "/pending?target="+work+"&state=claimed", "", "", 200)["items"].([]any); len(items) != 1 {
		t.Fatalf("first attempt's input should remain claimed: %v", items)
	}
}
