package execution_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// These execution tests exercise global Manager scopes and only need scheduler target lookups.
const workFixtureMigration = `-- +goose Up
CREATE TABLE work_items (id TEXT PRIMARY KEY, status TEXT NOT NULL);
CREATE TABLE artifacts (id TEXT PRIMARY KEY, kind TEXT NOT NULL, external_updated_at TEXT NOT NULL DEFAULT '', snapshot_json TEXT NOT NULL DEFAULT '{}');
CREATE TABLE missions (id TEXT PRIMARY KEY, kind TEXT NOT NULL);
`

func request(t *testing.T, r http.Handler, method, path, body, token string, status int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("X-PMC-Execution-Context", token)
	}
	res := httptest.NewRecorder()
	r.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, res.Code, status, res.Body.String())
	}
	var data map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDispatchKeepsResponsibilityWithoutRuntime(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(t.TempDir()+"/pmc.db", execution.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	execution.Register(r, db)
	payload := `{"target_kind":"manager","target":"weekly","prompt":"Review open work","role":"manager","request_id":"one"}`
	a := request(t, r, "POST", "/runs", payload, "", 202)
	b := request(t, r, "POST", "/runs", payload, "", 202)
	if a["id"] == nil || a["id"] != b["id"] || a["status"] != "queued" {
		t.Fatalf("dispatch coalescing lost its durable identity: %v %v", a, b)
	}
	request(t, r, "POST", "/checkpoint", `{"summary":"not my run"}`, "", 401)
	request(t, r, "POST", "/checkpoint", `{"summary":"not my run"}`, "incorrect", 401)
	pending := request(t, r, "GET", "/pending?target=weekly", "", "", 200)
	if len(pending["items"].([]any)) != 1 {
		t.Fatalf("expected one pending input, got %v", pending)
	}
}

func TestDueSchedulesStayQueuedAcrossRestartWithoutRuntime(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := t.TempDir() + "/pmc.db"
	open := func() (*sql.DB, http.Handler) {
		t.Helper()
		db, err := platform.Open(path, workFixtureMigration, execution.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
		if err != nil {
			t.Fatal(err)
		}
		r := chi.NewRouter()
		execution.Register(r, db)
		return db, r
	}
	db, r := open()
	first := request(t, r, "POST", "/schedules", `{"target_kind":"manager","target":"weekly","prompt":"Inspect open work","skill":"pmc-manager","at":"2020-01-01T00:00:00Z"}`, "", 201)
	old := request(t, r, "POST", "/schedules", `{"target_kind":"manager","target":"weekly","prompt":"Cancel me","at":"2020-01-01T00:00:00Z"}`, "", 201)
	request(t, r, "POST", "/schedules/"+old["id"].(string)+"/cancel", "", "", 200)
	recurring := request(t, r, "POST", "/schedules", `{"target_kind":"manager","target":"weekly","prompt":"Repeat","every":"100ms"}`, "", 201)
	time.Sleep(350 * time.Millisecond)
	stop := startWorker(t, db)
	query := func() map[string]any { return request(t, r, "GET", "/pending?target=weekly", "", "", 200) }
	waitFor(t, func() bool { return len(query()["items"].([]any)) >= 2 })
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, r = open()
	defer db.Close()
	stop = startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		state := request(t, r, "GET", "/schedules/"+recurring["id"].(string), "", "", 200)
		return state["last_dispatch_at"] != nil
	})
	pending := query()["items"].([]any)
	if len(pending) != 2 {
		t.Fatalf("expected one durable request per schedule, got %v", pending)
	}
	if got := request(t, r, "GET", "/schedules/"+first["id"].(string), "", "", 200)["state"]; got != "completed" {
		t.Fatalf("once schedule state %v", got)
	}
	for _, value := range pending {
		if p := value.(map[string]any); p["state"] != "queued" || p["schedule_id"] == old["id"] {
			t.Fatalf("invalid pending input: %v", p)
		}
	}
	var role, prompt string
	if err := db.QueryRow("SELECT role,prompt FROM pending_events WHERE schedule_id=?", first["id"]).Scan(&role, &prompt); err != nil {
		t.Fatal(err)
	}
	if role != "manager" || prompt != "Inspect open work\nUse the pmc-manager skill." {
		t.Fatalf("scheduled Manager role=%q prompt=%q", role, prompt)
	}
	events := request(t, r, "GET", "/events?target=weekly", "", "", 200)["items"].([]any)
	var missed bool
	for _, raw := range events {
		p := raw.(map[string]any)["payload"].(map[string]any)
		if p["schedule_id"] == recurring["id"] && p["missed"].(float64) >= 1 {
			missed = true
		}
	}
	if !missed {
		t.Fatalf("missed periods absent from schedule events: %v", events)
	}
}

