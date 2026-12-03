package managerchat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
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
	calls["question"] = managerchat.Decision{Kind: managerchat.ContinueWorkDecision, WorkID: a.ID}
	calls[b.ID] = managerchat.Decision{Kind: managerchat.ContinueWorkDecision, WorkID: b.ID}
	calls["create"] = managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "unexpected", Instruction: "unexpected"}
	calls["domain"] = managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{Name: "create_work"}}
	calls["execute"] = managerchat.Decision{Kind: managerchat.ContinueWorkDecision, Instruction: "check fixtures"}
	runningChat(t, chat)
	chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"missing","detail_work_id":"W_missing","text":"question"}`, 404, nil)
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"confirmation","detail_work_id":%q,"text":"yes","confirm_turn_id":"other"}`, a.ID), 400, nil)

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
	exec(`UPDATE runs SET attempt=2 WHERE id=?`, run)
	check("", "fixture-small", "role_default")
}
