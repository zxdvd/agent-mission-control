package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestOperatorWakesOnlyAnIdleConfirmedProjectOnce(t *testing.T) {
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
	wire := filepath.Join(root, "wire")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", wire)
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	grant := "Keep Samples moving across turns with read-only verification on existing cards, with offline checks allowed until " + until + "."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Samples","profile":"dsh","prompt":%q,"ongoing_project":true,"review_until":%q}}`, grant, until)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope."}}`, grant, args))
	runningChat(t, chat)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
	other := call("POST", "/missions", `{"kind":"project","title":"Other samples"}`, "", 201)["id"].(string)
	work := call("POST", "/work", fmt.Sprintf(`{"title":"Count existing samples","mission_id":%q}`, project), "", 201)["id"].(string)
	proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
	if proposal.Action == nil || !proposal.Action.ConfirmationPending {
		t.Fatalf("expected a confirmation of the existing scope: %+v", proposal)
	}
	var admitted managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"accept","confirm_turn_id":%q,"text":"Confirm."}`, proposal.ID), 202, &admitted)
	accepted := waitTurn(t, router, admitted.ID, "answered")
	start()
	firstToken := waitChatToken(t, root, router, accepted.RunID)
	message := func(key, accepted, project string, revision int, stop bool) managerchat.Turn {
		t.Helper()
		field := "wake_delegation_revision"
		if stop {
			field = "stop_delegation_revision"
		}
		body := fmt.Sprintf(`{"request_id":%q,"confirm_turn_id":%q,"project_id":%q,"%s":%d,"text":"Operator control."}`, key, accepted, project, field, revision)
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", body, 202, &turn)
		if turn.State != "answered" || turn.Action == nil {
			t.Fatalf("operator control required a chat model or had no receipt: %+v", turn)
		}
		return turn
	}
	reject := func(key, turn, project string, revision int) {
		t.Helper()
		if result := message(key, turn, project, revision, false); result.Action.Status != "rejected" {
			t.Fatalf("%s should not wake the owner: %+v", key, result)
		}
	}
	reject("running", accepted.ID, project, 1)
	finish := func(id string) {
		t.Helper()
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
		waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
	}
	call("POST", "/checkpoint", fmt.Sprintf(`{"summary":"Wait for the independent sample","ready_work":%q,"after":"30m","next":"Verify the count when the sample arrives"}`, work), firstToken, 200)
	clocks := call("GET", "/schedules", "", "", 200)["items"].([]any)
	if len(clocks) != 1 {
		t.Fatalf("expected one registered wait: %+v", clocks)
	}
	schedule := clocks[0].(map[string]any)["id"].(string)
	finish(accepted.RunID)
	reject("registered-wait", accepted.ID, project, 1)
	if pending := call("GET", "/schedules/"+schedule, "", "", 200); pending["state"] != "active" {
		t.Fatalf("wake disturbed the registered wait: %+v", pending)
	}
	call("POST", "/schedules/"+schedule+"/cancel", "", "", 200)

	canonical := managerchat.Turn{}
	chatRequest(t, router, "GET", "/manager/chat/messages/"+proposal.ID, "", 200, &canonical)
	receipt := canonical.ProjectDelegation
	if receipt == nil || receipt.AcceptedTurn != accepted.ID || receipt.Project != project || receipt.Revision != 1 || !receipt.Active {
		t.Fatalf("no usable grant on original Web receipt: %+v", receipt)
	}
	reject("wrong-project", receipt.AcceptedTurn, other, receipt.Revision)
	reject("stale-revision", receipt.AcceptedTurn, receipt.Project, receipt.Revision+1)
	reject("not-accepted-turn", proposal.ID, receipt.Project, receipt.Revision)
	late := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	var beyond managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"beyond","text":"Wake with review","confirm_turn_id":%q,"project_id":%q,"wake_delegation_revision":%d,"wake_review_until":%q}`,
		receipt.AcceptedTurn, receipt.Project, receipt.Revision, late), 202, &beyond)
	if beyond.Action == nil || beyond.Action.Status != "rejected" || !strings.Contains(beyond.Reply, "original approved deadline") {
		t.Fatalf("one-time consent should not extend the original finite deadline: %+v", beyond)
	}
	wake := message("wake", receipt.AcceptedTurn, receipt.Project, receipt.Revision, false)
	if wake.Action.Name != "wake_project_manager" || wake.Action.Status != "completed" || !strings.Contains(wake.Reply, "queued") {
		t.Fatalf("wakeup had no truthful admission receipt: %+v", wake)
	}
	if replay := message("wake", receipt.AcceptedTurn, receipt.Project, receipt.Revision, false); replay.ID != wake.ID {
		t.Fatalf("same request returned a new receipt: %+v", replay)
	}
	var resumed string
	waitAction(t, func() bool {
		for _, item := range call("GET", "/runs?target=default", "", "", 200)["items"].([]any) {
			run := item.(map[string]any)
			if run["role"] == "manager" && run["status"] == "running" {
				resumed = run["id"].(string)
				return true
			}
		}
		return false
	})
	token := waitChatToken(t, root, router, resumed)
	native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(resumed)))
	ctx := call("GET", "/context", "", token, 200)
	scope := ctx["project_delegation"].(map[string]any)
	input := ctx["inputs"].([]any)[0].(map[string]any)["payload"].(map[string]any)
	if err != nil || string(native) != "native-"+strings.ToLower(accepted.RunID) ||
		scope["original_request"] != grant || scope["confirmed_by_web_turn"] != accepted.ID || scope["revision"] != float64(1) ||
		input["operator_turn"] != wake.ID || input["project_operator_wake"] != true || input["operator_message"] != nil {
		t.Fatalf("wrong owner, grant, or changed authority: %q %+v %+v (%v)", native, scope, input, err)
	}
	call("POST", "/checkpoint", `{"summary":"Verified within the scope. No further authorized action is due now.","project_disposition":"no_action"}`, token, 200)
	finish(resumed)
	again := message("another-click", receipt.AcceptedTurn, receipt.Project, receipt.Revision, false)
	if again.Action.Status != "rejected" || !strings.Contains(again.Reply, "already requested") {
		t.Fatalf("a second request for this revision should not replay it: %+v", again)
	}
	stop := message("stop", receipt.AcceptedTurn, receipt.Project, receipt.Revision, true)
	if stop.Action.Status != "completed" {
		t.Fatalf("could not stop the existing delegation: %+v", stop)
	}
	reject("stopped", receipt.AcceptedTurn, receipt.Project, receipt.Revision)
	items := call("GET", "/pending?target=default&state=all", "", "", 200)["items"].([]any)
	var wakes int
	for _, item := range items {
		if strings.HasPrefix(item.(map[string]any)["source_key"].(string), "project-operator-wake:") {
			wakes++
		}
	}
	if wakes != 1 || len(call("GET", "/runs?target=default", "", "", 200)["items"].([]any)) != 2 {
		t.Fatalf("wake created extra inputs or runs: %+v", items)
	}
	log, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	var prompts int
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		var entry struct{ Method string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Method == "session/prompt" {
			prompts++
		}
	}
	if prompts != 1 {
		t.Fatalf("operator wake should not invoke the global ACP model, got %d prompts", prompts)
	}
}

func TestLegacyProjectWakeRequiresExplicitOneUseReviewConsent(t *testing.T) {
	for _, mode := range []string{"no review permission", "direct review", "review after handoff correction"} {
		t.Run(mode, func(t *testing.T) {
			consent := mode != "no review permission"
			recoverHandoff := mode == "review after handoff correction"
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
			const grant = "Keep Samples moving in the existing scope across turns. Verify source information and record findings."
			args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Samples","profile":"dsh","prompt":%q,"ongoing_project":true}}`, grant)
			t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope."}}`, grant, args))
			runningChat(t, chat)
			attributed := withExecutionActor(db, router)
			call := func(method, path, body, token string, status int) map[string]any {
				t.Helper()
				return actionJSON(t, attributed, method, path, body, token, status)
			}
			project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
			post := func(body map[string]any) managerchat.Turn {
				t.Helper()
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				var turn managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", string(raw), 202, &turn)
				return turn
			}
			proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
			accepted := waitTurn(t, router, post(map[string]any{"request_id": "accept", "confirm_turn_id": proposal.ID, "text": "Confirm."}).ID, "answered")
			start()
			rootToken := waitChatToken(t, root, router, accepted.RunID)
			finish := func(id string) {
				t.Helper()
				fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
				waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
			}
			call("POST", "/checkpoint", `{"summary":"Verified the existing source facts. No action is due now.","project_disposition":"no_action"}`, rootToken, 200)
			finish(accepted.RunID)

			deadline := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			body := map[string]any{"request_id": "wake", "confirm_turn_id": accepted.ID, "project_id": project, "wake_delegation_revision": 1, "text": "Wake the owner once."}
			if consent {
				body["wake_review_until"] = deadline
			}
			wake := post(body)
			if wake.Action == nil || wake.Action.Name != "wake_project_manager" || wake.Action.Status != "completed" ||
				strings.Contains(wake.Reply, deadline) != consent {
				t.Fatalf("wrong private receipt for offline-review consent: %+v", wake)
			}
			latest := func(exclude string) (id, token string) {
				t.Helper()
				waitAction(t, func() bool {
					for _, item := range call("GET", "/runs?target=default", "", "", 200)["items"].([]any) {
						r := item.(map[string]any)
						if r["status"] == "running" && r["id"] != exclude {
							id = r["id"].(string)
							return true
						}
					}
					return false
				})
				token = waitChatToken(t, root, router, id)
				native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(id)))
				if err != nil || string(native) != "native-"+strings.ToLower(accepted.RunID) {
					t.Fatalf("old native owner was not resumed: %q %v", native, err)
				}
				return id, token
			}
			run, token := latest(accepted.RunID)
			scope := call("GET", "/context", "", token, 200)["project_delegation"].(map[string]any)
			if scope["revision"] != float64(1) || scope["original_request"] != grant || scope["review_until"] != nil {
				t.Fatalf("wake rewrote the old grant: %+v", scope)
			}
			const review = `{"summary":"The external sample has not yet arrived.","review_purpose":"sample arrival","next":"Check only whether the expected sample is now available.","after":"10m"}`
			if !consent {
				call("POST", "/checkpoint", review, token, 409)
				call("POST", "/checkpoint", `{"summary":"No new evidence.","project_disposition":"waiting","next":"Wait for the sample supplier to provide the file."}`, token, 200)
				finish(run)
				if found := call("GET", "/schedules", "", "", 200)["items"].([]any); len(found) != 0 {
					t.Fatalf("no opt-in still created a review: %+v", found)
				}
				return
			}
			expectedRuns := 3
			if recoverHandoff {
				work := call("POST", "/work", fmt.Sprintf(`{"title":"Verify the external sample","mission_id":%q}`, project), "", 201)["id"].(string)
				call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"Verified the source still has no sample."}`, work), token, 201)
				call("POST", "/checkpoint", `{"summary":"Verified the source still has no sample."}`, token, 200)
				finish(run)
				run, token = latest(run)
				ctx := call("GET", "/context", "", token, 200)
				if inputs := ctx["inputs"].([]any); len(inputs) != 1 || inputs[0].(map[string]any)["payload"].(map[string]any)["project_handoff"] != true {
					t.Fatalf("one-use permission must follow the exact handoff correction: %+v", inputs)
				}
				expectedRuns++
			}
			call("POST", "/checkpoint", review, token, 200)
			call("POST", "/checkpoint", strings.Replace(review, "sample arrival", "another purpose", 1), token, 409)
			finish(run)
			clocks := call("GET", "/schedules", "", "", 200)["items"].([]any)
			if len(clocks) != 1 {
				t.Fatalf("one consent must register at most one occurrence: %+v", clocks)
			}
			clock := clocks[0].(map[string]any)["id"].(string)
			// Move only the fixture clock. Normal execution releases and claims the input.
			if _, err := db.Exec("UPDATE schedules SET next_due_at=? WHERE id=?", time.Now().Add(-time.Second).UTC().Format("2006-01-02T15:04:05.000000000Z"), clock); err != nil {
				t.Fatal(err)
			}
			timed, timedToken := latest(run)
			call("POST", "/checkpoint", review, timedToken, 409)
			call("POST", "/checkpoint", `{"summary":"No new evidence; check complete."}`, timedToken, 200)
			finish(timed)
			if runs := call("GET", "/runs?target=default", "", "", 200)["items"].([]any); len(runs) != expectedRuns {
				t.Fatalf("expected %d runs and one due occurrence: %+v", expectedRuns, runs)
			}
		})
	}
}
