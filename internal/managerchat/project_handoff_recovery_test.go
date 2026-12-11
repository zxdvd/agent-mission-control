package managerchat_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestProjectHandoffRecoveryWithoutCheckpointDoesNotResumeAgain(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, LoadFacts: managerchat.LoadFacts, ResolveFocus: managerchat.ResolveFocus,
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, startRuntime := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, router, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Sample audits"}`, "", 201)["id"].(string)
	const grant = "Keep the sample audits moving. Read the saved evidence and write results to the existing Work."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":%q,"profile":"dsh","prompt":%q,"ongoing_project":true}}`, project, grant)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope."}}`, grant, args))
	runningChat(t, chat)
	proposal := waitTurn(t, router, sendTurn(t, router, "propose", grant).ID, "answered")
	var confirmation managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"approve","confirm_turn_id":%q,"text":"Confirm"}`, proposal.ID), 202, &confirmation)
	owner := waitTurn(t, router, confirmation.ID, "answered").RunID
	startRuntime()
	ownerToken := waitChatToken(t, root, router, owner)
	call("POST", "/checkpoint", `{"summary":"Read the sample evidence."}`, ownerToken, 200)
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(owner))
	var correctiveRun string
	waitAction(t, func() bool {
		for _, item := range call("GET", "/runs", "", "", 200)["items"].([]any) {
			if r := item.(map[string]any); r["id"] != owner && r["status"] == "running" {
				correctiveRun = r["id"].(string)
				return true
			}
		}
		return false
	})
	correctionToken := waitChatToken(t, root, router, correctiveRun)
	inputs := call("GET", "/context", "", correctionToken, 200)["inputs"].([]any)
	if len(inputs) != 1 || inputs[0].(map[string]any)["payload"].(map[string]any)["project_handoff"] != true {
		t.Fatalf("unexpected corrective input: %v", inputs)
	}
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(correctiveRun))
	var failed map[string]any
	waitAction(t, func() bool {
		failed = call("GET", "/runs/"+correctiveRun, "", "", 200)
		return failed["status"] == "failed"
	})
	if failed["attempt"] != float64(1) || failed["needs_review"] != true {
		t.Fatalf("an exhausted recovery relaunched or lost the unresolved result: %v", failed)
	}
	if runs := call("GET", "/runs", "", "", 200)["items"].([]any); len(runs) != 2 {
		t.Fatalf("a recovery became another queued execution: %v", runs)
	}
}
