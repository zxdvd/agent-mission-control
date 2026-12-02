package execution_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func managerRouter(t *testing.T, path string) (*sql.DB, http.Handler) {
	t.Helper()
	db, err := platform.Open(path, workFixtureMigration, execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	execution.Register(router, db)
	return db, router
}

func reviewFixture(t *testing.T, db *sql.DB, r http.Handler, state, reason string) string {
	t.Helper()
	run := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"default","profile":"codex","prompt":"Original task"}`, "", 202)
	id := run["id"].(string)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	// Replay the durable fields recorded after a runtime outcome on the previous version.
	if _, err := db.Exec(`INSERT INTO sessions(id,harness,host,cwd,native_id,profile,created_at,updated_at)
		VALUES('Ssn_closed','codex',?,?,'synthetic-session','codex','2026-06-30T00:00:00Z','2026-06-30T00:00:00Z')`, host, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE runs SET status=?,error=?,attempt=2,session_id='Ssn_closed',execution_ref='t2',
		ended_at=CASE WHEN ?='failed' THEN '2026-06-30T00:00:00Z' ELSE '' END, needs_review=(?<>'running'),
		slot=CASE WHEN ?='failed' THEN '' ELSE 'manager' END WHERE id=?`, state, reason, state, state, state, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO run_inputs(run_id,pending_id) SELECT ?,id FROM pending_events WHERE preferred_run=?`, id, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE pending_events SET state='claimed' WHERE preferred_run=?", id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestIndependentManagerDispatchPreservesCompletedUnsettledRun(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "pmc.db")
	db, r := managerRouter(t, path)
	first := reviewFixture(t, db, r, "failed", "Harness completed without a checkpoint")
	ordinary := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"default","profile":"codex","prompt":"Continue original kind of work"}`, "", 202)
	if ordinary["id"] == first || ordinary["status"] != "queued" || ordinary["waiting"].(map[string]any)["run_id"] != first {
		t.Fatalf("continuation needs its own queued receipt and blocker: %v", ordinary)
	}
	const input = `{"target_kind":"manager","target":"default","profile":"codex","prompt":"Original task","independent":true,"request_id":"separate-manager-task"}`
	job := request(t, r, "POST", "/runs", input, "", 202)
	id := job["id"].(string)
	if id == first || job["independent"] != true || job["target"] != "default" || job["waiting"].(map[string]any)["code"] != "runtime_unavailable" {
		t.Fatalf("independent request should have its own batch and ignore only the closed unresolved run: %v", job)
	}
	cards := request(t, r, "GET", "/runs?target_kind=manager", "", "", 200)["items"].([]any)
	foundBlocker := false
	for _, card := range cards {
		run := card.(map[string]any)
		if run["id"] == ordinary["id"] {
			foundBlocker = run["waiting"].(map[string]any)["run_id"] == first
		}
	}
	if !foundBlocker {
		t.Fatalf("queued Run list omitted its blocker: %v", cards)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, r = managerRouter(t, path)
	defer db.Close()
	if replay := request(t, r, "POST", "/runs", input, "", 202); replay["id"] != id || replay["independent"] != true {
		t.Fatalf("lost independent receipt after restart: %v", replay)
	}
	request(t, r, "POST", "/runs/"+id+"/cancel", "", "", 200)
	if replay := request(t, r, "POST", "/runs", input, "", 202); replay["id"] != id || replay["status"] != "cancelled" {
		t.Fatalf("retry recreated a cancelled independent request: %v", replay)
	}
	original := request(t, r, "GET", "/runs/"+first, "", "", 200)
	if original["status"] != "failed" || original["needs_review"] != true || original["checkpoint"] != nil {
		t.Fatalf("independent dispatch/cancel changed the unresolved attempt: %v", original)
	}
	items := request(t, r, "GET", "/pending?target=default", "", "", 200)["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["state"] != "claimed" || items[1].(map[string]any)["state"] != "queued" {
		t.Fatalf("A and the ordinary queued continuation should survive cancellation of B: %v", items)
	}
}

