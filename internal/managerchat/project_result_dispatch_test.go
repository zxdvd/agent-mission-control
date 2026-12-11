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

// ACP and the native processes stand in for the models. Their choices are
// scripted, but HTTP admission, result settlement, and native resumption are real.
func TestConfirmedProjectManagerContinuesAfterWorkerResultWithoutAnotherMessage(t *testing.T) {
	t.Run("saved ready work", func(t *testing.T) { checkProjectResultDispatch(t, "deferred") })
	t.Run("return with no ready handoff", func(t *testing.T) { checkProjectResultDispatch(t, "") })
	t.Run("return races independent ready work", func(t *testing.T) { checkProjectResultDispatch(t, "immediate") })
}

func checkProjectResultDispatch(t *testing.T, readyMode string) {
	savedReady := readyMode != ""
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
	const grant = "Keep the sample verification project moving across turns. Choose independent read-only checks on existing work and leave the evidence on their original cards. Show this scope for confirmation before starting."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Sample verification","profile":"dsh","prompt":%q,"ongoing_project":true}}`, grant)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Confirm the sample verification scope."}}`, grant, args))
	runningChat(t, chat)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Sample verification"}`, "", 201)["id"].(string)
	work := func(title string) string {
		return call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project), "", 201)["id"].(string)
	}
	a, b, elsewhere := work("Primary sample count"), work("Independent control checksum"), work("Collector's active measurement")
	call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_started","actor":"external collector","summary":"Taking the measurements in the original session"}`, elsewhere), "", 201)
	proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
	if proposal.Action == nil || !proposal.Action.ConfirmationPending {
		t.Fatalf("proposal did not require the original user's confirmation: %+v", proposal)
	}
	var confirmation managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"approve","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
	parent := waitTurn(t, router, confirmation.ID, "answered").RunID
	if parent == "" {
		t.Fatal("confirmation did not start the project Manager")
	}
	stopRuntime := start()
	parentToken := waitChatToken(t, root, router, parent)
	getRun := func(id string) map[string]any { return call("GET", "/runs/"+id, "", "", 200) }
	settle := func(id string) {
		t.Helper()
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
		waitAction(t, func() bool { return getRun(id)["status"] == "finished" })
	}
	dispatchBody := func(target, request, prompt string) string {
		return fmt.Sprintf(`{"target_kind":"work","target":%q,"request_id":%q,"profile":"dsh","prompt":%q}`, target, request, prompt)
	}
	update := func(target, kind, summary, token string) map[string]any {
		t.Helper()
		return call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":%q,"summary":%q}`, target, kind, summary), token, 201)
	}
	checkpoint := func(summary, token string) {
		t.Helper()
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q}`, summary), token, 200)
	}
	workerA := call("POST", "/runs", dispatchBody(a, "measure-a", "Count the primary sample without changing it"), parentToken, 202)["id"].(string)
	workerAToken := waitChatToken(t, root, router, workerA)
	const actionB = "Compare the independent control's saved checksum with the baseline."
	if savedReady {
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":"Primary count in flight; independent control can be checked next","ready_work":%q,"next":%q,"immediate":%t}`, b, actionB, readyMode == "immediate"), parentToken, 200)
	} else {
		checkpoint("Awaiting the primary count", parentToken)
	}
	if readyMode != "immediate" {
		settle(parent)
	}
	// B's baseline arrives after the Manager has yielded. No Manager input names B.
	if !savedReady {
		update(b, "fact", "The independent baseline is now available.", "")
	}

	results := func() []map[string]any {
		var receipts []map[string]any
		for _, item := range call("GET", "/pending?target=default&state=all", "", "", 200)["items"].([]any) {
			input := item.(map[string]any)
			if input["kind"] == "manager.delegation_result" {
				receipts = append(receipts, input)
			}
		}
		return receipts
	}
	const resultA = "The primary sample contains 41 records."
	first := update(a, "result", resultA, workerAToken)
	checkpoint(resultA, workerAToken)
	if got := results(); len(got) != 0 {
		t.Fatalf("a checkpoint alone woke the Manager before settlement: %v", got)
	}
	if readyMode == "immediate" {
		// Observe both terminal receipts before the next queue claim, so the
		// actual Worker return competes with B's ready continuation.
		stopRuntime()
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(parent))
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(workerA))
		stopRuntime = start()
		waitAction(t, func() bool { return getRun(workerA)["status"] == "finished" })
	} else {
		settle(workerA)
	}
	if got := results(); len(got) != 1 || got[0]["payload"].(map[string]any)["child_run_id"] != workerA {
		t.Fatalf("the first settled result did not reach the project queue: %v", got)
	}

	resume := func(previous, child, workID string) (id, token string) {
		t.Helper()
		waitAction(t, func() bool {
			for _, item := range call("GET", "/runs?target=default", "", "", 200)["items"].([]any) {
				run := item.(map[string]any)
				if run["role"] == "manager" && run["status"] == "running" {
					id = run["id"].(string)
					return id != previous
				}
			}
			return false
		})
		token = waitChatToken(t, root, router, id)
		native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(id)))
		if err != nil || string(native) != "native-"+strings.ToLower(parent) {
			t.Fatalf("receipt opened a different native Manager session: %q (%v)", native, err)
		}
		ctx := call("GET", "/context", "", token, 200)
		inputs := ctx["inputs"].([]any)
		if len(inputs) != 1 {
			t.Fatalf("resume did not consume exactly one actual return: %v", inputs)
		}
		receipt := inputs[0].(map[string]any)["payload"].(map[string]any)
		g := ctx["project_delegation"].(map[string]any)
		if receipt["child_run_id"] != child || receipt["work_id"] != workID || receipt["parent_run_id"] != previous ||
			g["original_request"] != grant || g["confirmed_by_web_turn"] != confirmation.ID || g["revision"] != float64(1) {
			t.Fatalf("resume lost the settled result or original confirmed authorization: %v %v", receipt, g)
		}
		return id, token
	}
	resumed, managerToken := resume(parent, workerA, a)
	if got := call("GET", "/runs/"+workerA, "", managerToken, 200)["checkpoint"].(map[string]any)["summary"]; got != resultA {
		t.Fatalf("the returned Manager could not read the first Work's settled result: %v", got)
	}
	prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(resumed)))
	if err != nil {
		t.Fatal(err)
	}
	const waitA = "Await the collector's signed count for this batch."
	target := b
	if savedReady && (!strings.Contains(string(prompt), b) || !strings.Contains(string(prompt), actionB)) {
		t.Fatalf("the actual native prompt lost the independent ready Work handoff: %s (%v)", prompt, err)
	}
	if !savedReady {
		listCommand := "work list --project '" + project + "' --status open"
		if !strings.Contains(string(prompt), listCommand) || strings.Contains(string(prompt), b) {
			t.Fatal("expected project-scoped discovery on actual result wake without a preselected B")
		}
		revision := call("GET", "/work/"+a, "", managerToken, 200)["revision"]
		call("PATCH", "/work/"+a, fmt.Sprintf(`{"expected_revision":%v,"continuation_md":%q}`, revision, waitA), managerToken, 200)
		target = ""
		for _, item := range call("GET", "/work?mission_id="+project+"&status=open", "", managerToken, 200)["items"].([]any) {
			card := item.(map[string]any)
			if card["latest_update"] == "The independent baseline is now available." {
				target = card["id"].(string)
				break
			}
		}
		if target != b {
			t.Fatal("the other card and its new evidence were not discoverable in the authorized project")
		}
	}
	call("POST", "/runs", dispatchBody(elsewhere, "try-takeover", "Measure the collector's active sample"), managerToken, 409)
	bBody := dispatchBody(target, "verify-b", actionB)
	workerB := call("POST", "/runs", bBody, managerToken, 202)["id"].(string)
	if got := call("POST", "/runs", bBody, managerToken, 202)["id"]; got != workerB {
		t.Fatalf("repeating the accepted dispatch created another Run: %v", got)
	}
	checkpoint("Read the settled primary count and submitted the independent control check", managerToken)
	settle(resumed)

	workerBToken := waitChatToken(t, root, router, workerB)
	const resultB = "The independent control checksum matched the saved baseline."
	second := update(b, "result", resultB, workerBToken)
	checkpoint(resultB, workerBToken)
	settle(workerB)
	returned, returnedToken := resume(resumed, workerB, b)
	if got := getRun(workerB)["checkpoint"].(map[string]any)["summary"]; got != resultB {
		t.Fatalf("the second Worker result was lost: %v", got)
	}
	verified := update(b, "finding", "Verified the Worker receipt: "+resultB, returnedToken)

	// An external executor can report ownership between admission and claim.
	// Stop the queue consumer to control that order without racing a timer.
	stopRuntime()
	taken := work("Independent sample taken over before launch")
	queued := call("POST", "/runs", dispatchBody(taken, "late-owner", "Read this sample from the saved record"), returnedToken, 202)["id"].(string)
	call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_started","actor":"external collector","summary":"Collector started the check"}`, taken), "", 201)
	start()
	waitAction(t, func() bool { return getRun(queued)["status"] == "cancelled" })
	if r := getRun(queued); r["attempt"] != float64(0) {
		t.Fatalf("the withdrawn input launched a Worker: %v", r)
	}
	const outcome = "Both checks have evidence on their original cards. No further work is ready."
	if !savedReady {
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"waiting","next":%q}`, outcome, waitA), returnedToken, 200)
	} else {
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"no_action"}`, outcome), returnedToken, 200)
	}
	settle(returned)

	for _, expected := range []struct {
		work, run string
		update    map[string]any
	}{{a, workerA, first}, {b, workerB, second}} {
		got := call("GET", "/updates?kind=result&target_type=work&target_id="+expected.work, "", "", 200)["items"].([]any)
		if len(got) != 1 || got[0].(map[string]any)["id"] != expected.update["id"] || expected.update["run_id"] != expected.run {
			t.Fatalf("original card did not retain its one attributable Worker result: %v", got)
		}
	}
	if !savedReady {
		if next := call("GET", "/work/"+a, "", "", 200)["continuation_md"]; next != waitA {
			t.Fatalf("B changed A's wait: %v", next)
		}
		if pending := call("GET", "/pending?target=default&state=queued", "", "", 200)["items"].([]any); len(pending) != 0 {
			t.Fatalf("a recorded wait woke the idle project: %v", pending)
		}
	}
	origin := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)
	if f, ok := origin["manager_followup"].(map[string]any); !ok || f["work_id"] != b || f["run_id"] != returned || f["update_id"] != verified["id"] {
		t.Fatalf("the second check was not visible from the original Web delegation: %v", origin)
	}
	if got := results(); len(got) != 2 || got[0]["state"] != "handled" || got[1]["state"] != "handled" {
		t.Fatalf("missing or duplicate result consumption: %v", got)
	}
	if got := call("GET", "/runs", "", "", 200)["items"].([]any); len(got) != 6 {
		t.Fatalf("expected three turns of the same Manager, two executed Workers and one cancelled placeholder: %v", got)
	}
}
