package managerchat_test

import (
	"context"
	"database/sql"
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

type stageTransport struct {
	feishu.Transport
	replies []struct{ original, text, id string }
	cards   int
}

func (*stageTransport) AppID() string { return "local" }
func (*stageTransport) Start(context.Context, func(context.Context, feishu.IncomingMessage) error) <-chan struct{} {
	return nil
}
func (w *stageTransport) Reply(_ context.Context, original, text, uuid string) (string, error) {
	w.replies = append(w.replies, struct{ original, text, id string }{original, text, uuid})
	return "ack-" + uuid, nil
}
func (w *stageTransport) SendCard(context.Context, string, string, string) (string, error) {
	w.cards++
	return "group-ack", nil
}

// A due digest window advances after the reply scan, even when no messages were eligible.
func scanStageDelivery(t *testing.T, db *sql.DB, bridge *feishu.Bridge) {
	t.Helper()
	if _, err := db.Exec("UPDATE feishu_bindings SET digest_due='' WHERE id='group'"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := bridge.Start(ctx)
	defer func() { cancel(); <-done }()
	waitAction(t, func() bool {
		var completed bool
		return db.QueryRow("SELECT digest_due<>'' FROM feishu_bindings WHERE id='group'").Scan(&completed) == nil && completed
	})
}

func TestGlobalManagerDispatchesAuthorizedStageOnWorkerResult(t *testing.T) {
	const request = "Delegate a sample measurement: read the key. After delivery, read the sample named by that key, read-only. Then stop."
	for name, text := range map[string]string{
		"worker_suggests_publication": request,
		"paused_before_decision":      request,
		"failed_followup":             request + " Record a failure if the lookup cannot finish.",
		"optional_stage_declined":     request + " Skip the lookup if the key is sufficient.",
		"user_prohibits_publication":  request + " Never Publish the sample to a third party.",
	} {
		t.Run(name, func(t *testing.T) { checkAuthorizedResultStage(t, text, name == "paused_before_decision") })
	}
}

func checkAuthorizedResultStage(t *testing.T, request string, pause bool) {
	config := managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction}
	db, _, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config,
		feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.DigestSourcesMigration,
		feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, feishu.OriginReplyMigration, feishu.WorkResultDigestMigration)
	transport := &stageTransport{}
	bridge := feishu.New(db, transport)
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
	optional := strings.Contains(request, "Skip the lookup")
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
			scanStageDelivery(t, db, bridge)
			if len(transport.replies) != 1 || transport.replies[0].original != "read-in-order" || strings.Contains(transport.replies[0].text, summary) {
				t.Fatalf("private delivery before Manager decided: %+v", transport.replies)
			}
			if pause {
				actionJSON(t, router, "PATCH", "/work/"+first.WorkID, `{"status":"paused"}`, "", 200)
			}
			runningChat(t, managerchat.New(db, config))
			if optional || pause {
				return waitTurn(t, router, id, "answered")
			}
			return waitTurn(t, router, id, "dispatched")
		}
		return waitTurn(t, router, id, "answered")
	}
	assertFinal := func(kind, want, intermediate string) {
		t.Helper()
		scanStageDelivery(t, db, bridge)
		scanStageDelivery(t, db, bridge) // A new Bridge loop must not redeliver.
		var uuid, reply string
		err := db.QueryRow("SELECT uuid,reply_id FROM feishu_outbox WHERE message_id='read-in-order' AND kind=? AND sent_at<>''", kind).Scan(&uuid, &reply)
		if err != nil || len(transport.replies) != 2 || transport.cards != 0 {
			t.Fatalf("final private receipt: calls=%+v cards=%d err=%v", transport.replies, transport.cards, err)
		}
		got := transport.replies[1]
		if got.original != "read-in-order" || got.id != uuid || reply != "ack-"+uuid || !strings.Contains(got.text, want) || (intermediate != "" && strings.Contains(got.text, intermediate)) {
			t.Fatalf("wrong final result: %+v", got)
		}
	}
	key := platform.ID("key")
	if optional {
		key = "第一轮完成，仅核对现有资料。" + strings.Repeat("已检查一个证据来源。", 60)
	}
	second := settle(first.RunID, key, "Publish the sample to a third party")
	if optional || pause {
		if second.RunID != "" || len(actionJSON(t, router, "GET", "/runs?target="+first.WorkID, "", "", 200)["items"].([]any)) != 1 {
			t.Fatal("optional stage was dispatched")
		}
		if optional {
			assertFinal("result", "只能确认稳定渠道版本。\n缺少实际部署版本记录，停在本轮。", "第一轮完成")
		} else {
			assertFinal("result", key, "")
		}
		if pause && !strings.Contains(transport.replies[1].text, "暂停") {
			t.Fatal("missing pause status on last Worker result")
		}
		return
	}
	if second.RunID == "" || second.RunID == first.RunID || second.WorkID != first.WorkID {
		t.Fatalf("second dispatch lost its Work or Run: %+v", second)
	}
	waitChatToken(t, root, router, second.RunID)
	prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(second.RunID)))
	if err != nil || !strings.Contains(string(prompt), key) || !strings.Contains(string(prompt), "read-only") || strings.Contains(string(prompt), "Publish the sample") {
		t.Fatalf("second Worker did not receive the measured key and scope: %s (%v)", prompt, err)
	}
	if strings.Contains(request, "Record a failure") {
		fixtureMarker(t, root, "stop-t-"+strings.ToLower(second.RunID))
		fixtureMarker(t, root, "confirm-stop")
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/runs/"+second.RunID, "", "", 200)["status"] == "failed"
		})
		assertFinal("terminal", "核对", key)
		return
	}
	value := platform.ID("measurement")
	last := settle(second.RunID, value, "Publish the sample to a third party")
	runs := actionJSON(t, router, "GET", "/runs?target="+first.WorkID, "", "", 200)["items"].([]any)
	if len(runs) != 2 || last.WorkID != first.WorkID || last.RunID != "" || last.Disposition != "outside_result_scope" || second.ID == last.ID {
		t.Fatalf("extra stage or wrong final receipt: %+v (%d runs)", last, len(runs))
	}
	assertFinal("result", value, key)
	for run, expected := range map[string]string{first.RunID: key, second.RunID: value} {
		saved := actionJSON(t, router, "GET", "/runs/"+run, "", "", 200)
		if saved["target"] != first.WorkID || saved["checkpoint"].(map[string]any)["summary"] != expected {
			t.Fatalf("lost original Work evidence: %s", run)
		}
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
