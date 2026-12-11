package managerchat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type reasonerFunc func(context.Context, managerchat.ReasoningInput) (managerchat.Decision, error)

func (reason reasonerFunc) Decide(ctx context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
	return reason(ctx, input)
}

type page struct {
	Items         []managerchat.Turn     `json:"items"`
	NextCursor    string                 `json:"next_cursor"`
	CurrentWorkID string                 `json:"current_work_id"`
	CurrentRunID  string                 `json:"current_run_id"`
	CurrentFocus  *managerchat.Reference `json:"current_focus"`
	Facts         json.RawMessage        `json:"facts"`
}

func openChat(t *testing.T, path string, config managerchat.Config, extraMigrations ...string) (*sql.DB, *managerchat.Service, http.Handler) {
	t.Helper()
	return openChatWithWatches(t, path, config, execution.WatchMatchers{}, extraMigrations...)
}

func openChatWithWatches(t *testing.T, path string, config managerchat.Config, watches execution.WatchMatchers, extraMigrations ...string) (*sql.DB, *managerchat.Service, http.Handler) {
	t.Helper()
	migrations := []string{ledger.Migration, mission.Migration, execution.Migration,
		execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration, mission.ProjectDefaultCWDMigration,
		execution.ProjectDispatchMigration, execution.ModelPolicyMigration, managerchat.Migration, managerchat.UnreadMigration,
		managerchat.ProjectReceiptMigration, managerchat.DomainReceiptMigration, managerchat.DetailWorkMigration, execution.NativeReceiptMigration, managerchat.DisplayReplyMigration, managerchat.ACPMigration,
		managerchat.ProjectManagerFailureMigration, managerchat.ProjectManagerFailureReaderMigration, mission.ProjectFollowupMigration, managerchat.WorkResultMigration, managerchat.OriginReviewMigration, managerchat.WorkResultStageMigration, managerchat.IndependentWorkMigration, managerchat.DeferredStagesMigration, managerchat.StageCompletionMigration, managerchat.SummaryStageCompletionMigration, execution.ProjectDelegationMigration, managerchat.ReplyRefsMigration, managerchat.AssignmentReturnMigration, mission.ProjectAttentionOriginMigration}
	db, err := platform.Open(path, append(migrations, extraMigrations...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	chat := managerchat.New(db, config)
	router := chi.NewRouter()
	ledger.Register(router, db)
	mission.Register(router, db)
	execution.Register(router, db, watches)
	chat.Register(router)
	return db, chat, router
}

func sendTurn(t *testing.T, router http.Handler, requestID, message string) managerchat.Turn {
	t.Helper()
	body, err := json.Marshal(managerchat.Request{RequestID: requestID, Text: message})
	if err != nil {
		t.Fatal(err)
	}
	var receipt managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &receipt)
	return receipt
}

func chatRequest(t *testing.T, router http.Handler, method, path, body string, status int, destination any) {
	t.Helper()
	res := httptest.NewRecorder()
	router.ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
	if res.Code != status {
		t.Fatalf("%s %s gave %d, want %d: %s", method, path, res.Code, status, res.Body.String())
	}
	if destination != nil {
		if err := json.Unmarshal(res.Body.Bytes(), destination); err != nil {
			t.Fatal(err)
		}
	}
}

func runningChat(t *testing.T, chat *managerchat.Service) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := chat.Start(ctx)
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func waitTurn(t *testing.T, router http.Handler, id, state string) managerchat.Turn {
	t.Helper()
	var current page
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		chatRequest(t, router, "GET", "/manager/chat", "", 200, &current)
		for _, turn := range current.Items {
			if turn.ID == id && turn.State == state {
				return turn
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waited for %s state %s, saw %+v", id, state, current.Items)
	return managerchat.Turn{}
}

func TestConversationAnswerIsDurableAndReceiptDeduplicates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	config := managerchat.Config{Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
		return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "Yes, I can answer a question."}, nil
	})}
	db, chat, router := openChat(t, path, config)
	stop := runningChat(t, chat)
	var receipt managerchat.Turn
	body := `{"request_id":"browser-1","text":"Can you answer a question?"}`
	chatRequest(t, router, "POST", "/manager/chat/messages", body, 202, &receipt)
	result := waitTurn(t, router, receipt.ID, "answered")
	if result.Reply != "Yes, I can answer a question." || result.WorkID != "" || result.RunID != "" {
		t.Fatalf("an answer fabricated or lost its outcome: %+v", result)
	}
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, router = openChat(t, path, config)
	var replay managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", body, 202, &replay)
	if replay.ID != receipt.ID || replay.Reply != result.Reply || replay.State != "answered" {
		t.Fatalf("retry changed a durable conversation turn: %+v", replay)
	}
	chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"browser-1","text":"Different question"}`, 409, nil)
	var history page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	if len(history.Items) != 1 || history.Items[0].ID != receipt.ID {
		t.Fatalf("request retry duplicated history: %+v", history)
	}
}

func TestConversationRestartRetainsOrderAndRestoreHold(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	started := make(chan struct{}, 1)
	db, chat, router := openChat(t, path, managerchat.Config{
		Reasoner: reasonerFunc(func(ctx context.Context, _ managerchat.ReasoningInput) (managerchat.Decision, error) {
			started <- struct{}{}
			<-ctx.Done()
			return managerchat.Decision{}, ctx.Err()
		}),
	})
	stop := runningChat(t, chat)
	first := sendTurn(t, router, "first", "Remember the agreed name")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the first saved turn did not enter reasoning")
	}
	second := sendTurn(t, router, "second", "What did we agree?")
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	observations := make(chan managerchat.ReasoningInput, 3)
	reasoner := reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
		observations <- input
		return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "We agreed on Cedar."}, nil
	})
	db, chat, router = openChat(t, path, managerchat.Config{Reasoner: reasoner, Hold: true})
	runningChat(t, chat)()
	waitTurn(t, router, first.ID, "thinking")
	waitTurn(t, router, second.ID, "queued")
	chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"held","text":"Do it now"}`, 503, nil)
	chatRequest(t, router, "POST", "/manager/chat/messages/"+first.ID+"/retry", "", 503, nil)
	if len(observations) != 0 {
		t.Fatal("the restored held runtime processed a saved turn")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, chat, router = openChat(t, path, managerchat.Config{Reasoner: reasoner})
	stop = runningChat(t, chat)
	waitTurn(t, router, second.ID, "answered")
	replay := sendTurn(t, router, "second", "What did we agree?")
	if replay.ID != second.ID || replay.Reply != "We agreed on Cedar." {
		t.Fatalf("receipt replay after restart returned %+v", replay)
	}
	stop()
	if len(observations) != 2 {
		t.Fatalf("want one recovered attempt per saved turn, got %d", len(observations))
	}
	firstInput, secondInput := <-observations, <-observations
	if firstInput.TurnID != first.ID || secondInput.TurnID != second.ID || len(secondInput.History) != 1 ||
		secondInput.History[0].ID != first.ID || secondInput.History[0].Reply != "We agreed on Cedar." {
		t.Fatalf("restart broke causal context: first=%+v second=%+v", firstInput, secondInput)
	}
	var latest, older page
	chatRequest(t, router, "GET", "/manager/chat?limit=1", "", 200, &latest)
	chatRequest(t, router, "GET", "/manager/chat?limit=1&cursor="+latest.NextCursor, "", 200, &older)
	if len(latest.Items) != 1 || latest.Items[0].ID != second.ID || latest.NextCursor == "" ||
		len(older.Items) != 1 || older.Items[0].ID != first.ID || older.NextCursor != "" {
		t.Fatalf("restart pagination did not preserve both turns: latest=%+v older=%+v", latest, older)
	}
}

