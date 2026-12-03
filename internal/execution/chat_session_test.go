package execution_test

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
)

func priorCodexWork(t *testing.T) (*sql.DB, http.Handler, string) {
	t.Helper()
	db, router, root := projectCWDRouter(t)
	t.Setenv("CODEX_HOME", root)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	work := request(t, router, "POST", "/work", `{"title":"Resume the reviewed checkout"}`, "", 201)["id"].(string)
	if _, err := db.Exec(`INSERT INTO sessions(id,harness,profile,host,cwd,native_id,store_ref,created_at,updated_at)
		VALUES('S','codex','codex',?,?,'01958140-a7e4-7242-a9b0-26f5af44d4e1',?,'01','02')`, host, root, root); err != nil {
		t.Fatal(err)
	}
	for _, prior := range []struct{ id, queued, ended string }{{"prior-1", "01", "03"}, {"prior-2", "02", "06"}} {
		if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,cwd,session_id,status,attempt,created_at,updated_at,ended_at)
			VALUES(?,'work',?,?,'worker','codex',?,'S','finished',1,?,?,?)`, prior.id, work, "work:"+work, root, prior.queued, prior.ended, prior.ended); err != nil {
			t.Fatal(err)
		}
	}
	return db, router, work
}

func TestChatWorkRequiresItsRegisteredPriorSession(t *testing.T) {
	db, router, work := priorCodexWork(t)
	if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,cwd,status,created_at,updated_at,ended_at)
		VALUES('older-finish','work',?,?,'worker','codex','other','finished','04','05','05')`, work, "work:"+work); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	run, err := execution.QueueChatWorkInPriorSession(context.Background(), tx, "strict-resume", execution.Dispatch{Target: work, Prompt: "Continue in the original thread only"}, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	pending := lookupPending(t, router, "/pending?target="+work)
	if len(pending) != 1 || run.SessionID != "S" || pending[0].(map[string]any)["payload"].(map[string]any)["required_native_id"] != "01958140-a7e4-7242-a9b0-26f5af44d4e1" {
		t.Fatalf("expected the queued Run and its input to require the original thread: run session=%q inputs=%v", run.SessionID, pending)
	}
}

func TestChatWorkRejectsUnusablePriorSession(t *testing.T) {
	for _, tc := range []struct{ name, change, reason string }{
		{"no finished execution", "DELETE FROM runs", "没有已完成"},
		{"latest execution unregistered", "UPDATE runs SET session_id='' WHERE id='prior-2'", "最近完成的执行未登记"},
		{"missing registration", "DELETE FROM sessions", "session"},
		{"no native report", "UPDATE sessions SET native_id=''", "原生"},
		{"thread name", "UPDATE sessions SET native_id='thread-original'", "UUID"},
		{"short ID", "UPDATE sessions SET native_id='01958140'", "UUID"},
		{"latest flag", "UPDATE sessions SET native_id='--last'", "UUID"},
		{"paused", "UPDATE sessions SET paused=1", "暂停"},
		{"foreign host", "UPDATE sessions SET host='other-host'", "主机"},
		{"other store", "UPDATE sessions SET store_ref='elsewhere'", "存储"},
		{"other checkout", "UPDATE sessions SET cwd='/another-checkout'", "working directory"},
		{"unreviewed", "UPDATE runs SET needs_review=1 WHERE id='prior-1'", "核对"},
		{"incompatible model", `INSERT INTO runs(id,role,status,session_id,scope,model_selection,created_at,updated_at) VALUES ('another','worker','finished','S','other','{"profile":"codex","model":"different"}','zz','zz')`, "模型"},
		{"unsupported native runtime", "UPDATE sessions SET harness='dsh'", "Codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, work := priorCodexWork(t)
			if _, err := db.Exec(tc.change); err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			_, err = execution.QueueChatWorkInPriorSession(context.Background(), tx, "strict", execution.Dispatch{Target: work, Prompt: "Use original thread only"}, "", false, false)
			_, reason, ok := execution.ChatWorkError(err)
			if !ok || !strings.Contains(reason, tc.reason) {
				t.Fatalf("expected a specific refusal for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestChangedNativeThreadBlocksQueuedChatWork(t *testing.T) {
	db, router, work := priorCodexWork(t)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	run, err := execution.QueueChatWorkInPriorSession(context.Background(), tx, "strict", execution.Dispatch{Target: work, Prompt: "Only use original thread"}, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE sessions SET native_id='01958140-a7e4-7242-a9b0-26f5af44d4e2'"); err != nil {
		t.Fatal(err)
	}
	independent := request(t, router, "POST", "/runs", `{"prompt":"Run independently"}`, "", 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		return request(t, router, "GET", "/runs/"+independent, "", "", 200)["status"] == "running"
	})
	got := request(t, router, "GET", "/runs/"+run.ID, "", "", 200)
	pending := lookupPending(t, router, "/pending?target="+work)
	if got["status"] != "queued" || got["attempt"] != float64(0) || len(pending) != 1 {
		t.Fatalf("changed thread was launched: run=%v input=%v", got, pending)
	}
	for _, row := range []map[string]any{got, pending[0].(map[string]any)} {
		wait, _ := row["waiting"].(map[string]any)
		message, _ := wait["message"].(string)
		if !strings.Contains(message, "原生线程已变更") {
			t.Fatalf("missing reason for blocked thread: %v", row)
		}
	}
	if _, err := db.Exec("UPDATE sessions SET native_id='01958140-a7e4-7242-a9b0-26f5af44d4e1' WHERE id='S'"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		started := request(t, router, "GET", "/runs/"+run.ID, "", "", 200)
		return started["status"] == "running" && started["session_id"] == "S"
	})
}

func TestOrdinaryChatWorkCanStartFreshWhenPreviousSessionIsPaused(t *testing.T) {
	db, router, work := priorCodexWork(t)
	if _, err := db.Exec("UPDATE sessions SET paused=1"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	run, err := execution.QueueChatWork(context.Background(), tx, "ordinary", execution.Dispatch{Target: work, Prompt: "Continue the assignment"}, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		started := request(t, router, "GET", "/runs/"+run.ID, "", "", 200)
		return started["status"] == "running" && started["session_id"] != nil && started["session_id"] != "S"
	})
}
