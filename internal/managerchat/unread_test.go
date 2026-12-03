package managerchat_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

type unreadResponse struct {
	Item *struct {
		ID       string `json:"id"`
		TurnID   string `json:"turn_id"`
		Kind     string `json:"kind"`
		ObjectID string `json:"object_id"`
	} `json:"item"`
}

func TestUnreadChatAlertsForAnAttentionRequirementOrASettledResult(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, _ managerchat.ReasoningInput) (managerchat.Decision, error) {
			return managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Rollout", Instruction: "Review the rollout"}, nil
		}),
		ApplyAction: managerchat.ApplyAction,
	})
	runningChat(t, chat)
	receipt := sendTurn(t, router, "rollout", "Review the rollout")
	turn := waitTurn(t, router, receipt.ID, "dispatched")
	unread := func() unreadResponse {
		var response unreadResponse
		chatRequest(t, router, "GET", "/manager/chat/unread", "", 200, &response)
		return response
	}
	// Supply the runtime's persisted signal without launching an external executable.
	setRun := func(status string, review bool, schedule string) {
		t.Helper()
		stamp := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := db.ExecContext(t.Context(), `UPDATE runs SET status=?,needs_review=?,handoff_schedule=?,attempt=1,updated_at=?,ended_at=? WHERE id=?`,
			status, review, schedule, stamp, stamp, turn.RunID); err != nil {
			t.Fatal(err)
		}
	}
	// A local merge receipt can complete while the operator's native assignment
	// is still queued. It is progress on the Work, not a result of the chat assignment.
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO runs
		(id,target_kind,target,scope,role,profile,status,attempt,created_at,updated_at,ended_at)
		VALUES('R_merge_receipt','work',?,'work:'||?,'worker','pmc-readonly','finished',1,?,?,?)`,
		turn.WorkID, turn.WorkID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if item := unread().Item; item != nil {
		t.Fatalf("merge receipt replaced the queued chat assignment: %+v", item)
	}
	setRun("running", false, "")
	if item := unread().Item; item != nil {
		t.Fatalf("ordinary running work must remain quiet: %+v", item)
	}
	setRun("unknown", true, "")
	if item := unread().Item; item == nil || item.Kind != "run_review" || item.ObjectID != turn.RunID || item.TurnID != turn.ID {
		t.Fatalf("actionable run should link to its work turn: %+v", item)
	}
	setRun("failed", false, "")
	if item := unread().Item; item != nil {
		t.Fatalf("reconciled runs do not require another review: %+v", item)
	}
	var schedule struct{ ID string }
	chatRequest(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"Complete the rollout","after":"1h"}`, turn.WorkID), 201, &schedule)
	setRun("finished", false, schedule.ID)
	if item := unread().Item; item != nil {
		t.Fatalf("automatic continuation is progress: %+v", item)
	}
	chatRequest(t, router, "POST", "/schedules/"+schedule.ID+"/cancel", "", 200, nil)
	item := unread().Item
	if item == nil || item.Kind != "run_finished" || item.ObjectID != turn.RunID || item.TurnID != turn.ID {
		t.Fatalf("settled work should link to its result: %+v", item)
	}
	chatRequest(t, router, "POST", "/manager/chat/unread/"+item.ID+"/read", "", 204, nil)
	setRun("finished", false, "")
	if item := unread().Item; item != nil {
		t.Fatalf("editing state timestamps cannot resurrect a read result: %+v", item)
	}
}

func TestUnreadChatClarificationClearsWhenTheConversationContinues(t *testing.T) {
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if input.Message.Text == "Prepare the release" {
				return managerchat.Decision{Kind: managerchat.ClarifyDecision, Reply: "Which branch should I use?"}, nil
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "I will use the release branch."}, nil
		}),
	})
	runningChat(t, chat)
	first := sendTurn(t, router, "clarification", "Prepare the release")
	waitTurn(t, router, first.ID, "answered")
	var unread unreadResponse
	chatRequest(t, router, "GET", "/manager/chat/unread", "", 200, &unread)
	if unread.Item == nil || unread.Item.Kind != "clarify" || unread.Item.TurnID != first.ID {
		t.Fatalf("an explicit clarification is actionable: %+v", unread.Item)
	}
	answer := sendTurn(t, router, "clarification-answer", "Use the release branch")
	waitTurn(t, router, answer.ID, "answered")
	chatRequest(t, router, "GET", "/manager/chat/unread", "", 200, &unread)
	if unread.Item != nil {
		t.Fatalf("continuing the conversation supersedes its prior clarification: %+v", unread.Item)
	}
}

func TestUnreadChatFindsAnOpenDecisionBeyondTheHistoryPage(t *testing.T) {
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if input.Message.Text == "Review the new rollout" {
				return managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Rollout", Instruction: "Review the rollout"}, nil
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "Recorded."}, nil
		}),
		ApplyAction: managerchat.ApplyAction,
	})
	runningChat(t, chat)
	created := sendTurn(t, router, "first", "Review the new rollout")
	linked := waitTurn(t, router, created.ID, "dispatched")
	latest := sendTurn(t, router, "second", "Add some background")
	waitTurn(t, router, latest.ID, "answered")
	var head page
	chatRequest(t, router, "GET", "/manager/chat?limit=1", "", 200, &head)
	if len(head.Items) != 1 || head.Items[0].ID != latest.ID {
		t.Fatalf("expected the linked work to be outside the head page: %+v", head.Items)
	}
	var unread unreadResponse
	chatRequest(t, router, "GET", "/manager/chat/unread", "", 200, &unread)
	if unread.Item != nil {
		t.Fatalf("queued work and ordinary replies do not need attention: %+v", unread.Item)
	}
	const question = "Can the rollout wait until Friday?"
	var attention struct{ ID string }
	chatRequest(t, router, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":%q}`, linked.WorkID, question), 201, &attention)
	chatRequest(t, router, "GET", "/manager/chat/unread", "", 200, &unread)
	item := unread.Item
	if item == nil || item.Kind != "attention" || item.TurnID != linked.ID || item.ObjectID != attention.ID {
		t.Fatalf("unread item should lead to the open question on its work turn: %+v", item)
	}
	var target managerchat.Turn
	chatRequest(t, router, "GET", "/manager/chat/messages/"+item.TurnID, "", 200, &target)
	if target.ID != linked.ID || target.WorkID != linked.WorkID {
		t.Fatalf("expected the original work turn: %+v", target)
	}
	chatRequest(t, router, "POST", "/manager/chat/unread/"+item.ID+"/read", "", 204, nil)
	chatRequest(t, router, "POST", "/manager/chat/unread/"+item.ID+"/read", "", 204, nil)
	chatRequest(t, router, "GET", "/manager/chat/unread", "", 200, &unread)
	if unread.Item != nil {
		t.Fatalf("read question should not be sent again: %+v", unread.Item)
	}
}