func startWorker(t *testing.T, db *sql.DB) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := execution.Start(ctx, db)
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}

func TestHCSettlesOnlyClaimedInputsAndRejectsAnOldAttempt(t *testing.T) {
	hc := os.Getenv("PMC_TEST_HC")
	if hc == "" {
		t.Skip("set PMC_TEST_HC to the pinned Herdr Core executable for the local runtime integration test")
	}
	root := t.TempDir()
	socketDir, err := os.MkdirTemp("/tmp", "pmc-hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	for key, value := range map[string]string{
		"PMC_HC_BIN": hc, "PMC_AGENT_CWD": root, "PMC_RUNTIME_DIR": filepath.Join(root, "runtime"),
		"PMC_RUNTIME_DISABLED": "0", "HC_SESSION": "pmc-test", "PMC_CLI_BIN": filepath.Join(root, "tool's binary"), "PMC_CODEX_BIN": filepath.Join(root, "fixture-codex"),
		"XDG_CONFIG_HOME": filepath.Join(root, "config"), "XDG_STATE_HOME": filepath.Join(root, "state"), "XDG_RUNTIME_DIR": socketDir,
	} {
		t.Setenv(key, value)
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		if err := os.MkdirAll(os.Getenv(key), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = exec.Command(hc, "server", "stop").Run() })
	const fixture = `#!/bin/sh
set -eu
last=''
for last do :; done
context=$(printf '%s\n' "$last" | sed -n 's/^    \(.* context\)$/\1/p')
[ -n "$context" ] || exit 10
env PATH=/usr/bin:/bin /bin/sh -c "$context"
case "$*" in
    *resume*) turn=2; case "$*" in *native-test-id*) ;; *) exit 11;; esac;;
    *) turn=1;;
esac
echo '{"type":"thread.started","thread_id":"native-test-id"}'
printf '%s' "$PMC_EXECUTION_CONTEXT" > "token$turn"
while [ ! -f "finish$turn" ]; do sleep 0.05; done
echo '{"type":"turn.completed"}'
`
	cli := "#!/bin/sh\n[ \"$1\" = context ] || exit 12\nprintf 'CLI path works under a reset PATH\\n'\n"
	if err := os.WriteFile(os.Getenv("PMC_CLI_BIN"), []byte(cli), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PMC_CODEX_BIN"), []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "pmc.db")
	db, err := platform.Open(dbPath, workFixtureMigration, execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	execution.Register(r, db)
	first := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"same","profile":"codex","prompt":"First request"}`, "", 202)
	firstID := first["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	readToken := func(turn string) string {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			value, _ := os.ReadFile(filepath.Join(root, "token"+turn))
			if len(value) == 64 {
				return string(value)
			}
			time.Sleep(50 * time.Millisecond)
		}
		listing, _ := exec.Command(hc, "ls", "--all", "--json").CombinedOutput()
		t.Fatalf("runtime did not provide token for turn %s: %v, HC %s", turn, request(t, r, "GET", "/runs", "", "", 200), listing)
		return ""
	}
	endTurn := func(turn string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "finish"+turn), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := readToken("1")
	// Restart the server's worker and SQLite connection, leaving the HC
	// terminal alive. The recorded intent must map back to the same process.
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = platform.Open(dbPath, workFixtureMigration, execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r = chi.NewRouter()
	execution.Register(r, db)
	stop = startWorker(t, db)
	defer stop()
	waitFor(t, func() bool { return request(t, r, "GET", "/runs/"+firstID, "", "", 200)["status"] == "running" })
	response := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"same","profile":"codex","prompt":"Later request"}`, "", 202)
	if response["id"] != firstID {
		t.Fatalf("same scope started twice: %v and %v", first, response)
	}
	contextA := request(t, r, "GET", "/context", "", a, 200)
	if len(contextA["inputs"].([]any)) != 1 || len(contextA["later_pending"].([]any)) != 1 {
		t.Fatalf("fixed and later inputs not separated: %v", contextA)
	}
	checkpointA := `{"summary":"first result","next":"check results tomorrow","after":"24h"}`
	request(t, r, "POST", "/checkpoint", checkpointA, a, 200)
	request(t, r, "POST", "/checkpoint", checkpointA, a, 200)
	if got := len(request(t, r, "GET", "/schedules", "", "", 200)["items"].([]any)); got != 1 {
		t.Fatalf("checkpoint retry created a duplicate schedule, found %d", got)
	}
	if got := request(t, r, "GET", "/runs/"+firstID, "", "", 200)["status"]; got == "finished" {
		t.Fatal("checkpoint released the live execution")
	}
	endTurn("1")
	b := readToken("2")
	if b == a {
		t.Fatal("runtime reused the first machine context")
	}
	contextB := request(t, r, "GET", "/context", "", b, 200)
	second := contextB["run"].(map[string]any)
	if second["id"] == firstID || second["session_id"] != contextA["run"].(map[string]any)["session_id"] {
		t.Fatalf("later input did not resume the original native history: %v %v", contextA, contextB)
	}
	request(t, r, "POST", "/checkpoint", `{"summary":"late write","next":"run again","immediate":true}`, a, 409)
	request(t, r, "POST", "/checkpoint", checkpointA, a, 200)
	if result := request(t, r, "GET", "/runs/"+second["id"].(string), "", "", 200); result["checkpoint"] != nil {
		t.Fatalf("late input settled second run: %v", result)
	}
	request(t, r, "POST", "/checkpoint", `{"summary":"second result"}`, b, 200)
	endTurn("2")
	waitFor(t, func() bool {
		return request(t, r, "GET", "/runs/"+second["id"].(string), "", "", 200)["status"] == "finished"
	})
	if pending := request(t, r, "GET", "/pending?target=same", "", "", 200); len(pending["items"].([]any)) != 0 {
		t.Fatalf("settled requests still pending: %v", pending)
	}
}

