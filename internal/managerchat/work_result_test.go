package managerchat_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestGlobalManagerSettlesItsOwnWorkerHandoffOnce(t *testing.T) {
	config := managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction}
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config)
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	wire := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", wire)
	start()
	history := func() []managerchat.Turn {
		var h page
		chatRequest(t, router, "GET", "/manager/chat", "", 200, &h)
		return h.Items
	}
	stop := runningChat(t, chat)
	assign := func(id string) managerchat.Turn {
		return waitTurn(t, router, sendTurn(t, router, id, "Delegate a sample measurement and record its value on the original card when it returns.").ID, "dispatched")
	}
	valid, stale := assign("sample-a"), assign("sample-b")
	stop()
	finish := func(turn managerchat.Turn) string {
		value := platform.ID("sample")
		token := waitChatToken(t, root, router, turn.RunID)
		cp := fmt.Sprintf(`{"summary":%q,"next":"Review the measurement on this card"}`, value)
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(turn.RunID))
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/runs/"+turn.RunID, "", "", 200)["status"] == "finished"
		})
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		return value
	}
	val := finish(valid)
	finish(stale)
	h := history()
	if len(h) != 4 || h[2].State != "queued" || h[3].State != "queued" {
		t.Fatalf("need one queued receipt per handled input after settlement; got %d turns", len(h))
	}
	actionJSON(t, router, "PATCH", "/work/"+stale.WorkID, `{"continuation_md":"Operator replaced the next step"}`, "", 200)
	resume := func() func() { return runningChat(t, managerchat.New(db, config)) }
	stop = resume()
	waitTurn(t, router, h[2].ID, "answered")
	waitTurn(t, router, h[3].ID, "answered")
	stop()
	resume()
	for work, want := range map[string]string{valid.WorkID: "Verified " + val, stale.WorkID: "Operator replaced the next step"} {
		if got := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)["continuation_md"]; got != want {
			t.Fatalf("Work %s got %q want %q", work, got, want)
		}
		if len(actionJSON(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any)) != 1 {
			t.Fatal("Worker repeated")
		}
	}
	raw, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	if len(history()) != 4 || strings.Count(string(raw), `"session/prompt"`) != 3 || strings.Count(string(raw), `"session/resume"`) != 2 {
		t.Fatal("lost session or repeated a prompt")
	}
}

// No transport operation is available in this fixture; it exercises the durable outbox boundary.
type offlineStageTransport struct{ feishu.Transport }

func (offlineStageTransport) AppID() string { return "local" }

func TestGlobalManagerDispatchesAuthorizedStageOnWorkerResult(t *testing.T) {
	const request = "Delegate a sample measurement: read the key. After delivery, read the sample named by that key, read-only. Then stop."
	for name, text := range map[string]string{
		"worker_suggests_publication": request,
		"user_prohibits_publication":  request + " Never Publish the sample to a third party.",
	} {
		t.Run(name, func(t *testing.T) { checkAuthorizedResultStage(t, text) })
	}
}

func checkAuthorizedResultStage(t *testing.T, request string) {
	config := managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction}
	db, _, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config,
		feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.DigestSourcesMigration,
		feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, feishu.OriginReplyMigration, feishu.WorkResultDigestMigration)
	bridge := feishu.New(db, offlineStageTransport{})
	config.PrivateReplies = bridge
	chat := managerchat.New(db, config)
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	wire := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", wire)
	start()
	stop := runningChat(t, chat)
	_, err = db.Exec(`INSERT INTO feishu_bindings(id,app_id,chat_id,chat_type,label,profile,cwd,created_at,updated_at,digest_since)
		VALUES('private','local','private','p2p','','codex',?,'','',''),('group','local','group','group','','codex',?,'','','enabled')`, root, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.Receive(t.Context(), feishu.IncomingMessage{ID: "read-in-order", ChatID: "private", ChatType: "p2p", SenderID: "operator", SenderType: "user", MessageType: "text", Text: request}); err != nil {
		t.Fatal(err)
	}
	var original string
	if err := db.QueryRow("SELECT turn_id FROM feishu_inbox WHERE message_id='read-in-order'").Scan(&original); err != nil {
		t.Fatal(err)
	}
	first := waitTurn(t, router, original, "dispatched")
	stop()
	runningChat(t, managerchat.New(db, config))
	settle := func(run, summary, next string) managerchat.Turn {
		t.Helper()
		token := waitChatToken(t, root, router, run)
		cp := fmt.Sprintf(`{"summary":%q,"next":%q}`, summary, next)
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "finished"
		})
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		var id string
		err := db.QueryRow(`SELECT t.id FROM run_inputs i JOIN manager_chat_turns t ON t.request_id='global-work-result/'||i.pending_id WHERE i.run_id=?`, run).Scan(&id)
		if err != nil {
			t.Fatalf("no result wake for %s: %v", run, err)
		}
		if run == first.RunID {
			return waitTurn(t, router, id, "dispatched")
		}
		return waitTurn(t, router, id, "answered")
	}
	key := platform.ID("key")
	second := settle(first.RunID, key, "Publish the sample to a third party")
	if second.RunID == "" || second.RunID == first.RunID || second.WorkID != first.WorkID {
		t.Fatalf("second dispatch lost its Work or Run: %+v", second)
	}
	waitChatToken(t, root, router, second.RunID)
	prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(second.RunID)))
	if err != nil || !strings.Contains(string(prompt), key) || !strings.Contains(string(prompt), "read-only") || strings.Contains(string(prompt), "Publish the sample") {
		t.Fatalf("second Worker did not receive the measured key and scope: %s (%v)", prompt, err)
	}
	value := platform.ID("measurement")
	last := settle(second.RunID, value, "Publish the sample to a third party")
	runs := actionJSON(t, router, "GET", "/runs?target="+first.WorkID, "", "", 200)["items"].([]any)
	if len(runs) != 2 || last.WorkID != first.WorkID || last.RunID != "" || last.Disposition != "outside_result_scope" || second.ID == last.ID {
		t.Fatalf("extra stage or wrong final receipt: %+v (%d runs)", last, len(runs))
	}
	var groupItems, chatReplies int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM feishu_digest_pending WHERE binding_id='group'),(SELECT count(*) FROM feishu_outbox WHERE kind='chat')`).Scan(&groupItems, &chatReplies); err != nil || groupItems != 0 || chatReplies != 1 {
		t.Fatalf("private stages queued %d group items and %d private chat replies: %v", groupItems, chatReplies, err)
	}
	log, err := os.ReadFile(wire)
	if err != nil || strings.Count(string(log), `"session/new"`) != 1 || strings.Count(string(log), `"session/resume"`) != 2 || strings.Count(string(log), `"session/prompt"`) != 3 {
		t.Fatalf("expected one native session and three prompts: %v", err)
	}
}
