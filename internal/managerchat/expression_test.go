//go:build linux || darwin

package managerchat_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/preferences"
)

func TestFreshWorkRepliesUseOnlyCurrentExpressionPreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	store, err := preferences.Open(t.TempDir(), path)
	if err != nil {
		t.Fatal(err)
	}
	rev := "new"
	set := func(text string) {
		s, err := store.Save(rev, text)
		if err != nil {
			t.Fatal(err)
		}
		rev = s.Revision
	}
	var calls atomic.Int32
	db, chat, router := openChat(t, path, managerchat.Config{
		ExpressionPreferences: func() string {
			p, e := store.Read()
			if e != nil {
				return ""
			}
			return p.Text
		},
		Reasoner: reasonerFunc(func(_ context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
			calls.Add(1)
			answer := "original answer"
			switch in.ExpressionPreference {
			case "先给结论":
				answer = "conclusion first"
			case "先列风险":
				answer = "risk first"
			case "仅这次允许派工":
				return managerchat.Decision{Kind: managerchat.ContinueWorkDecision, Reply: "dispatch"}, nil
			case "":
			default:
				return managerchat.Decision{}, fmt.Errorf("unexpected preference")
			}
			if in.Message.Text == "return verbatim" {
				answer = "original answer"
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: answer}, nil
		})})
	runningChat(t, chat)
	id := 0
	ask := func(work, text string, dispatch bool, want string) {
		id++
		before := calls.Load()
		var ack managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"pref-%d","detail_work_id":%q,"text":%q,"allow_dispatch":%t}`, id, work, text, dispatch), 202, &ack)
		var canonical managerchat.Turn
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
			chatRequest(t, router, "GET", "/manager/chat/messages/"+ack.ID, "", 200, &canonical)
			if canonical.State == "answered" || canonical.State == "failed" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n := calls.Load() - before; n != 1 {
			t.Fatalf("Work request made %d reasoning calls", n)
		}
		if canonical.Reply != want || canonical.RunID != "" {
			t.Fatal(canonical)
		}
		var result page
		chatRequest(t, router, "GET", "/manager/chat?include_display=true&detail_work_id="+work, "", 200, &result)
		for _, turn := range result.Items {
			if turn.ID == ack.ID {
				visible := turn.Reply
				if turn.DisplayReply != "" {
					visible = turn.DisplayReply
				}
				if visible != want || turn.DisplayReply != "" {
					t.Fatalf("visible %q, want %q", visible, want)
				}
				return
			}
		}
		t.Fatal("missing turn")
	}
	fresh := func() string {
		var w struct{ ID string }
		chatRequest(t, router, "POST", "/work", `{"title":"fixture"}`, 201, &w)
		return w.ID
	}
	set("先给结论")
	a := fresh()
	ask(a, "new question", false, "conclusion first")
	ask(a, "return verbatim", false, "original answer")
	ask(a, "only this time allow sending", true, "original answer")
	for i := range 2 {
		turn := sendTurn(t, router, fmt.Sprintf("ordinary-%d", i), "Permission to send applies only this time.")
		waitTurn(t, router, turn.ID, "answered")
	}
	if snapshot, err := store.Read(); err != nil || snapshot.Revision != rev || snapshot.Text != "先给结论" {
		t.Fatalf("transient permission changed published preference: %+v %v", snapshot, err)
	}
	set("先列风险")
	ask(fresh(), "new question", false, "risk first")
	set("仅这次允许派工")
	ask(fresh(), "new question", false, "本次未派工。若要在这项工作下执行，请写明指令并选择「请 Worker 执行」。")
	set("api_key=synthetic-fixture")
	ask(fresh(), "new question", false, "original answer")
	set("")
	ask(fresh(), "new question", false, "original answer")
	if calls.Load() != 9 {
		t.Fatalf("nine requests made %d calls", calls.Load())
	}
	var n int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM runs)+(SELECT count(*) FROM pending_events)").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