func TestConversationWorkIsAtomicWithDispositionAndRetry(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	var attempts atomic.Int32
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		ResolveFocus: managerchat.ResolveFocus,
		LoadFacts:    managerchat.LoadFacts,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if input.Message.RequestID == "status" {
				if input.CurrentWorkID == "" || input.CurrentRunID == "" || input.CurrentFocus == nil || input.CurrentFocus.ID != input.CurrentWorkID {
					return managerchat.Decision{}, errors.New("the follow-up lost its execution association")
				}
				return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "The assignment is queued."}, nil
			}
			return managerchat.Decision{
				Kind: managerchat.CreateWorkDecision, Reply: "I already finished", Title: "Check the release notes",
				Instruction: "Compare the release notes to the listed changes without editing them",
			}, nil
		}),
		ApplyAction: func(ctx context.Context, tx *sql.Tx, input managerchat.ReasoningInput, decision managerchat.Decision) (managerchat.Links, error) {
			links, err := managerchat.ApplyAction(ctx, tx, input, decision)
			if err == nil && attempts.Add(1) == 1 {
				return managerchat.Links{}, errors.New("synthetic failure after writing Work and Run")
			}
			return links, err
		},
	})
	runningChat(t, chat)
	sent := sendTurn(t, router, "delegate", "Please check our release notes")
	failed := waitTurn(t, router, sent.ID, "failed")
	if failed.Error == nil || failed.Error.Code != "action_failed" || failed.WorkID != "" || failed.RunID != "" {
		t.Fatalf("rollback left an invalid conversation disposition: %+v", failed)
	}
	for _, path := range []string{"/work", "/runs"} {
		var persisted struct {
			Items []json.RawMessage `json:"items"`
		}
		chatRequest(t, router, "GET", path, "", 200, &persisted)
		if len(persisted.Items) != 0 {
			t.Fatalf("failed conversation left %s outside the disposition transaction: %+v", path, persisted.Items)
		}
	}
	path := "/manager/chat/messages/" + sent.ID + "/retry"
	chatRequest(t, router, "POST", path, "", 202, nil)
	dispatched := waitTurn(t, router, sent.ID, "dispatched")
	if dispatched.Reply == "I already finished" || dispatched.WorkID == "" || dispatched.RunID == "" || dispatched.RunStatus != "queued" {
		t.Fatalf("successful dispatch did not use saved execution receipts: %+v", dispatched)
	}
	var replay managerchat.Turn
	chatRequest(t, router, "POST", path, "", 202, &replay)
	if replay.ID != sent.ID || replay.WorkID != dispatched.WorkID || replay.RunID != dispatched.RunID {
		t.Fatalf("retry replay changed action receipt: %+v", replay)
	}
	followup := sendTurn(t, router, "status", "How is that going?")
	answer := waitTurn(t, router, followup.ID, "answered")
	if answer.WorkID != "" || answer.RunID != "" {
		t.Fatalf("a status question initiated another action: %+v", answer)
	}
	var history page
	chatRequest(t, router, "GET", "/manager/chat?limit=1", "", 200, &history)
	if len(history.Facts) != 0 {
		t.Fatal("ordinary conversation polling loaded the full facts projection")
	}
	chatRequest(t, router, "GET", "/manager/chat?limit=1&include_facts=true", "", 200, &history)
	if history.CurrentWorkID != dispatched.WorkID || history.CurrentRunID != dispatched.RunID ||
		history.CurrentFocus == nil || history.CurrentFocus.ID != dispatched.WorkID ||
		!strings.Contains(string(history.Facts), dispatched.RunID) || attempts.Load() != 2 {
		t.Fatalf("follow-up lost the existing Work status or caused another dispatch: %+v, attempts=%d", history, attempts.Load())
	}
}

