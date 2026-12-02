package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/executionchannel"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestHistoricalWorkCanBeReviewedAndClosedWithoutRetry(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	t.Setenv("PMC_SERVER", "http://new-server.fixture:9898")
	t.Setenv("CODEX_HOME", t.TempDir())
	database := filepath.Join(t.TempDir(), "pmc.db")
	db, err := platform.Open(database, ledger.Migration, mission.Migration, execution.Migration,
		mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration,
		managerchat.Migration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	preferences, err := loadIntegrationPreferences(database)
	if err != nil {
		t.Fatal(err)
	}
	r := router(db, false, feishu.New(db, nil), preferences, managerchat.New(db, managerchat.Config{}))
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set(execution.Header, token)
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, res.Code, status, res.Body)
		}
		var response map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}

	work := call("POST", "/work", `{"title":"创建 LiCode 项目"}`, "", 201)
	existing := call("POST", "/missions", `{"kind":"project","title":"LiCode"}`, "", 201)
	dispatch := fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"创建 LiCode 项目"}`, work["id"])
	run := call("POST", "/runs", dispatch, "", 202)
	id := run["id"].(string)
	runPath := "/runs/" + id
	metadata := "2026-12-02T14:19:27"
	created, launched, reminded, ended := metadata+".000Z", metadata+".200Z", metadata+".600Z", metadata+".900Z"
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	const native = "01a2371f-e8a6-7911-b567-f9dd4df81998"
	const session = "Ssn_historical"
	store := t.TempDir()
	sql(`INSERT INTO sessions(id,harness,host,cwd,native_id,profile,store_ref,created_at,updated_at)
		VALUES (?,'codex',?,'/tmp',?,'codex',?,?,?)`, session, host, native, store, created, ended)
	token := strings.Repeat("a", 64)
	hash := executionchannel.ContextHash(token)
	sql("INSERT INTO run_contexts(hash,run_id,attempt) VALUES (?,?,2)", hash, id)
	sql(`UPDATE runs SET status='failed', profile='codex', session_id=?, execution_host=?, execution_ref='t2',
		attempt=2, context_hash=?, created_at=?, submitted_at=?, started_at=?, ended_at=?, needs_review=1,
		error='Harness completed without a checkpoint' WHERE id=?`, session, host, hash, created, metadata+".640Z", metadata+".680Z", ended, id)
	sql(`INSERT INTO run_inputs(run_id,pending_id) SELECT ?,id FROM pending_events WHERE preferred_run=?`, id, id)
	sql("UPDATE pending_events SET state='claimed' WHERE preferred_run=?", id)
	sql(`INSERT INTO activity(kind,object_id,summary,created_at) VALUES ('run.starting',?,'Started',?),
		('run.checkpoint_reminder',?,'Handoff requested',?)`, id, launched, id, reminded)

	readReview := func() map[string]any {
		t.Helper()
		got := call("GET", runPath, "", "", 200)
		review, _ := got["historical_review"].(map[string]any)
		if review == nil || got["checkpoint"] != nil || got["error"] != "Harness completed without a checkpoint" {
			t.Fatalf("expected historical review without rewriting the Run: %v", got)
		}
		return review
	}
	missing := readReview()
	if missing["cause"] != nil || len(missing["projects_created"].([]any)) != 0 {
		t.Fatalf("same-name unrelated project or absent evidence claimed as Run outcome: %v", missing)
	}

	rolloutDir := filepath.Join(store, "sessions", "2026", "12", "02")
	if err := os.MkdirAll(rolloutDir, 0700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(rolloutDir, "rollout-2026-12-02T22-19-27-"+native+".jsonl")
	records := []map[string]any{}
	record := func(offset, typ, callID, name, arguments, output string) {
		records = append(records, map[string]any{"timestamp": metadata + offset, "type": "response_item",
			"payload": map[string]string{"type": typ, "call_id": callID, "name": name, "arguments": arguments, "output": output}})
	}
	for _, pair := range []struct{ start, finish, id, command, output string }{
		{".250Z", ".310Z", "actual", `{"cmd":"pmc context --json; /opt/pmc checkpoint --summary 'result' --json"}`,
			`Output:
{"error":{"code":"connection_failed","message":"could not reach the PMC server: Get \"http://old-server.fixture:8080/api/v1/context\": dial tcp 127.0.0.1:8080: socket: operation not permitted"}}
{"error":{"code":"connection_failed","message":"could not reach the PMC server: Post \"http://old-server.fixture:8080/api/v1/checkpoint\": dial tcp 127.0.0.1:8080: socket: operation not permitted"}}
private-raw-output-marker`},
		{".700Z", ".750Z", "unrelated", `{"cmd":"printf unrelated"}`,
			`Output:
