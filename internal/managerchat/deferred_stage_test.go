package managerchat_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

type deferredStageTransport struct {
	stageTransport
	loseAckFor string
	lost       bool
	group      []string
}

func (w *deferredStageTransport) Reply(ctx context.Context, original, text, uuid string) (string, error) {
	ack, err := w.stageTransport.Reply(ctx, original, text, uuid)
	if !w.lost && strings.Contains(text, w.loseAckFor) {
		w.lost = true
		return "", errors.New("injected acknowledgement loss")
	}
	return ack, err
}

func (w *deferredStageTransport) SendCard(_ context.Context, _, body, uuid string) (string, error) {
	w.group = append(w.group, body)
	return "group-ack-" + uuid, nil
}

func TestGlobalManagerResumesDeferredStagesOnNaturalWakes(t *testing.T) {
	const privateA = "The sealed record shows 21 samples."
	const privateB = "The sealed comparison verifies 23 samples."
	const privateC = "The audit ledger verifies 24 samples."
	const webB = "The public comparison verifies 37 samples."
	const alternateB = "The alternate comparison verifies 55 samples."
	config := managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction}
	db, _, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config,
		feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.DigestSourcesMigration,
		feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, feishu.OriginReplyMigration,
		feishu.WorkResultDigestMigration, feishu.IndependentDigestMigration, feishu.DeferredDeliveryMigration)
	transport := &deferredStageTransport{loseAckFor: privateC}
	bridge := feishu.New(db, transport)
	config.PrivateReplies = bridge
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	wire := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", wire)
	t.Setenv("ACP_TEST_DEFERRED_STAGES", "1")
	t.Cleanup(func() {
		if data, err := os.ReadFile(wire + ".error"); err == nil {
			t.Logf("ACP fixture error:\n%s", data)
		}
	})
	reached, release := make(chan string, 1), make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reached <- string(body)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer gate.Close()
	finishTurn := sync.OnceFunc(func() { close(release) })
	defer finishTurn()
	t.Setenv("ACP_TEST_GATE", gate.URL)
	if _, err := db.Exec(`INSERT INTO feishu_bindings(id,app_id,chat_id,chat_type,label,profile,cwd,created_at,updated_at,digest_since)
		VALUES('private','local','private','p2p','','codex',?,'','',''),('group','local','group','group','','codex',?,'','','enabled')`, root, root); err != nil {
		t.Fatal(err)
	}
	start()
	runningChat(t, managerchat.New(db, config))

	runs := func(work string) []any {
		t.Helper()
		return actionJSON(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any)
	}
	checkpoint := func(run, cp string) {
		t.Helper()
		token := waitChatToken(t, root, router, run)
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "finished"
		})
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
	}
	settle := func(run, summary, next string) {
		t.Helper()
		cp := fmt.Sprintf(`{"summary":%q,"next":%q}`, summary, next)
		if next == "" {
			cp = fmt.Sprintf(`{"summary":%q,"work_followup":"none"}`, summary)
		}
		checkpoint(run, cp)
	}
	accept := func(source, text string) managerchat.Turn {
		t.Helper()
		text = "Deferred inspection " + source + ": " + text
		if source != "private" {
			return waitTurn(t, router, sendTurn(t, router, source, text).ID, "dispatched")
		}
		message := feishu.IncomingMessage{ID: source, ChatID: "private", ChatType: "p2p", SenderID: "operator",
			SenderType: "user", MessageType: "text", Text: text}
		if err := bridge.Receive(t.Context(), message); err != nil {
			t.Fatal(err)
		}
		var turn string
		if err := db.QueryRow("SELECT turn_id FROM feishu_inbox WHERE message_id=?", source).Scan(&turn); err != nil {
			t.Fatal(err)
		}
		return waitTurn(t, router, turn, "dispatched")
	}
	wakeFor := func(run string) string {
		t.Helper()
		var wake string
		if err := db.QueryRow(`SELECT t.id FROM run_inputs i JOIN manager_chat_turns t
			ON t.request_id='global-work-result/'||i.pending_id WHERE i.run_id=?`, run).Scan(&wake); err != nil {
			t.Fatal(err)
		}
		return wake
	}
	processResult := func(turn managerchat.Turn, summary string) {
		t.Helper()
		settle(turn.RunID, summary, "Consider the stored read-only comparison")
		waitTurn(t, router, wakeFor(turn.RunID), "answered")
	}
	unapproved := accept("unapproved", "Inspect a sample and consider the comparison only in the immediate result. Do not keep it for later.")
	processResult(unapproved, "The optional comparison was omitted.")
	private := accept("private", "Read the samples now and, if useful in a future turn, read the stored private comparison. If that comparison warrants it, verify its sample count in the audit ledger right after it returns. Read-only.")
	processResult(private, privateA)
	scanStageDelivery(t, db, bridge)
	if len(transport.replies) != 2 || transport.replies[1].original != "private" || !strings.Contains(transport.replies[1].text, privateA) {
		t.Fatalf("the original private result was not delivered before the deferred stage: %+v", transport.replies)
	}
	originalResult := transport.replies[1]
	web := accept("web", "Read the samples now and, if useful in a future turn, read the stored public comparison. Read-only.")
	// The Worker has finished its own assignment. Only the originating
	// user granted the later comparison; the Worker supplies no next step.
	actionJSON(t, router, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"result","summary":"Synthetic inventories A=v1, B=v2"}`, web.WorkID), waitChatToken(t, root, router, web.RunID), 201)
	settle(web.RunID, "The public record shows 35 samples.", "")
	waitTurn(t, router, wakeFor(web.RunID), "answered")
	alternate := accept("alternate", "Read the alternate sample source now. You may follow up on its stored comparison another time if useful. Only read.")
	checkpoint(alternate.RunID, `{"summary":"The alternate record shows 54 samples."}`)
	waitTurn(t, router, wakeFor(alternate.RunID), "answered")
	paused := accept("pause", "Read this sample source now. You may read its stored comparison another time if useful. Only read.")
	processResult(paused, "The third record shows 61 samples.")
	zero := sendTurn(t, router, "ordinary-declines", "What day comes after Sunday?")
	if done := waitTurn(t, router, zero.ID, "answered"); done.Reply != "Monday." {
		t.Fatalf("declining the stages should just answer the question: %+v", done)
	}
	for _, item := range []managerchat.Turn{private, web, alternate, paused, unapproved} {
		if len(runs(item.WorkID)) != 1 {
			t.Fatal("retaining a stage started work before a natural wake", item.WorkID)
		}
	}

	ordinary := sendTurn(t, router, "ordinary-first", "What day comes after Monday?")
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		var current managerchat.Turn
		chatRequest(t, router, "GET", "/manager/chat/messages/"+ordinary.ID, "", 200, &current)
		t.Fatalf("the ordinary reply never received its exact offered stages: %+v", current)
	}
	var live managerchat.Turn
	chatRequest(t, router, "GET", "/manager/chat/messages/"+ordinary.ID, "", 200, &live)
	if live.State != "thinking" || live.Reply != "Tuesday." || len(runs(web.WorkID)) != 1 ||
		len(runs(alternate.WorkID)) != 1 || len(runs(private.WorkID)) != 1 {
		t.Fatalf("the ordinary answer was not visible ahead of execution: %+v", live)
	}
	actionJSON(t, router, "PATCH", "/work/"+paused.WorkID, `{"status":"paused"}`, "", 200)
	finishTurn()
	waitTurn(t, router, ordinary.ID, "answered")
	if len(runs(paused.WorkID)) != 1 {
		t.Fatal("an operator pause after the offer was ignored")
	}
	resumed := func(item managerchat.Turn) string {
		t.Helper()
		current := runs(item.WorkID)
		if len(current) != 2 {
			t.Fatalf("expected one resumed stage for %s, found %d runs", item.WorkID, len(current))
		}
		for _, candidate := range current {
			if id := candidate.(map[string]any)["id"].(string); id != item.RunID {
				return id
			}
		}
		t.Fatal("deferred work did not have a separate Run")
		return ""
	}
	assertScope := func(run, instruction, prior, foreign string) {
		t.Helper()
		waitChatToken(t, root, router, run)
		prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(run)))
		if text := string(prompt); err != nil || !strings.Contains(text, instruction) || !strings.Contains(text, prior) || strings.Contains(text, foreign) {
			t.Fatalf("resumed Worker lost its granted instruction or mixed results: %s (%v)", text, err)
		}
	}
	webRun := resumed(web)
	alternateRun := resumed(alternate)
	assertScope(webRun, "Read the stored comparison for web, read-only", "The public record shows 35 samples.", privateA)
	settle(webRun, webB, "")
	assertScope(alternateRun, "Read the stored comparison for alternate, read-only", "The alternate record shows 54 samples.", webB)
	checkpoint(alternateRun, fmt.Sprintf(`{"summary":%q}`, alternateB))

	trigger := accept("trigger", "Read the independent inventory now.")
	processResult(trigger, "The independent count is 42 samples.")
	privateRun := resumed(private)
	assertScope(privateRun, "Read the stored comparison for private, read-only", privateA, webB)
	if got := actionJSON(t, router, "GET", "/work/"+trigger.WorkID, "", "", 200)["continuation_md"]; got != "Compare the independently confirmed 42 samples" {
		t.Fatalf("the triggering result did not advance its own Work: %v", got)
	}
	readReplies := func(run string) []managerchat.RunReplyReceipt {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		receipts, err := feishu.OriginalRunReplies(t.Context(), tx, private.ID, run)
		if err != nil {
			t.Fatal(err)
		}
		return receipts
	}
	if received := readReplies(privateRun); len(received) != 0 {
		t.Fatalf("the previous private result was misreported for the new Run: %+v", received)
	}
	settle(privateRun, privateB, "Verify the sample count in the audit ledger")
	verification := waitTurn(t, router, wakeFor(privateRun), "dispatched")
	if verification.WorkID != private.WorkID || verification.RunID == "" || verification.RunID == privateRun {
		t.Fatalf("the uninterrupted stage was not dispatched on the original Work: %+v", verification)
	}
	scanStageDelivery(t, db, bridge)
	if len(transport.replies) != 2 {
		t.Fatalf("an uninterrupted stage must not send an intermediate result: %+v", transport.replies)
	}
	assertScope(verification.RunID, "Verify the count in the audit ledger, read-only", privateB, webB)
	if received := readReplies(verification.RunID); len(received) != 0 {
		t.Fatalf("the initial receipt cannot confirm a later run in the chain: %+v", received)
	}
	settle(verification.RunID, privateC, "")
	scanStageDelivery(t, db, bridge)
	if received := readReplies(verification.RunID); len(received) != 1 || received[0].Kind != "result" || received[0].HasReplyID || received[0].SentAt != "" {
		t.Fatalf("an acknowledgement loss must leave only this Run's result pending: %+v", received)
	}
	if len(transport.replies) != 3 {
		t.Fatalf("expected one attempted delivery of the deferred result: %+v", transport.replies)
	}
	deferredResult := transport.replies[2]
	if _, err := db.Exec("UPDATE feishu_outbox SET next_attempt_at='' WHERE uuid=? AND sent_at=''", deferredResult.id); err != nil {
		t.Fatal(err)
	}
	scanStageDelivery(t, db, bridge)
	scanStageDelivery(t, db, bridge)
	if received := readReplies(verification.RunID); len(received) != 1 || received[0].Kind != "result" || !received[0].HasReplyID || received[0].SentAt == "" {
		t.Fatalf("the acknowledged result did not belong to the new Run: %+v", received)
	}
	if received := readReplies(privateRun); len(received) != 0 {
		t.Fatalf("the final acknowledgement was attributed to an intermediate Run: %+v", received)
	}
	if len(transport.replies) != 4 || transport.replies[3] != deferredResult || deferredResult.original != "private" ||
		deferredResult.id == originalResult.id || !strings.Contains(deferredResult.text, privateC) ||
		strings.Contains(deferredResult.text, privateA) || strings.Contains(deferredResult.text, privateB) {
		t.Fatalf("the private deferred result did not retry with its own stable UUID: %+v", transport.replies)
	}
	for _, card := range transport.group {
		if strings.Contains(card, privateA) || strings.Contains(card, privateB) || strings.Contains(card, privateC) {
			t.Fatalf("private Worker evidence reached a group card: %s", card)
		}
	}
	stale := sendTurn(t, router, "ordinary-empty", "What day comes after Tuesday?")
	if done := waitTurn(t, router, stale.ID, "answered"); done.Reply != "Wednesday." {
		t.Fatalf("no candidates should leave the ordinary answer unchanged: %+v", done)
	}
	for _, item := range []struct {
		turn  managerchat.Turn
		count int
	}{{private, 3}, {web, 2}, {alternate, 2}, {paused, 1}, {trigger, 1}, {unapproved, 1}} {
		if n := len(runs(item.turn.WorkID)); n != item.count {
			t.Fatalf("duplicate or unauthorized Worker for %s: %d", item.turn.WorkID, n)
		}
	}
	type chatMessage struct {
		managerchat.Turn
		DeferredResults []struct {
			WorkID  string `json:"work_id"`
			RunID   string `json:"run_id"`
			Summary string `json:"summary"`
		} `json:"deferred_results"`
	}
	for _, source := range []struct {
		turn         managerchat.Turn
		run, summary string
	}{{web, webRun, webB}, {alternate, alternateRun, alternateB}} {
		var original chatMessage
		chatRequest(t, router, "GET", "/manager/chat/messages/"+source.turn.ID, "", 200, &original)
		if got := original.DeferredResults; len(got) != 1 || got[0].WorkID != source.turn.WorkID ||
			got[0].RunID != source.run || got[0].Summary != source.summary {
			t.Fatalf("the finished Web result did not belong to its original message: %+v", original)
		}
	}
	var unrelated chatMessage
	chatRequest(t, router, "GET", "/manager/chat/messages/"+ordinary.ID, "", 200, &unrelated)
	if unrelated.Reply != "Tuesday." || len(unrelated.DeferredResults) != 0 {
		t.Fatalf("deferred results leaked to the unrelated wake: %+v", unrelated)
	}
	if log, err := os.ReadFile(wire); err != nil || strings.Count(string(log), `"session/new"`) != 1 ||
		strings.Count(string(log), `"session/prompt"`) != 16 {
		t.Fatalf("expected one native Manager session and no duplicate or extra wake prompts: %v", err)
	}
}