func TestIndependentManagerStillWaitsForUnsafeOutcomes(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	t.Setenv("PMC_MANAGER_SLOTS", "4")
	for _, tc := range []struct{ state, reason, want string }{
		{"unknown", "Runtime evidence unavailable", "reconcile"},
		{"failed", "Process ended without confirmed successful Harness completion (exit 0)", "reconcile"},
		{"running", "", "active_scope"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			db, r := managerRouter(t, filepath.Join(t.TempDir(), "pmc.db"))
			defer db.Close()
			first := reviewFixture(t, db, r, tc.state, tc.reason)
			job := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"default","profile":"codex","prompt":"Unrelated task","independent":true}`, "", 202)
			status := job["waiting"].(map[string]any)
			if status["code"] != tc.want || status["run_id"] != first {
				t.Fatalf("group blocker was misreported: %v", job)
			}
		})
	}
}

func TestIndependentManagerDeclinesExplicitSharedTargetsAndSessions(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, r := managerRouter(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	for _, input := range []string{
		`{"target_kind":"manager","target":"default","independent":true,"session_id":"Ssn_shared","prompt":"Independent"}`,
		`{"target_kind":"work","target":"W_shared","role":"manager","independent":true,"prompt":"Independent"}`,
		`{"role":"worker","independent":true,"prompt":"Independent"}`,
	} {
		request(t, r, "POST", "/runs", input, "", 400)
	}
}

func TestIndependentManagerUsesFreshSessionAfterRealHCClosure(t *testing.T) {
	hc := os.Getenv("PMC_TEST_HC")
	if hc == "" {
		t.Skip("set PMC_TEST_HC to the pinned Herdr Core executable for the local runtime integration test")
	}
	root := t.TempDir()
	xdg, err := os.MkdirTemp("/tmp", "pmc-hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(xdg) })
	harness := filepath.Join(root, "fixture")
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"PMC_RUNTIME_DISABLED": "0", "PMC_MANAGER_SLOTS": "4", "PMC_HC_BIN": hc, "PMC_CODEX_BIN": harness,
		"PMC_CLI_BIN": cli, "PMC_AGENT_CWD": root, "PMC_RUNTIME_DIR": filepath.Join(root, "runtime"),
		"HOME": root, "CODEX_HOME": filepath.Join(root, "codex"), "HC_SESSION": "independence-test",
		"XDG_CONFIG_HOME": filepath.Join(root, "config"), "XDG_STATE_HOME": filepath.Join(root, "state"), "XDG_RUNTIME_DIR": xdg,
	} {
		t.Setenv(key, value)
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "CODEX_HOME"} {
		if err := os.MkdirAll(os.Getenv(key), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = exec.Command(hc, "server", "stop").Run() })
	const fixture = `#!/bin/sh
set -eu
last=''
for last do :; done
case "$last" in
    *"original-manager-task"*)
        echo '{"type":"thread.started","thread_id":"native-old"}'
        touch original-live
        while [ ! -e release-original ]; do sleep .05; done
        ;;
    *"Only record the outcome"*)
        case "$*" in *resume*native-old*) ;; *) exit 11;; esac
        echo '{"type":"thread.started","thread_id":"native-old"}'
        ;;
    *"fresh-manager-task"*)
        case "$*" in *resume*) exit 12;; esac
        echo '{"type":"thread.started","thread_id":"native-fresh"}'
        printf '%s' "$PMC_EXECUTION_CONTEXT" > fresh-context
        while [ ! -e release-fresh ]; do sleep .05; done
        ;;
    *) exit 13 ;;
