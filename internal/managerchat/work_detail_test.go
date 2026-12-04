package managerchat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

func TestDetailWorkEnforcesTargetAndPermissionBeforeActions(t *testing.T) {
	var a, b struct{ ID string }
	calls := map[string]managerchat.Decision{}
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "detail.db"), managerchat.Config{
		ApplyAction: managerchat.ApplyAction, ResolveFocus: managerchat.ResolveFocus,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			return calls[input.Message.Text], nil
		}),
	})
	chatRequest(t, router, "POST", "/work", `{"title":"A"}`, 201, &a)
	chatRequest(t, router, "POST", "/work", `{"title":"B"}`, 201, &b)
	calls["question"] = managerchat.Decision{Kind: managerchat.ContinueWorkDecision, WorkID: a.ID, RequirePriorSession: true}
	calls[b.ID] = managerchat.Decision{Kind: managerchat.ContinueWorkDecision, WorkID: b.ID}
	calls["create"] = managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "unexpected", Instruction: "unexpected"}
	calls["domain"] = managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{Name: "create_work"}}
	calls["execute"] = managerchat.Decision{Kind: managerchat.ContinueWorkDecision, Instruction: "check fixtures"}
	runningChat(t, chat)
	chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"missing","detail_work_id":"W_missing","text":"question"}`, 404, nil)
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"confirmation","detail_work_id":%q,"text":"yes","confirm_turn_id":"other"}`, a.ID), 400, nil)

	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"ask-only","detail_work_id":%q,"require_prior_session":true,"text":"question"}`, a.ID), 400, nil)
	chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"out-of-scope","require_prior_session":true,"text":"question"}`, 400, nil)

	for _, text := range []string{"question", b.ID, "create", "domain", "execute"} {
		body, _ := json.Marshal(managerchat.Request{RequestID: "detail-" + text, Text: text, DetailWorkID: a.ID, AllowDispatch: text != "question"})
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &turn)
		want := "answered"
		if text == "execute" {
			want = "dispatched"
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &turn)
			if turn.State == want {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if turn.State != want || turn.Focus == nil || turn.Focus.ID != a.ID {
			t.Fatalf("unexpected receipt for %q: %+v", text, turn)
		}
		if text != "execute" && (turn.Decision != managerchat.ClarifyDecision || turn.RunID != "" || turn.Action != nil) {
			t.Fatalf("escaped Work detail: %+v", turn)
		}
	}
	var works, runs, inputs int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM work_items),(SELECT count(*) FROM runs),(SELECT count(*) FROM pending_events)").Scan(&works, &runs, &inputs); err != nil || works != 2 || runs != 1 || inputs != 1 {
		t.Fatalf("Work=%d Run=%d pending=%d: %v", works, runs, inputs, err)
	}
	var run string
	if err := db.QueryRow("SELECT id FROM runs WHERE target_kind='work' AND target=? AND role='worker'", a.ID).Scan(&run); err != nil {
		t.Fatal(err)
	}
	checkDetailRuntime(t, db, router, a.ID, run)
}

