package managerchat_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestOriginLooksUpAndDelegatesSingleWork(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "wire")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	t.Setenv("ACP_TEST_LOG", log)

	cfg := managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction}
	_, chat, router := openChat(t, filepath.Join(root, "pmc.db"), cfg)
	actionJSON(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"worker-choice","profile":"dsh","model":"fixture-worker"}]}`, "", 200)
	runningChat(t, chat)
	turn := sendTurn(t, router, "single-lookup", "Delegate a single measurement: check Sample latency only if no matching Work exists. Use worker-choice and inspect read-only.")
	turn = waitTurn(t, router, turn.ID, "dispatched")
	run := actionJSON(t, router, "GET", "/runs/"+turn.RunID, "", "", 200)
	selection, _ := run["model_selection"].(map[string]any)
	if turn.Decision != managerchat.CreateWorkDecision || turn.WorkTitle != "Sample latency" || selection["preset_id"] != "worker-choice" ||
		len(actionJSON(t, router, "GET", "/runs", "", "", 200)["items"].([]any)) != 1 {
		t.Fatal("expected one ordinary dispatch after lookup", turn, run)
	}
	contract, err := os.ReadFile(log + ".instructions")
	if err != nil || !strings.Contains(string(contract), "a single assignment uses only the existing create_work or continue_work fields") ||
		!strings.Contains(string(contract), "The lookup field belongs only inside a delegate_work assignment.") {
		t.Fatal("the ACP prompt does not distinguish the single decision from the batch lookup field", err)
	}
	if wire, err := os.ReadFile(log); err != nil || strings.Count(string(wire), `"session/prompt"`) != 1 {
		t.Fatal("lookup and dispatch did not share exactly one prompt", err)
	}
}

func TestOriginLooksUpAndDelegatesIndependentWork(t *testing.T) {
	for _, origin := range []string{"web", "private"} {
		t.Run(origin, func(t *testing.T) { checkIndependentWork(t, origin) })
	}
}
func checkIndependentWork(t *testing.T, origin string) {
	cfg := managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction}
	db, _, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), cfg, feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.DigestSourcesMigration, feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, feishu.OriginReplyMigration, feishu.WorkResultDigestMigration, feishu.IndependentDigestMigration)
	transport := &stageTransport{}
	bridge := feishu.New(db, transport)
	cfg.PrivateReplies = bridge
	chat := managerchat.New(db, cfg)
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	worker, err := filepath.Abs("testdata/worker-dsh.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_DSH_BIN", worker)
	actionJSON(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"worker-choice","profile":"dsh","model":"fixture-worker"}]}`, "", 200)
	wire := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", wire)
	project := actionJSON(t, router, "POST", "/missions", `{"kind":"project","title":"Assigned project"}`, "", 201)["id"].(string)
	existing := actionJSON(t, router, "POST", "/work", fmt.Sprintf(`{"title":"Sample inventory","mission_id":%q}`, project), "", 201)["id"].(string)
	ledger := actionJSON(t, router, "POST", "/work", fmt.Sprintf(`{"title":"Sample ledger","mission_id":%q}`, project), "", 201)["id"].(string)
	request := "Delegate independent measurements: read inventory on " + existing + ", inspect Sample balance on a new card only if absent; use worker-choice for both; leave unrelated records alone. If inventory needs another read after its result, only recheck that inventory. Read-only."
	if origin == "private" {
		request = "Use Worker preset: worker-choice\n" + request
	}
	expectedCards := 3
	if origin == "web" {
		actionJSON(t, router, "POST", "/work", `{"title":"Sample balance","outcome":"outside the selected project"}`, "", 201)
		expectedCards++
	}
	start()
	runningChat(t, chat)
	submit := func() managerchat.Turn {
		if origin == "web" {
			var turn managerchat.Turn
			body := fmt.Sprintf(`{"request_id":"independent-request","text":%q,"project_id":%q}`, request, project)
			chatRequest(t, router, "POST", "/manager/chat/messages", body, 202, &turn)
			return turn
		}
		err := bridge.Receive(t.Context(), feishu.IncomingMessage{ID: "independent-request", ChatID: "private", ChatType: "p2p", SenderID: "operator", SenderType: "user", MessageType: "text", Text: request})
		if err != nil {
			t.Fatal(err)
		}
		var turn managerchat.Turn
		if err := db.QueryRow("SELECT turn_id FROM feishu_inbox WHERE message_id='independent-request'").Scan(&turn.ID); err != nil {
			t.Fatal(err)
		}
		return turn
	}
	if _, err := db.Exec(`INSERT INTO feishu_bindings(id,app_id,chat_id,chat_type,label,profile,cwd,created_at,updated_at,digest_since)
        VALUES('private','local','private','p2p','','codex',?,'','',''),('group','local','group','group','','codex',?,'','','enabled')`, root, root); err != nil {
		t.Fatal(err)
	}
	submitted := submit()
	turn := waitTurn(t, router, submitted.ID, "dispatched")
	if origin == "web" {
		if turn.Reply != "本轮已安排 2 项 Worker 执行，2 项未新派。" {
			t.Fatalf("Web reply repeated internal item details: %q", turn.Reply)
		}
	} else {
		for _, want := range []string{"Sample inventory", "Sample balance", "Sample ledger", "未派"} {
			if !strings.Contains(turn.Reply, want) {
				t.Fatalf("missing %s in private receipt %q", want, turn.Reply)
			}
		}
	}
	repeated := submit()
	if repeated.ID != submitted.ID {
		t.Fatal("request was applied twice")
	}
	if turn.Action == nil || len(turn.Action.Assignments) != 4 {
		t.Fatalf("missing assignment receipts: %+v", turn.Action)
	}
	items := turn.Action.Assignments
	if items[0].Work != existing || items[0].Run == "" || items[1].Work == "" || items[1].Work == existing || items[1].Run == "" || items[0].Run == items[1].Run || items[2].Run != "" || items[2].Disposition != "not_started" || items[3].Disposition != "already_arranged" || items[3].Run != "" || items[3].BlockingRun != items[0].Run {
		t.Fatalf("incorrect admissions: %+v", items)
	}
	for i, title := range []string{"Sample inventory", "Sample balance", "Sample ledger", "Sample inventory"} {
		item := items[i]
		if item.Label != title || strings.Contains(item.Message, "工作目录：") || strings.Contains(item.Message, root) {
			t.Fatalf("unexpected display for item %d: %+v", i, item)
		}
	}
	if items[0].Disposition != "queued" || items[1].Disposition != "queued" || !strings.Contains(items[2].Message, "未派工") || !strings.Contains(items[3].Message, "没有重复派发") {
		t.Fatalf("missing admission status or reason: %+v", items)
	}
	if runs := actionJSON(t, router, "GET", "/runs", "", "", 200)["items"].([]any); len(runs) != 2 {
		t.Fatal("duplicate or extra dispatch", runs)
	}
	if runs := actionJSON(t, router, "GET", "/runs?target="+ledger, "", "", 200)["items"].([]any); len(runs) != 0 {
		t.Fatal("lookup granted execution", runs)
	}
	if works := actionJSON(t, router, "GET", "/work", "", "", 200)["items"].([]any); len(works) != expectedCards {
		t.Fatal("extra card", works)
	}
	raw, err := os.ReadFile(wire)
	if err != nil || strings.Count(string(raw), `"session/prompt"`) != 1 {
		t.Fatal("multiple prompts or missing evidence", err)
	}
	values := []string{"Inventory count was seventeen.", "Balance was forty units."}
	for i, x := range items[:2] {
		run := actionJSON(t, router, "GET", "/runs/"+x.Run, "", "", 200)
		prompt := run["prompt"].(string)
		if !strings.Contains(prompt, "Read-only") {
			t.Fatal(prompt)
		}
		value := values[i]
		token := waitChatToken(t, root, router, x.Run)
		model, err := os.ReadFile(filepath.Join(root, "model-"+strings.ToLower(x.Run)))
		if err != nil || string(model) != "fixture-worker" {
			t.Fatalf("Worker model %q %v", model, err)
		}
		actionJSON(t, router, "POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"next":"Verify on this card"}`, value), token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(x.Run))
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/work/"+x.Work, "", "", 200)["continuation_md"] == "Verified "+value
		})
		if origin == "private" {
			scanStageDelivery(t, db, bridge)
			if len(transport.replies) != 1+i {
				t.Fatalf("after %d completed Works got %v", i+1, transport.replies)
			}
		}
	}

	if origin == "private" {
		scanStageDelivery(t, db, bridge)
		if len(transport.replies) != 2 || transport.cards != 0 {
			t.Fatal("duplicate or group delivery", transport.replies, transport.cards)
		}
		ack := transport.replies[0]
		if ack.original != "independent-request" || ack.text != turn.Reply || strings.Contains(ack.text, existing) || strings.Contains(ack.text, items[0].Run) || strings.Contains(ack.text, "工作目录：") || strings.Contains(ack.text, root) {
			t.Fatalf("unexpected original private admission reply: %+v", ack)
		}
		last := transport.replies[1]
		for _, value := range values {
			if last.original != "independent-request" || !strings.Contains(last.text, value) {
				t.Fatal(last)
			}
		}
	}
}