esac
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(harness, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	db, r := managerRouter(t, filepath.Join(root, "pmc.db"))
	defer db.Close()
	stop := startWorker(t, db)
	defer stop()
	first := request(t, r, "POST", "/runs", `{"role":"manager","profile":"codex","prompt":"original-manager-task"}`, "", 202)["id"].(string)
	get := func(id string) map[string]any { return request(t, r, "GET", "/runs/"+id, "", "", 200) }
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(root, "original-live"))
		return err == nil && get(first)["status"] == "running"
	})
	second := request(t, r, "POST", "/runs", `{"role":"manager","profile":"codex","prompt":"fresh-manager-task","independent":true}`, "", 202)
	fresh := second["id"].(string)
	waiting := second["waiting"].(map[string]any)
	if second["status"] != "queued" || waiting["code"] != "active_scope" || waiting["run_id"] != first {
		t.Fatalf("the independent job bypassed an active Manager: %v", second)
	}
	release := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	release("release-original")
	var context string
	waitFor(t, func() bool {
		secret, _ := os.ReadFile(filepath.Join(root, "fresh-context"))
		context = string(secret)
		return len(context) == 64
	})
	firstRun := get(first)
	if firstRun["status"] != "failed" || firstRun["attempt"] != float64(2) || firstRun["error"] != "Harness completed without a checkpoint" || firstRun["needs_review"] != true {
		t.Fatalf("first Run did not retain its genuine missing-checkpoint outcome: %v", firstRun)
	}
	got := request(t, r, "GET", "/context", "", context, 200)
	inputs := got["inputs"].([]any)
	if len(inputs) != 1 || !strings.Contains(inputs[0].(map[string]any)["payload"].(map[string]any)["prompt"].(string), "fresh-manager-task") {
		t.Fatalf("fresh job received another responsibility's input: %v", got)
	}
	if freshRun := get(fresh); freshRun["session_id"] == firstRun["session_id"] || freshRun["independent"] != true {
		t.Fatalf("fresh Manager job reused the unreviewed native session: %v", freshRun)
	}
	request(t, r, "POST", "/checkpoint", `{"summary":"Fresh isolated fixture completed"}`, context, 200)
	release("release-fresh")
	waitFor(t, func() bool { return get(fresh)["status"] == "finished" })
	items := request(t, r, "GET", "/pending?target=default", "", "", 200)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["state"] != "claimed" || get(first)["needs_review"] != true {
		t.Fatalf("fresh job modified A or its claimed input: %v", items)
	}
}

func TestMigratedManagerRunIsHistoryOnThisHost(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, app := managerRouter(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	post := func(prompt string) string {
		return request(t, app, "POST", "/runs", `{"role":"manager","prompt":"`+prompt+`"}`, "", 202)["id"].(string)
	}
	old := post("old smoke test")
	if _, err := db.Exec(`INSERT INTO sessions(id,harness,host,cwd,native_id,profile,created_at,updated_at)
		VALUES('Ssn_mac','codex','old-mac.example.invalid','/Users/previous/work','original-native-id','codex','2025-01-01','2025-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE runs SET session_id='Ssn_mac',cwd='/Users/previous/work',execution_ref='old-terminal' WHERE id=?", old); err != nil {
		t.Fatal(err)
	}
	current := post("current instruction")
	if current == old {
		t.Fatal("current dispatch attached to the imported run")
	}
	for _, path := range []string{"/runs?active=true", "/pending"} {
		items := request(t, app, "GET", path, "", "", 200)["items"].([]any)
		if len(items) != 1 || strings.Contains(fmt.Sprint(items), "old smoke test") {
			t.Fatal(path, items)
		}
	}
	for _, path := range []string{"/pending?state=history", "/pending?state=all"} {
		items := request(t, app, "GET", path, "", "", 200)["items"].([]any)
		if !strings.Contains(fmt.Sprint(items), "old smoke test") {
			t.Fatal(path, items)
		}
	}
	detail := request(t, app, "GET", "/runs/"+old, "", "", 200)
	if detail["location_reason"] != "foreign_host" || detail["attach"] != nil || detail["work_id"] != nil || detail["session_id"] != "Ssn_mac" {
		t.Fatal(detail)
	}
	request(t, app, "POST", "/runs/"+old+"/resume", `{}`, "", 409)
}
