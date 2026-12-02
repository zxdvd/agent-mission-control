package execution_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
