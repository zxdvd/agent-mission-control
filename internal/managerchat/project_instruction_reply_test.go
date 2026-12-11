package managerchat_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestWebProjectInstructionAcceptsAReplyToItsReceipt(t *testing.T) {
	t.Run("stopped grant", func(t *testing.T) { checkWebProjectInstructionReceipt(t, false) })
	t.Run("different session", func(t *testing.T) { checkWebProjectInstructionReceipt(t, true) })
}

func checkWebProjectInstructionReceipt(t *testing.T, changeSession bool) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	const grant = "Keep the Samples project moving across turns. Read-only sample checks and findings on existing cards."
	const first = "Use the delivered sample to finish the agreed count."
	const second = "Also check the duplicate keys on the same sample."
	const status = "Has the count finished?"
	fixtureJSON := func(value any) string {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	t.Setenv("ACP_TEST_DECISIONS", fixtureJSON(map[string]any{
		grant: map[string]any{"kind": "domain_action", "operation_name": "create_run", "reply": "Review.", "operation_args": fixtureJSON(map[string]any{
			"body": map[string]any{"target_kind": "manager", "project_id": "Samples", "profile": "dsh", "prompt": grant, "ongoing_project": true},
		})},
		first:  map[string]any{"kind": "reply", "project_delegation_change": "instruct", "reply": "Recorded."},
		second: map[string]any{"kind": "reply", "project_delegation_change": "instruct", "reply": "Recorded."},
		status: map[string]any{"kind": "reply", "reply": "The count finished."},
	}))
	runningChat(t, chat)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
	other := call("POST", "/missions", `{"kind":"project","title":"Other project"}`, "", 201)["id"].(string)
	proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
	if proposal.Action == nil || !proposal.Action.ConfirmationPending {
		t.Fatalf("expected a confirmable grant: %+v", proposal)
	}
	message := func(body map[string]any, state string) managerchat.Turn {
		t.Helper()
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fixtureJSON(body), 202, &turn)
		return waitTurn(t, router, turn.ID, state)
	}
	accepted := message(map[string]any{"request_id": "accept", "confirm_turn_id": proposal.ID, "text": "Confirm"}, "answered")
	start()
	settle := func(id, token string) {
		t.Helper()
		call("POST", "/checkpoint", `{"summary":"Finished the available authorized sample checks. No other sample is ready to check.","project_disposition":"no_action"}`, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
		waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
	}
	settle(accepted.RunID, waitChatToken(t, root, router, accepted.RunID))

	reply := func(key, quoted, project, text, state string) managerchat.Turn {
		t.Helper()
		return message(map[string]any{"request_id": key, "reply_to_turn": quoted, "project_id": project, "text": text}, state)
	}
	resume := func(receipt managerchat.Turn, text string) {
		t.Helper()
		if receipt.Action == nil || receipt.Action.Name != "instruct_project_manager" || receipt.Action.Status != "completed" {
			t.Fatalf("instruction did not reach the project: %+v", receipt)
		}
		var id string
		waitAction(t, func() bool {
			for _, item := range call("GET", "/runs?target=default", "", "", 200)["items"].([]any) {
				run := item.(map[string]any)
				if run["role"] == "manager" && run["status"] == "running" {
					id = run["id"].(string)
					return true
				}
			}
			return false
		})
		token := waitChatToken(t, root, router, id)
		native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(id)))
		ctx := call("GET", "/context", "", token, 200)
		scope := ctx["project_delegation"].(map[string]any)
		input := ctx["inputs"].([]any)[0].(map[string]any)["payload"].(map[string]any)
		if err != nil || string(native) != "native-"+strings.ToLower(accepted.RunID) ||
			scope["confirmed_by_web_turn"] != accepted.ID || scope["revision"] != float64(1) ||
			input["operator_turn"] != receipt.ID || input["operator_message"] != text {
			t.Fatalf("wrong session, grant or operator input: %q %v %v (%v)", native, scope, input, err)
		}
		settle(id, token)
	}

	one := reply("first", proposal.ID, project, first, "answered")
	resume(one, first)
	two := reply("second", one.ID, project, second, "answered")
	resume(two, second)

	read := reply("status", two.ID, project, status, "answered")
	if read.Action != nil || read.Reply != "The count finished." {
		t.Fatalf("a status question changed the delegation: %+v", read)
	}
	reject := func(key, turn, project string) {
		t.Helper()
		failed := reply(key, turn, project, second, "failed")
		if failed.Error == nil || failed.Error.Code != "project_delegation_unresolved" {
			t.Fatalf("%s: %+v", key, failed)
		}
	}
	reject("other-project", two.ID, other)
	reject("quoted-status", read.ID, project)
	if changeSession {
		t.Setenv("PMC_MANAGER_CWD", t.TempDir())
		// A normal Web turn establishes the other native conversation first.
		waitTurn(t, router, sendTurn(t, router, "new-session", status).ID, "answered")
		reject("different-session", two.ID, project)
	} else {
		stopped := message(map[string]any{
			"request_id": "stop", "confirm_turn_id": accepted.ID, "project_id": project, "text": "Stop", "stop_delegation_revision": 1,
		}, "answered")
		if stopped.Action == nil || stopped.Action.Status != "completed" {
			t.Fatalf("failed to stop test grant: %+v", stopped)
		}
		reject("stopped", two.ID, project)
	}
	if pending := call("GET", "/pending?target=default&state=queued", "", "", 200)["items"].([]any); len(pending) != 0 {
		t.Fatalf("unexpected project input: %v", pending)
	}
	if runs := call("GET", "/runs", "", "", 200)["items"].([]any); len(runs) != 3 {
		t.Fatalf("unexpected project run: %v", runs)
	}
}
