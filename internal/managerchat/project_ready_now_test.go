package managerchat_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestProjectOwnerCanContinueReadyWorkWithoutAnotherMessage(t *testing.T) {
	for _, mode := range []string{"immediate", "deferred", "replaced", "failed", "taken over", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
				GlobalACP: true, LoadFacts: managerchat.LoadFacts, ResolveFocus: managerchat.ResolveFocus,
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
			t.Setenv("ACP_TEST_LOG", filepath.Join(root, "acp-wire"))
			attributed := withExecutionActor(db, router)
			call := func(method, path, body, token string, status int) map[string]any {
				t.Helper()
				return actionJSON(t, attributed, method, path, body, token, status)
			}
			work := func(project, title string) string {
				t.Helper()
				return call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project), "", 201)["id"].(string)
			}
			project := call("POST", "/missions", `{"kind":"project","title":"Meter checks"}`, "", 201)["id"].(string)
			a, b := work(project, "Supplier certificate"), work(project, "Saved meter readings")
			wait := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"acceptance","verdict":"pending","summary":"The supplier still owes the certificate"}`, a), "", 201)["id"].(string)
			input := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"fact","summary":"Meter readings: 8 and 15"}`, b), "", 201)["id"].(string)
			const grant = "Keep meter checks moving on the original cards. Check saved evidence and record read-only results in PMC."
			args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":%q,"profile":"dsh","prompt":%q,"ongoing_project":true}}`, project, grant)
			t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope."}}`, grant, args))
			runningChat(t, chat)
			proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
			var confirmation managerchat.Turn
			chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"accept","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
			owner := waitTurn(t, router, confirmation.ID, "answered").RunID
			stop := start()
			defer func() { stop() }()
			live := waitChatToken(t, root, router, owner)
			initial := call("GET", "/context", "", live, 200)["inputs"].([]any)[0].(map[string]any)["id"]
			checkpoint := func(work string, immediate bool) string {
				return fmt.Sprintf(`{"summary":"A is waiting on its supplier; B has independent saved readings.","next":"Verify the sum of the saved readings on the original Work.","ready_work":%q,"immediate":%t}`, work, immediate)
			}
			runs := func() []any { return call("GET", "/runs", "", "", 200)["items"].([]any) }
			settle := func(run, fixture, status string) {
				t.Helper()
				fixtureMarker(t, root, fixture+"-t-"+strings.ToLower(run))
				waitAction(t, func() bool { return call("GET", "/runs/"+run, "", "", 200)["status"] == status })
			}
			armed := call("POST", "/checkpoint", checkpoint(b, mode != "deferred"), live, 200)
			pending := armed["handoff_pending_id"]
			if pending == nil || armed["handoff_schedule_id"] != nil || len(runs()) != 1 {
				t.Fatalf("expected one handoff and no clock or new Run before settlement: %v", armed)
			}
			if replay := call("POST", "/checkpoint", checkpoint(b, mode != "deferred"), live, 200); replay["handoff_pending_id"] != pending {
				t.Fatalf("checkpoint replay replaced its saved input: %v", replay)
			}
			const changed = "Calculate the sum from the stored meter readings."
			if mode == "immediate" {
				updated := strings.Replace(checkpoint(b, true), "Verify the sum of the saved readings on the original Work.", changed, 1)
				if replaced := call("POST", "/checkpoint", strings.TrimSuffix(updated, "}")+`,"replace":true}`, live, 200); replaced["handoff_pending_id"] != pending {
					t.Fatalf("revising the instruction changed the handoff identity: %v", replaced)
				}
			}
			if mode == "replaced" {
				call("POST", "/checkpoint", `{"summary":"The supplier confirmed no new evidence.","project_disposition":"waiting","next":"Wait for the supplier certificate.","replace":true}`, live, 200)
			}
			if mode == "taken over" {
				call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_started","actor":"collector","summary":"The collector is working on the saved readings."}`, b), "", 201)
			}
			if mode == "stopped" {
				var stop managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"stop","text":"Stop this delegation","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":1}`, confirmation.ID, project), 202, &stop)
				if turn := waitTurn(t, router, stop.ID, "answered"); turn.Action == nil || turn.Action.Status != "completed" {
					t.Fatalf("original Web control did not stop its delegation: %+v", turn)
				}
			}
			if mode == "immediate" {
				// Capture an earlier authorized claim for B waiting behind a real
				// owner input. Stop launching so the assertion observes settlement
				// rather than a later claim's invalidation.
				stop()
				if _, err := db.Exec(`INSERT INTO events (id,source_key,kind,payload,observed_at)
					SELECT 'E_previous_ready','project-ready:previous-cause',e.kind,json_set(e.payload,'$.ready_from_input','P_previous_cause'),e.observed_at
					FROM events e JOIN pending_events p ON p.event_id=e.id WHERE p.id=?`, pending); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`INSERT INTO pending_events (id,event_id,scope,target_kind,target,role,session_id,project_id,state,created_at,updated_at)
					SELECT 'P_previous_ready','E_previous_ready',scope,target_kind,target,role,session_id,project_id,'queued',created_at,updated_at
					FROM pending_events WHERE id=?`, pending); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PMC_RUNTIME_DISABLED", "1")
				stop = start()
				settle(owner, "natural", "finished")
				if queued := call("GET", "/pending?state=queued", "", "", 200)["items"].([]any); len(queued) != 1 || queued[0].(map[string]any)["id"] != pending {
					t.Fatalf("settlement left two runnable handoffs for the same Work: %v", queued)
				}
				stop()
				t.Setenv("PMC_RUNTIME_DISABLED", "0")
				stop = start()
			} else if mode == "failed" {
				settle(owner, "fail", "failed")
			} else {
				settle(owner, "natural", "finished")
			}
			if mode != "immediate" {
				waitAction(t, func() bool {
					return len(call("GET", "/pending?state=queued", "", "", 200)["items"].([]any)) == 0
				})
				if len(runs()) != 1 {
					t.Fatalf("an invalid or deferred handoff launched another Run: %v", runs())
				}
				if want, ok := map[string]string{"deferred": "wake", "replaced": "condition"}[mode]; ok {
					status := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)["project_handoff"].(map[string]any)
					if status["waiting_on"] != want {
						t.Fatalf("the original receipt lost its wait: %v", status)
					}
				}
				return
			}
			var resumed string
			waitAction(t, func() bool {
				for _, value := range runs() {
					if run := value.(map[string]any); run["id"] != owner && run["status"] == "running" && run["role"] == "manager" {
						resumed = run["id"].(string)
						return true
					}
				}
				return false
			})
			live = waitChatToken(t, root, router, resumed)
			native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(resumed)))
			if err != nil || string(native) != "native-"+strings.ToLower(owner) {
				t.Fatalf("ready Work started outside the original native session: %q (%v)", native, err)
			}
			prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(resumed)))
			if err != nil || !strings.Contains(string(prompt), changed) || strings.Contains(string(prompt), "Verify the sum of the saved readings on the original Work.") {
				t.Fatalf("native resume received an obsolete instruction: %q (%v)", prompt, err)
			}
			facts := call("GET", "/context", "", live, 200)
			inputs := facts["inputs"].([]any)
			if len(inputs) != 1 || inputs[0].(map[string]any)["id"] != pending || inputs[0].(map[string]any)["id"] == initial ||
				facts["project_delegation"].(map[string]any)["confirmed_by_web_turn"] != confirmation.ID {
				t.Fatalf("ready Work lost its original authorization or replayed the original input: %v", facts)
			}
			source := call("GET", "/updates/"+input, "", live, 200)
			var x, y int
			if _, err := fmt.Sscanf(source["summary"].(string), "Meter readings: %d and %d", &x, &y); err != nil {
				t.Fatal(err)
			}
			result := fmt.Sprintf("Verified meter total: %d", x+y)
			id := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"result","summary":%q,"evidence_refs":[%q]}`, b, result, input), live, 201)["id"].(string)
			call("POST", "/checkpoint", checkpoint(b, true), live, 409)
			call("POST", "/checkpoint", checkpoint(work(project, "Another Work"), true), live, 409)
			call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"waiting","next":"Wait for the supplier certificate."}`, result), live, 200)
			settle(resumed, "natural", "finished")
			if evidence := call("GET", "/updates/"+id, "", "", 200); evidence["summary"] != "Verified meter total: 23" || evidence["target_id"] != b || evidence["run_id"] != resumed {
				t.Fatalf("the resumed owner did not leave the result on B: %v", evidence)
			}
			if v := call("GET", "/verifications/"+wait, "", "", 200); v["verdict"] != "pending" || len(runs()) != 2 {
				t.Fatalf("continuation changed the independent wait or created another Run: %v %v", v, runs())
			}
		})
	}
}
