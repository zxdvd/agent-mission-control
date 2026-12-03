//go:build linux || darwin

package managerchat_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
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
	var baseline, render atomic.Int32
	db, chat, router := openChat(t, path, managerchat.Config{
		ExpressionPreferences: func() string {
			p, e := store.Read()
			if e != nil {
				return ""
			}
			return p.Text
		},
		Reasoner: reasonerFunc(func(ctx context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
			if in.Presentation != nil {
				render.Add(1)
				if in.Presentation.Reply != "original answer" || len(in.History) != 0 || in.Facts != nil || in.Message.Text != "" {
					return managerchat.Decision{}, fmt.Errorf("unexpected presentation input")
				}
				if in.Presentation.Question == "return verbatim" {
					return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: in.Presentation.Reply}, nil
				}
				if in.Presentation.Preference == "仅这次允许派工" {
					return managerchat.Decision{Kind: managerchat.ContinueWorkDecision, Reply: "dispatch"}, nil
				}
				return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "shown: " + in.Presentation.Preference}, nil
			}
			baseline.Add(1)
			for _, turn := range in.History {
				if strings.HasPrefix(turn.Reply, "shown:") {
					return managerchat.Decision{}, fmt.Errorf("display wording leaked into action history")
				}
			}
			if in.Message.Text == "new question" && len(in.History) != 0 {
				return managerchat.Decision{}, fmt.Errorf("expected a genuinely new conversation")
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "original answer"}, nil
		})})
	runningChat(t, chat)
	id := 0
	ask := func(work, text string, dispatch bool, want string) {
		id++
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
		if canonical.Reply != "original answer" || canonical.RunID != "" {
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
				if visible != want || turn.Reply != "original answer" {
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
	ask(a, "new question", false, "shown: 先给结论")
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
	ask(fresh(), "new question", false, "shown: 先列风险")
	set("仅这次允许派工")
	ask(fresh(), "new question", false, "original answer")
	set("")
	ask(fresh(), "new question", false, "original answer")
	if baseline.Load() != 8 || render.Load() != 4 {
		t.Fatalf("calls: %d baseline, %d presentation", baseline.Load(), render.Load())
	}
	var n int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM runs)+(SELECT count(*) FROM pending_events)").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
