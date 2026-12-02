package execution_test

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const concurrencyPath = "/runtime/concurrency"

func concurrencyRouter(t *testing.T, path string) (*sql.DB, http.Handler) {
	t.Helper()
	db, err := platform.Open(path, workFixtureMigration, execution.Migration, execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	execution.Register(r, db)
	return db, r
}

func TestConcurrencyOverrideSurvivesRestartAndProtectsRuntimeHold(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_WORK_SLOTS", "4")
	t.Setenv("PMC_URGENT_SLOTS", "2")
	t.Setenv("PMC_MANAGER_SLOTS", "5")
	path := filepath.Join(t.TempDir(), "pmc.db")
	db, r := concurrencyRouter(t, path)
	assertConcurrency(t, request(t, r, "GET", concurrencyPath, "", "", 200), 4, 2, 5, 0, "environment")
	request(t, r, "PATCH", concurrencyPath, `{"work":0,"urgent":1,"revision":0}`, "", 400)
	request(t, r, "PATCH", concurrencyPath, `{"work":1,"urgent":51,"revision":0}`, "", 400)
	request(t, r, "PATCH", concurrencyPath, `{"work":1,"urgent":1,"revision":0,"manager":1}`, "", 400)
	assertConcurrency(t, request(t, r, "PATCH", concurrencyPath, `{"work":1,"urgent":0,"revision":0}`, "", 200), 1, 0, 5, 1, "database")
	stale := request(t, r, "PATCH", concurrencyPath, `{"work":3,"urgent":2,"revision":0}`, "", 409)
	if stale["error"].(map[string]any)["code"] != "revision_conflict" {
		t.Fatalf("stale update returned %v", stale)
	}
	assertConcurrency(t, stale["current"].(map[string]any), 1, 0, 5, 1, "database")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PMC_MANAGER_SLOTS", "6")
	db, r = concurrencyRouter(t, path)
	defer db.Close()
	assertConcurrency(t, request(t, r, "GET", concurrencyPath, "", "", 200), 1, 0, 6, 1, "database")
	slots := request(t, r, "GET", "/runtime", "", "", 200)["slots"].(map[string]any)
	if slots["work"] != float64(1) || slots["urgent"] != float64(0) || slots["manager"] != float64(6) {
		t.Fatalf("runtime status does not show saved slots: %v", slots)
	}
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	assertConcurrency(t, request(t, r, "GET", concurrencyPath, "", "", 200), 4, 2, 6, 0, "disabled")
	request(t, r, "PATCH", concurrencyPath, `{"work":3,"urgent":2,"revision":1}`, "", 409)
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	assertConcurrency(t, request(t, r, "GET", concurrencyPath, "", "", 200), 1, 0, 6, 1, "database")
}

func TestWorkerAppliesConcurrencyChangesToNewClaims(t *testing.T) {
	root := t.TempDir()
	hc := filepath.Join(root, "fixture-hc")
	fixture := `#!/bin/sh
case "$1" in
run|get) printf '%s\n' '{"address":"fixture:terminal","state":"live"}' ;;
ls) printf '%s\n' '{"terminals":[{"address":"fixture:terminal","state":"live"}]}' ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(hc, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"PMC_RUNTIME_DISABLED": "0", "PMC_WORK_SLOTS": "2", "PMC_URGENT_SLOTS": "0", "PMC_MANAGER_SLOTS": "1",
		"PMC_HC_BIN": hc, "PMC_CODEX_BIN": hc, "PMC_CLI_BIN": hc, "PMC_AGENT_CWD": root, "PMC_RUNTIME_DIR": filepath.Join(root, "runtime"),
	} {
		t.Setenv(key, value)
	}
	db, r := concurrencyRouter(t, filepath.Join(root, "pmc.db"))
	defer db.Close()
	stop := startWorker(t, db)
	defer stop()
	newRun := func(payload string) string {
		return "/runs/" + request(t, r, "POST", "/runs", payload, "", 202)["id"].(string)
	}
	status := func(run string) any { return request(t, r, "GET", run, "", "", 200)["status"] }
	first := newRun(`{"prompt":"First worker"}`)
	waitFor(t, func() bool { return status(first) == "running" })
	request(t, r, "PATCH", concurrencyPath, `{"work":1,"urgent":0,"revision":0}`, "", 200)
	second := newRun(`{"prompt":"Second worker"}`)
	manager := newRun(`{"prompt":"Manager","role":"manager","profile":"codex"}`)
	waitFor(t, func() bool { return status(manager) == "running" })
	if status(first) != "running" || status(second) != "queued" {
		t.Fatal("reducing worker slots must keep the active run and delay the next claim")
	}
	request(t, r, "PATCH", concurrencyPath, `{"work":2,"urgent":0,"revision":1}`, "", 200)
	waitFor(t, func() bool { return status(second) == "running" })
}

func assertConcurrency(t *testing.T, data map[string]any, work, urgent, manager, revision int, source string) {
	t.Helper()
	if data["work"] != float64(work) || data["urgent"] != float64(urgent) || data["manager"] != float64(manager) ||
		data["revision"] != float64(revision) || data["source"] != source {
		t.Fatalf("unexpected runtime concurrency: %v", data)
	}
}