func TestAutomaticRuntimeReportsMissingCLI(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_HC_BIN", executable)
	t.Setenv("PMC_CODEX_BIN", executable)
	t.Setenv("PMC_CLI_BIN", filepath.Join(t.TempDir(), "missing-pmc"))
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	execution.Register(r, db)
	read := func() map[string]any {
		return request(t, r, "GET", "/runtime", "", "", 200)["worker"].(map[string]any)
	}
	unavailable := read()
	if unavailable["available"] != false || !strings.Contains(unavailable["reason"].(string), "PMC_CLI_BIN") {
		t.Fatalf("configured automation should identify a missing PMC client: %v", unavailable)
	}
	t.Setenv("PMC_CLI_BIN", executable)
	if got := read(); got["available"] != true {
		t.Fatalf("the explicit executable should make the profile available: %v", got)
	}
}

func TestDispatchKeepsIncompatibleManagerRequestsSeparate(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	execution.Register(r, db)
	dispatch := func(fields string) string {
		t.Helper()
		return request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"switch","role":"manager","prompt":"Same instruction"`+fields+`}`, "", 202)["id"].(string)
	}
	dsh := dispatch(`,"request_id":"default-profile"`)
	workspaceA, workspaceB := t.TempDir(), t.TempDir()
	codex := dispatch(`,"profile":"codex","cwd":"` + workspaceA + `","request_id":"explicit-profile"`)
	if codex == dsh {
		t.Fatal("explicit Codex dispatch was absorbed by an unavailable default DSH Run")
	}
	if got := dispatch(`,"profile":"codex","cwd":"` + workspaceA + `","request_id":"explicit-profile"`); got != codex {
		t.Fatalf("same request lost original receipt %q: %s", codex, got)
	}
	if got := dispatch(`,"profile":"codex","cwd":"` + workspaceA + `","request_id":"ordinary-coalescing"`); got != codex {
		t.Fatalf("compatible requests did not coalesce with %q: %s", codex, got)
	}
	differentWorkspace := dispatch(`,"profile":"codex","cwd":"` + workspaceB + `"`)
	if differentWorkspace == codex || differentWorkspace == dsh {
		t.Fatal("explicit working directory was absorbed by a different queued Run")
	}
	pending := request(t, r, "GET", "/pending?target=switch", "", "", 200)["items"].([]any)
	if len(pending) != 3 {
		t.Fatalf("each distinct binding should keep exactly one queued input: %v", pending)
	}
}