func checkDetailRuntime(t *testing.T, db *sql.DB, router http.Handler, work, run string) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(mode, model, source string) {
		t.Helper()
		var result struct {
			Items []struct {
				Worker struct {
					Mode   string `json:"native_session_mode"`
					Model  string `json:"selected_model"`
					Source string `json:"selection_source"`
				}
			}
		}
		chatRequest(t, router, "GET", "/manager/chat?limit=1&detail_work_id="+work, "", 200, &result)
		w := result.Items[0].Worker
		if w.Mode != mode || w.Model != model || w.Source != source {
			t.Fatalf("unexpected runtime receipt: %+v", w)
		}
	}
	check("", "", "")
	exec(`INSERT INTO sessions(id,harness,host,cwd,profile,created_at,updated_at) VALUES('S','codex','fixture','/tmp','codex','02','02')`)
	exec(`UPDATE runs SET status='running',attempt=1,session_id='S',requested_at='02',started_at='03',model_selection='{"model":"fixture-small","source":"role_default"}' WHERE id=?`, run)
	check("", "fixture-small", "role_default")
	exec(`UPDATE sessions SET native_id='fixture-native' WHERE id='S'`)
	check("new", "fixture-small", "role_default")
	exec(`UPDATE sessions SET created_at='00' WHERE id='S'`)
	exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,session_id,status,started_at,ended_at,created_at,updated_at) VALUES('prior','work',?,?,'worker','codex','S','finished','00','01','00','01')`, work, "work:"+work)
	check("", "fixture-small", "role_default")
	exec(`UPDATE runs SET status='finished' WHERE id=?`, run)
	check("reused", "fixture-small", "role_default")
	// Import a strict input and historical settlement with no native startup
	// report. Neither the selected session nor settlement confirms reuse.
	exec(`UPDATE events SET payload=json_set(payload,'$.required_native_id','fixture-native')
		WHERE id IN (SELECT event_id FROM pending_events WHERE preferred_run=?)`, run)
	exec(`UPDATE pending_events SET session_id='S' WHERE preferred_run=?`, run)
	check("", "fixture-small", "role_default")
	exec(`UPDATE runs SET attempt=2 WHERE id=?`, run)
	check("", "fixture-small", "role_default")
}

func TestDetailContinuationPinsTheRegisteredSession(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "codex")
	t.Setenv("CODEX_HOME", store)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	const threadID = "01973185-6b18-7f08-b81d-7737fa845b0f"
	const instruction = "请在原卡继续核对，必须沿用上次的 Codex 会话，禁止新开。"
	facts := make(chan json.RawMessage, 1)
	db, chat, router := openChat(t, filepath.Join(root, "pmc.db"), managerchat.Config{
		ApplyAction: managerchat.ApplyAction, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			facts <- input.Facts
			var decision managerchat.Decision
			err := json.Unmarshal([]byte(`{"kind":"continue_work","instruction":"继续核对","require_prior_session":true}`), &decision)
			return decision, err
		}),
	})
	var work struct{ ID string }
	chatRequest(t, router, "POST", "/work", `{"title":"合成核对卡"}`, 201, &work)
	_, err = db.Exec(`INSERT INTO sessions(id,harness,host,cwd,profile,store_ref,native_id,created_at,updated_at)
		VALUES('Ssn_fixture','codex',?,?,'codex',?,?,'01','01')`, host, root, store, threadID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"R_first", "R_second"} {
		_, err = db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,cwd,execution_host,session_id,status,started_at,ended_at,created_at,updated_at)
			VALUES(?,'work',?,?,'worker','codex',?,?,'Ssn_fixture','finished','01','02','01','02')`, id, work.ID, "work:"+work.ID, root, host)
		if err != nil {
			t.Fatal(err)
		}
	}
	runningChat(t, chat)
	var turn managerchat.Turn
	body, _ := json.Marshal(managerchat.Request{RequestID: "strict", DetailWorkID: work.ID, AllowDispatch: true, Text: instruction})
	chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &turn)
	select {
	case raw := <-facts:
		var f struct {
			Runs []struct {
				SessionID string `json:"registered_session_id"`
			}
		}
		if err := json.Unmarshal(raw, &f); err != nil || len(f.Runs) != 2 {
			t.Fatalf("Run facts: %s", raw)
		}
		for _, run := range f.Runs {
			if run.SessionID != "Ssn_fixture" {
				t.Fatalf("missing registered Session in detail Work facts: %s", raw)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("detail facts never reached the reasoner")
	}
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &turn)
		if turn.State != "queued" && turn.State != "thinking" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if turn.State != "dispatched" {
		t.Fatalf("wanted dispatch: %+v", turn)
	}
	var run struct {
		SessionID string `json:"session_id"`
		Status    string
	}
	chatRequest(t, router, "GET", "/runs/"+turn.RunID, "", 200, &run)
	if run.Status != "queued" || run.SessionID != "Ssn_fixture" {
		t.Fatalf("strict continuation queued with wrong binding: %+v", run)
	}
	fixtureDir, start := chatWorkerFixture(t, db)
	report := filepath.Join(fixtureDir, "native-report")
	harness := "#!/bin/sh\ncat \"$CHAT_FIXTURE_DIR/native-report\"\n"
	if err := os.WriteFile(os.Getenv("PMC_CODEX_BIN"), []byte(harness), 0700); err != nil {
		t.Fatal(err)
	}
	const matched = `{"type":"thread.started","thread_id":"` + threadID + `"}`
	const other = `{"type":"thread.started","thread_id":"different-thread"}`
	const completed = `{"type":"turn.completed"}`
	writeReport := func(events ...string) {
		t.Helper()
		if err := os.WriteFile(report, []byte(strings.Join(events, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() managerchat.Turn {
		t.Helper()
		var page struct{ Items []managerchat.Turn }
		chatRequest(t, router, "GET", "/manager/chat?detail_work_id="+work.ID, "", 200, &page)
		return page.Items[0]
	}
	queued := read()
	if queued.Worker == nil || !queued.Worker.RequiresPriorSession || queued.Worker.SessionMode != "" {
		t.Fatalf("queued detail describes a native result: %+v", queued.Worker)
	}
	writeReport(matched, completed)
	stop := start()
	waitAction(t, func() bool {
		w := read().Worker
		return w.Status == "running" && w.SessionMode == "reused"
	})
	stop()
	// The checkpoint reminder is a new attempt. Two conflicting native
	// reports cannot confirm reuse, even when the last one names the target.
	writeReport(other, matched, completed)
	fixtureMarker(t, fixtureDir, "natural-t-"+strings.ToLower(turn.RunID))
	stop = start()
	defer stop()
	waitAction(t, func() bool { return read().RunStatus == "failed" })
	failed := read()
	if failed.Worker.SessionMode != "" || !strings.Contains(failed.RunError, "different native thread") {
		t.Fatalf("conflicting reminder receipt: %s, %+v", failed.RunError, failed.Worker)
	}
}

func TestReadOnlyWorkQuestionGetsTheFailedRunsOwnReason(t *testing.T) {
	inputFile := installDSHConversationFixture(t)
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "detail.db"), managerchat.Config{
		LoadFacts: managerchat.LoadFacts, ResolveFocus: managerchat.ResolveFocus, Reasoner: managerchat.NewNativeReasoner(nil),
	})
	var work struct{ ID string }
	chatRequest(t, router, "POST", "/work", `{"title":"Synthetic offline measurement"}`, 201, &work)
	const reason = "本轮达到模型输出上限，未完成交付。可缩小任务范围或调整模型输出上限。 (exit 1)"
	// Rows as retained after reconciliation without retry. Only the older Run has a measurement.
	for _, run := range []struct{ id, status, at, checkpoint, diagnostic string }{
		{"R_measured", "finished", "01", `{"summary":"17 units"}`, ""},
		{"R_unclassified", "failed", "02", "", reason + " private fixture detail"},
		{"R_latest", "failed", "03", "", reason},
	} {
		_, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,status,attempt,started_at,ended_at,created_at,updated_at,checkpoint,error)
			VALUES(?,'work',?,?,'worker','dsh',?,1,?,?,?,?,?,?)`,
			run.id, work.ID, "work:"+work.ID, run.status, run.at, run.at, run.at, run.at, run.checkpoint, run.diagnostic)
		if err != nil {
			t.Fatal(err)
		}
	}
	runningChat(t, chat)
	var turn managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(
		`{"request_id":"ask-failure","profile":"dsh","detail_work_id":%q,"allow_dispatch":false,"text":"Why was there no new measurement?"}`, work.ID), 202, &turn)
	waitAction(t, func() bool {
		chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &turn)
		return turn.State == "answered"
	})

	raw, err := os.ReadFile(inputFile)
	if err != nil {
		t.Fatal(err)
	}
	var request struct{ User string }
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	type runFact struct {
		ID          string
		Reason      string `json:"failure_reason,omitempty"`
		Measurement string `json:"checkpoint_summary,omitempty"`
	}
	var input struct{ Facts struct{ Runs []runFact } }
	if err := json.Unmarshal([]byte(request.User), &input); err != nil {
		t.Fatal(err)
	}
	want := []runFact{{ID: "R_latest", Reason: reason}, {ID: "R_unclassified"}, {ID: "R_measured", Measurement: "17 units"}}
	if !slices.Equal(input.Facts.Runs, want) || strings.Contains(request.User, "private fixture detail") {
		t.Fatalf("unexpected Work question facts: %+v", input.Facts.Runs)
	}

	var other struct{ ID string }
	chatRequest(t, router, "POST", "/work", `{"title":"Other Work"}`, 201, &other)
	for _, message := range []managerchat.Request{
		{DetailWorkID: work.ID, AllowDispatch: true}, {DetailWorkID: other.ID}, {},
	} {
		// Even an explicit reference to this Run cannot extend the disclosure scope.
		facts, err := managerchat.LoadFacts(t.Context(), db, managerchat.ReasoningInput{
			Message: message, History: []managerchat.Turn{{RunID: "R_latest"}},
		})
		if err != nil || !strings.Contains(string(facts), "R_latest") || strings.Contains(string(facts), "failure_reason") {
			t.Fatalf("unexpected failure reason scope for %+v: %s (%v)", message, facts, err)
		}
	}
}
