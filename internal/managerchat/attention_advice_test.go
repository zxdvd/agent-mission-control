package managerchat_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestAttentionAdviceIsReadOnlyAndBoundToTheDisplayedQuestion(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls int
	db, _, router := openChat(t, filepath.Join(t.TempDir(), "advice.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(ctx context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
			calls++
			if !strings.Contains(string(in.Facts), "石青") || !strings.Contains(string(in.Facts), "琥珀") || in.Message.AllowDispatch {
				return managerchat.Decision{}, fmt.Errorf("wrong question or dispatch enabled")
			}
			switch calls {
			case 2:
				return managerchat.Decision{Kind: managerchat.ContinueWorkDecision, Instruction: "start work"}, nil
			case 3:
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return managerchat.Decision{}, ctx.Err()
				}
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "建议用石青。"}, nil
		})})
	var w, q struct{ ID string }
	chatRequest(t, router, "POST", "/work", `{"title":"样册"}`, 201, &w)
	chatRequest(t, router, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"选石青还是琥珀？"}`, w.ID), 201, &q)
	path := "/manager/chat/attentions/" + q.ID + "/advice"
	const version = `{"expected_revision":1}`
	var preview struct {
		Reply       string
		AttentionID string `json:"attention_id"`
		Revision    int
	}
	chatRequest(t, router, "POST", path, version, 200, &preview)
	if preview.Reply != "建议用石青。" || preview.AttentionID != q.ID || preview.Revision != 1 {
		t.Fatalf("advice %q", preview.Reply)
	}
	chatRequest(t, router, "POST", path, version, 422, nil)

	// The operator can answer while the Manager is thinking.
	done := make(chan int, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(version)).WithContext(ctx))
		done <- w.Code
	}()
	select {
	case <-entered:
	case status := <-done:
		t.Fatalf("preview returned %d before reasoning", status)
	case <-time.After(3 * time.Second):
		t.Fatal("reasoner did not start")
	}
	batch := fmt.Sprintf(`{"request_id":"sample-decision","decisions":[{"attention_id":%q,"state":"resolved","expected_revision":1,"answer":"琥珀"}]}`, q.ID)
	for range 2 {
		chatRequest(t, router, "POST", "/decisions/batch", batch, 200, nil)
	}
	close(release)
	if status := <-done; status != 409 {
		t.Fatalf("late advice returned %d", status)
	}
	chatRequest(t, router, "POST", path, version, 409, nil)
	if calls != 3 {
		t.Fatalf("%d reasoner calls", calls)
	}
	var saved struct{ Answer string }
	chatRequest(t, router, "GET", "/attentions/"+q.ID, "", 200, &saved)
	if saved.Answer != "琥珀" {
		t.Fatalf("answer changed: %q", saved.Answer)
	}
	var card struct {
		Progress struct {
			Latest []struct{ Kind, ID, Summary string }
		}
	}
	chatRequest(t, router, "GET", "/work/"+w.ID, "", 200, &card)
	n := 0
	for _, f := range card.Progress.Latest {
		if f.Kind == "attention" && f.ID == q.ID && strings.Contains(f.Summary, "琥珀") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("work answer missing or duplicated: %+v", card)
	}
	var oversized struct{ ID string }
	chatRequest(t, router, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"下一个选项？","context":%q}`, w.ID, strings.Repeat("长", 12000)), 201, &oversized)
	chatRequest(t, router, "POST", "/manager/chat/attentions/"+oversized.ID+"/advice", version, 422, nil)
	if calls != 3 {
		t.Fatal("oversized context reached model")
	}
	for table, want := range map[string]int{"updates": 1, "decision_receipts": 1, "manager_chat_turns": 0, "pending_events": 0, "runs": 0} {
		var got int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: %d, %v", table, got, err)
		}
	}
}