pmc: could not reach the PMC server: Post "http://wrong-host.fixture/api/v1/checkpoint": dial tcp 127.0.0.1:90: connect: connection refused (connection_failed)`},
		{".910Z", ".950Z", "later", `{"cmd":"pmc checkpoint --summary other"}`,
			`Output:
pmc: could not reach the PMC server: Post "http://wrong-host.fixture/api/v1/checkpoint": dial tcp 127.0.0.1:90: connect: connection refused (connection_failed)`},
	} {
		record(pair.start, "function_call", pair.id, "exec_command", pair.command, "")
		record(pair.finish, "function_call_output", pair.id, "", "", pair.output)
	}
	rolloutFile, err := os.Create(rollout)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range records {
		if err := json.NewEncoder(rolloutFile).Encode(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := rolloutFile.Close(); err != nil {
		t.Fatal(err)
	}
	review := readReview()
	cause, _ := review["cause"].(map[string]any)
	if cause["command"] != "checkpoint" || cause["reason"] != "operation not permitted" ||
		cause["endpoint"] != "old-server.fixture:8080" || cause["attempt"] != float64(1) {
		t.Fatalf("historical native evidence was not attributed to the correct Run and attempt: %v", review)
	}
	raw, _ := json.Marshal(review)
	if strings.Contains(string(raw), "private-raw-output-marker") || strings.Contains(string(raw), "wrong-host") {
		t.Fatalf("private or unrelated output escaped diagnostic parsing")
	}

	sql("UPDATE runs SET status='running' WHERE id=?", id)
	createdByRun := call("POST", "/missions", `{"kind":"project","title":"LiCode project draft"}`, token, 201)
	sql("UPDATE runs SET status='failed' WHERE id=?", id)
	projects := readReview()["projects_created"].([]any)
	if len(projects) != 1 || projects[0].(map[string]any)["id"] != createdByRun["id"] || projects[0].(map[string]any)["id"] == existing["id"] {
		t.Fatalf("expected only the project with attributed creation evidence: %v", projects)
	}

	call("POST", runPath+"/reconcile", `{"confirmed_inactive":false}`, "", 409)
	cancel := fmt.Sprintf(`{"status":"cancelled","expected_revision":%v,"cancel_reason":"误派发"}`, work["revision"])
	call("PATCH", "/work/"+work["id"].(string), cancel, "", 200)
	got := call("POST", runPath+"/reconcile", `{"confirmed_inactive":true,"retry":false}`, "", 200)
	if got["status"] != "failed" || got["needs_review"] != false || got["checkpoint"] != nil {
		t.Fatalf("historical run should keep its failed result and clear the review: %v", got)
	}
	var inputState string
	if err := db.QueryRowContext(t.Context(), "SELECT state FROM pending_events WHERE preferred_run=?", id).Scan(&inputState); err != nil || inputState != "parked" {
		t.Fatalf("historical input was not retained offline without retry: %q %v", inputState, err)
	}
	if got := call("GET", "/work/"+work["id"].(string), "", "", 200); got["status"] != "cancelled" || got["cancel_reason"] != "误派发" {
		t.Fatalf("cancelled work was not preserved as history: %v", got)
	}
	overview := call("GET", "/overview", "", "", 200)
	if items := overview["work"].([]any); len(items) != 0 {
		t.Fatalf("obsolete Work is still on the overview: %v", items)
	}
}