func TestConversationRecallRetainsEarlierDiscussionAndConstraints(t *testing.T) {
	inputs := make(chan managerchat.ReasoningInput, 2)
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if strings.HasPrefix(input.Message.RequestID, "recall") {
				inputs <- input
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "Understood."}, nil
		}),
	})
	runningChat(t, chat)
	sendTurn(t, router, "warmup", "Some other discussion")
	original := "The copperhead checklist" + strings.Repeat(" carries context,", 200) + " and never change permissions."
	reference := sendTurn(t, router, "important", original)
	for i := range 15 {
		sendTurn(t, router, fmt.Sprintf("short-%d", i), "An unrelated short discussion.")
	}
	shortRecall := sendTurn(t, router, "recall-1", "What was the copperhead constraint?")
	waitTurn(t, router, shortRecall.ID, "answered")
	short := <-inputs
	if !containsTurn(short.History, reference.ID, original) {
		t.Fatal("a prior discussion was lost past twelve turns or trimmed despite available budget")
	}

	for i := range 10 {
		sendTurn(t, router, fmt.Sprintf("long-%d", i), strings.Repeat("Different background here. ", 270))
	}
	longRecall := sendTurn(t, router, "recall-2", "What was the copperhead constraint?")
	waitTurn(t, router, longRecall.ID, "answered")
	extended := <-inputs
	if !containsTurn(extended.History, reference.ID, "never change permissions.") {
		t.Fatal("a relevant older discussion lost its trailing constraint after the recent budget filled")
	}
	if extended.CurrentWorkID != "" || extended.CurrentRunID != "" {
		t.Fatalf("conversation-only memory fabricated execution: %+v", extended)
	}
}

func containsTurn(history []managerchat.Turn, id, text string) bool {
	for _, turn := range history {
		if turn.ID == id && strings.Contains(turn.Text, text) {
			return true
		}
	}
	return false
}
