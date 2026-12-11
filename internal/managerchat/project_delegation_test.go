package managerchat_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestOngoingProjectOnNormalWebWake(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	}, mission.ProjectWorkGroupsMigration, mission.GroupPlanMigration)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	peer, _ := filepath.Abs("testdata/acp.py")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	const grant = "Keep the Samples checks moving across turns. First show me the scope for confirmation. Then choose useful read-only checks yourself and save findings on their cards. Ask separately before publishing."
	const hello = "What is a median?"
	const narrow = "From now on check only the second sample."
	const stop = "Stop following this project."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Samples","profile":"dsh","prompt":%q,"ongoing_project":true}}`, grant)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review this delegation."},%q:{"kind":"reply","reply":"The middle value."},%q:{"kind":"reply","project_delegation_change":"narrow","reply":"Narrow."},%q:{"kind":"reply","project_delegation_change":"stop","reply":"Stop."}}`, grant, args, hello, narrow, stop))
	runningChat(t, chat)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
	work := func(title string) string {
		return call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project), "", 201)["id"].(string)
	}
	a, b := work("First sample"), work("Second sample")
	for i, w := range []string{a, b} {
		// The external investigator delivered raw measurements before the delegation.
		call("POST", "/updates", fmt.Sprintf(`{"kind":"execution_delivered","actor":"external tester","target_type":"work","target_id":%q,"summary":%q}`, w, fmt.Sprintf("%d,%d", 3+i, 7+i)), "", 201)
	}
	other := call("POST", "/missions", `{"kind":"project","title":"Other project"}`, "", 201)["id"].(string)
	var wrong managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"different-selection","project_id":%q,"text":%q}`, other, grant), 202, &wrong)
	rejected := waitTurn(t, router, wrong.ID, "answered")
	if rejected.Action == nil || rejected.Action.Status != "rejected" || rejected.Action.ConfirmationPending {
		t.Fatalf("wrong project reached approval: %+v", rejected)
	}
	prior := call("POST", "/work", fmt.Sprintf(`{"title":"Earlier project work","mission_id":%q}`, other), "", 201)["id"].(string)
	priorCheck := call("POST", "/work", fmt.Sprintf(`{"title":"Earlier project check","parent_id":%q}`, prior), "", 201)["id"].(string)
	turn := func(key, text, project string, focus *managerchat.Reference) managerchat.Turn {
		t.Helper()
		var submitted managerchat.Turn
		body, err := json.Marshal(managerchat.Request{RequestID: key, Text: text, ProjectID: project, Focus: focus})
		if err != nil {
			t.Fatal(err)
		}
		chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &submitted)
		return waitTurn(t, router, submitted.ID, "answered")
	}
	oldWork := managerchat.Reference{Kind: "work", ID: priorCheck}
	for _, receipt := range []managerchat.Turn{
		turn("prior-work", hello, other, &oldWork),
		turn("same-project", hello, other, nil),
		turn("explicit-cross-project-reference", hello, project, &oldWork),
	} {
		if receipt.Focus == nil || *receipt.Focus != oldWork {
			t.Fatalf("the Work focus was lost on %s: %+v", receipt.RequestID, receipt.Focus)
		}
	}
	preview := turn("proposal", grant, project, nil)
	if preview.Action == nil || !preview.Action.ConfirmationPending || !strings.Contains(preview.Reply, grant) ||
		!slices.ContainsFunc(preview.Action.Refs, func(ref managerchat.ActionReference) bool { return ref.Kind == "project" && ref.ID == project }) {
		t.Fatalf("missing scoped grant preview: %+v", preview)
	}
	if preview.Focus == nil || *preview.Focus != (managerchat.Reference{Kind: "project", ID: project}) {
		t.Errorf("the new project's preview inherited the earlier Work focus: %+v", preview.Focus)
	}
	runs := func() []any { return call("GET", "/runs", "", "", 200)["items"].([]any) }
	ordinary := func(id string) {
		t.Helper()
		r := waitTurn(t, router, sendTurn(t, router, id, hello).ID, "answered")
		if r.Reply != "The middle value." {
			t.Fatal(r.Reply)
		}
	}
	call("POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","project_id":%q,"prompt":"ordinary CLI","ongoing_project":true}`, project), "", 409)
	ordinary("no-grant")
	if len(runs()) != 0 {
		t.Fatal("unconfirmed proposal executed")
	}
	var admitted managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"approve","text":"Confirm","confirm_turn_id":%q}`, preview.ID), 202, &admitted)
	accepted := waitTurn(t, router, admitted.ID, "answered")
	if accepted.RunID == "" {
		t.Fatalf("not accepted: %+v", accepted)
	}
	if run := call("GET", "/runs/"+accepted.RunID, "", "", 200); run["project_id"] != project {
		t.Fatalf("the confirmed Run belongs to the wrong project: %v", run["project_id"])
	}
	stopRuntime := start()
	token := waitChatToken(t, root, router, accepted.RunID)
	initial := call("GET", "/context", "", token, 200)["project_delegation"].(map[string]any)
	if initial["confirmed_by_web_turn"] != admitted.ID || initial["original_request"] != grant {
		t.Fatalf("first project context lost the Web confirmation or original scope: %v", initial)
	}
	prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(accepted.RunID)))
	if err != nil || !strings.Contains(string(prompt), grant) || !strings.Contains(string(prompt), "already confirmed") || !strings.Contains(string(prompt), "confirmed_by_web_turn") {
		t.Fatalf("first project prompt did not distinguish the completed scope review from the original request: %s (%v)", prompt, err)
	}
	settle := func(id string) {
		t.Helper()
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
		waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
	}
	ready := func(token, work, summary string) {
		t.Helper()
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"next":"Verify the saved sample against its original evidence","ready_work":%q}`, summary, work), token, 200)
	}
	call("POST", "/checkpoint", fmt.Sprintf(`{"summary":"wait","next":"verify delivery","ready_work":%q,"after":"1m"}`, a), token, 400)
	ready(token, a, "Found a concrete sample to verify")
	settle(accepted.RunID)
	projectStatus := func(want string) map[string]any {
		t.Helper()
		receipt := call("GET", "/manager/chat/messages/"+preview.ID, "", "", 200)
		status, ok := receipt["project_handoff"].(map[string]any)
		if !ok || status["phase"] != want {
			t.Fatalf("original delegation should show %s: %v", want, status)
		}
		return status
	}
	if status := projectStatus("waiting"); status["summary"] != "Found a concrete sample to verify" || status["waiting_on"] != "wake" {
		t.Fatalf("missing recorded handoff or pending wake: %v", status)
	}
	if len(runs()) != 1 {
		t.Fatal("checkpoint immediately launched work")
	}
	ordinary("wake")
	var next string
	waitAction(t, func() bool {
		for _, row := range runs() {
			r := row.(map[string]any)
			if r["id"] != accepted.RunID && r["status"] == "running" {
				next = r["id"].(string)
				return true
			}
		}
		return false
	})
	live := waitChatToken(t, root, router, next)
	projectStatus("running")
	question := call("POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"May the first sample be published?"}`, a), live, 201)
	call("POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"actor":%q,"question":"Another question from the operator"}`, a, next), "", 201)
	if status := projectStatus("running"); !strings.Contains(fmt.Sprint(status["question"]), question["id"].(string)) {
		t.Fatalf("the original receipt did not link the open decision: %v", status)
	}
	for _, id := range []string{accepted.RunID, next} {
		native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(id)))
		if err != nil || string(native) != "native-"+strings.ToLower(accepted.RunID) {
			t.Fatalf("changed manager session %s: %s %v", id, native, err)
		}
	}
	ctx := call("GET", "/context", "", live, 200)
	if !strings.Contains(fmt.Sprint(ctx["project_delegation"]), grant) {
		t.Fatalf("original scope missing: %v", ctx["project_delegation"])
	}
	for _, w := range []string{a, b} {
		report := call("GET", "/work/"+w, "", live, 200)["progress"].(map[string]any)["execution_report"].(map[string]any)
		if report["kind"] != "execution_delivered" {
			t.Fatalf("missing external delivery: %v", report)
		}
		total := 0
		for _, v := range strings.Split(report["summary"].(string), ",") {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatal(err)
			}
			total += n
		}
		note := call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":%q}`, w, fmt.Sprintf("Verified total %d", total)), live, 201)
		if note["run_id"] != next {
			t.Fatal("finding lost its original Manager")
		}
	}
	child := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","prompt":"Independently check the second sample","return_to_manager":true}`, b), live, 202)["id"].(string)
	childToken := waitChatToken(t, root, router, child)
	waiting := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","prompt":"Another optional check in the original scope","return_to_manager":true}`, b), live, 202)
	if waiting["id"] != child {
		t.Fatalf("expected a subsequent input beside the active child: %v", waiting)
	}
	ordinary("duplicate")
	ready(live, b, "Verified both samples; independent check remains")
	settle(next)
	if status := projectStatus("waiting"); status["waiting_on"] != "worker" || status["question"] == nil {
		t.Fatalf("worker wait and already open user decision were not shown independently: %v", status)
	}
	source := call("GET", "/manager/chat/messages/"+preview.ID, "", "", 200)
	if f, ok := source["manager_followup"].(map[string]any); !ok || f["run_id"] != next || f["work_id"] != a || !strings.Contains(fmt.Sprint(f["summary"]), "Verified total 10") {
		t.Fatalf("missing original Web result: %v", source)
	}
	change := func(text, id string) {
		t.Helper()
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":%q,"text":%q,"project_id":%q}`, id, text, project), 202, &turn)
		out := waitTurn(t, router, turn.ID, "answered")
		if out.Action == nil || !out.Action.ConfirmationPending {
			t.Fatalf("a model decision should only propose the change: %+v", out)
		}
		var confirmation managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":%q,"text":"Confirm this change","confirm_turn_id":%q}`, "confirm-"+id, turn.ID), 202, &confirmation)
		out = waitTurn(t, router, confirmation.ID, "answered")
		if out.Action == nil || out.Action.Status != "completed" {
			t.Fatalf("change failed: %+v", out)
		}
	}
	change(narrow, "narrow")
	ordinary("after-narrow")
	if later := call("GET", "/pending?target="+b+"&state=queued", "", "", 200)["items"].([]any); len(later) != 0 {
		t.Fatalf("old-version child input still queued: %v", later)
	}
	if len(runs()) != 3 {
		t.Fatalf("old ready work launched after narrowing: %v", runs())
	}
	call("POST", "/checkpoint", `{"summary":"Independent total is twelve"}`, childToken, 200)
	settle(child)
	var after string
	waitAction(t, func() bool {
		for _, row := range runs() {
			r := row.(map[string]any)
			if r["role"] == "manager" && r["status"] == "running" {
				after = r["id"].(string)
				return true
			}
		}
		return false
	})
	restricted := waitChatToken(t, root, router, after)
	resumed := call("GET", "/context", "", restricted, 200)
	grantView := resumed["project_delegation"].(map[string]any)
	if grantView["original_request"] != grant || fmt.Sprint(grantView["additional_restrictions"]) != "["+narrow+"]" || grantView["revision"] != float64(2) {
		t.Fatalf("returned under wrong scope: %v", grantView)
	}
	receipt := resumed["inputs"].([]any)[0].(map[string]any)["payload"].(map[string]any)
	if receipt["child_run_id"] != child || receipt["grant_revision"] != float64(2) {
		t.Fatalf("stale receipt: %v", receipt)
	}
	// Actual late result, still in scope, source read at consumption.
	evidence := call("GET", "/runs/"+child, "", restricted, 200)["checkpoint"].(map[string]any)["summary"]
	body, _ := json.Marshal(map[string]any{"kind": "finding", "target_type": "work", "target_id": b, "summary": evidence})
	call("POST", "/updates", string(body), restricted, 201)
	ready(restricted, b, "Await the next scoped opportunity")
	settle(after)
	stopRuntime()
	ordinary("release-before-stop")
	queued := call("GET", "/pending?target=default&state=queued", "", "", 200)["items"].([]any)
	if len(queued) != 1 {
		t.Fatalf("expected one released input before withdrawal: %v", queued)
	}
	released := queued[0].(map[string]any)["id"]
	admission := call("GET", "/manager/chat/messages/"+preview.ID, "", "", 200)
	control, ok := admission["project_delegation"].(map[string]any)
	if !ok || control["accepted_turn"] != admitted.ID || control["project_id"] != project || control["revision"] != float64(2) || control["active"] != true {
		t.Fatalf("missing live control on original acceptance: %v", admission)
	}
	click := func(key, target, selected string, revision int, want string) {
		t.Helper()
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":%q,"text":"Stop this delegation","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":%d}`, key, target, selected, revision), 202, &turn)
		out := waitTurn(t, router, turn.ID, "answered")
		if out.Action == nil || out.Action.Status != want {
			t.Fatalf("%s: %+v", key, out)
		}
	}
	var revoke managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"quoted-stop","text":%q,"reply_to_turn":%q}`, stop, admitted.ID), 202, &revoke)
	if view := waitTurn(t, router, revoke.ID, "answered"); view.Action == nil || !view.Action.ConfirmationPending {
		t.Fatal(view)
	}
	if got := call("GET", "/manager/chat/messages/"+preview.ID, "", "", 200)["project_delegation"].(map[string]any); got["active"] != true || got["revision"] != float64(2) {
		t.Fatal(got)
	}

	// A malformed native response fails before target resolution. The receipt
	// control still works without running another prompt.
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"stop","reply":"Stop"}}`, stop))
	var natural managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"malformed-stop","text":%q,"reply_to_turn":%q}`, stop, admitted.ID), 202, &natural)
	if fail := waitTurn(t, router, natural.ID, "failed"); fail.Error == nil || fail.Error.Code != "invalid_model_decision" {
		t.Fatal(fail)
	}
	wireBefore, err := os.ReadFile(filepath.Join(root, "wire"))
	if err != nil {
		t.Fatal(err)
	}
	click("wrong-project", admitted.ID, other, 2, "rejected")
	click("stale-revision", admitted.ID, project, 1, "rejected")
	click("unrelated-turn", wrong.ID, project, 2, "rejected")
	click("withdraw", admitted.ID, project, 2, "completed")
	click("withdraw", admitted.ID, project, 2, "completed")
	click("historical-receipt", admitted.ID, project, 2, "rejected")
	stopped := call("GET", "/manager/chat/messages/"+preview.ID, "", "", 200)["project_delegation"].(map[string]any)
	if stopped["active"] != false || stopped["revision"] != float64(3) {
		t.Fatal(stopped)
	}
	wireAfter, err := os.ReadFile(filepath.Join(root, "wire"))
	if err != nil || string(wireAfter) != string(wireBefore) {
		t.Fatal("a receipt click invoked ACP", err)
	}
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review."},%q:{"kind":"reply","reply":"The middle value."}}`, grant, args, hello))
	ordinary("after-stop")
	cancelled := call("GET", "/pending?target=default&state=cancelled", "", "", 200)["items"].([]any)
	found := false
	for _, row := range cancelled {
		if row.(map[string]any)["id"] == released {
			found = true
		}
	}
	if !found {
		t.Fatalf("withdrawal lost the queued input: %v", cancelled)
	}
	if len(runs()) != 4 {
		t.Fatalf("stale or duplicate execution: %v", runs())
	}
	for i, w := range []string{a, b} {
		items := call("GET", "/updates?kind=finding&target_type=work&target_id="+w, "", "", 200)["items"].([]any)
		if len(items) != i+1 {
			t.Fatalf("original Work results: %v", items)
		}
	}
	// A later grant in the same project and an ACP session switch must not
	// retarget a stale receipt click.
	newProposal := waitTurn(t, router, sendTurn(t, router, "new-proposal", grant).ID, "answered")
	var renewed managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"new-grant","text":"Confirm","confirm_turn_id":%q}`, newProposal.ID), 202, &renewed)
	waitTurn(t, router, renewed.ID, "answered")
	click("older-grant", admitted.ID, project, 1, "rejected")
	if got := call("GET", "/manager/chat/messages/"+newProposal.ID, "", "", 200)["project_delegation"].(map[string]any); got["active"] != true || got["revision"] != float64(1) {
		t.Fatal(got)
	}
	newCWD := filepath.Join(root, "another-project-dir")
	if err := os.Mkdir(newCWD, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_CWD", newCWD)
	ordinary("new-native-session")
	click("different-session", renewed.ID, project, 1, "rejected")
	if got := call("GET", "/manager/chat/messages/"+newProposal.ID, "", "", 200)["project_delegation"]; got != nil {
		t.Fatal(got)
	}

}

func withExecutionActor(db *sql.DB, router http.Handler) http.Handler {
	// Apply the same execution attribution that pmc-server adds to Work writes.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := r.Header.Get(execution.Header); token != "" {
			if run, err := execution.Resolve(r.Context(), db, token); err == nil {
				r = r.WithContext(platform.WithActor(r.Context(), run.ID))
			}
		}
		router.ServeHTTP(w, r)
	})
}

func TestProjectReviewWithoutAnotherMessage(t *testing.T) {
	for _, scenario := range []string{"new delivery", "user changes order", "user continues within scope", "unchanged", "withdraw after due", "superseded before claim", "external takeover after purpose due"} {
		t.Run(scenario, func(t *testing.T) {
			operatorInput := scenario == "user changes order" || scenario == "user continues within scope"
			purposeful := scenario == "external takeover after purpose due"
			db, chat, router := openChat(t, filepath.Join(t.TempDir(), "review.db"), managerchat.Config{GlobalACP: true, LoadFacts: managerchat.LoadFacts})
			chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
			root, start := chatWorkerFixture(t, db)
			installDelegatingDSH(t, root)
			peer, _ := filepath.Abs("testdata/acp.py")
			t.Setenv("PMC_MANAGER_DSH_BIN", peer)
			t.Setenv("PMC_MANAGER_CWD", root)
			t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
			runningChat(t, chat)
			attributed := withExecutionActor(db, router)
			call := func(method, path, body, token string, status int) map[string]any {
				return actionJSON(t, attributed, method, path, body, token, status)
			}
			project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
			work := call("POST", "/work", fmt.Sprintf(`{"title":"Sample count","mission_id":%q}`, project), "", 201)["id"].(string)
			until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
			grant := "Keep verifying sample counts across turns. You may schedule checks for new deliveries until " + until + ". Keep results on the original card."
			if purposeful {
				grant = "Keep verifying the sample counts. You may arrange one offline mailbox check before " + until + ", including when no new delivery is recorded. Keep results on the original card."
			}
			args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Samples","profile":"dsh","prompt":%q,"ongoing_project":true,"review_until":%q}}`, grant, until)
			adjustment := "Leave the second sample at its current conclusion. Check the third sample now. Keep waiting for the first as agreed, within the same read-only scope and deadline."
			mode := "reorder"
			if scenario == "user continues within scope" {
				adjustment = "The third sample and its comparison are now available. Please carry out the agreed read-only count check and record it on its existing card. If the collector has done the check, use their receipt. The other samples stay with their owners."
				mode = "instruct"
			}
			t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review."},%q:{"kind":"reply","project_delegation_change":%q,"reply":"Recorded."}}`, grant, args, adjustment, mode))
			proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
			if proposal.Action == nil || !proposal.Action.ConfirmationPending || strings.Count(proposal.Reply, until) != 2 {
				t.Fatalf("missing deadline on explicit preview: %+v", proposal)
			}
			if scenario == "new delivery" {
				// An already-saved proposal from before the expanded preview can
				// still be accepted, with its original delivery-only meaning.
				if _, err := db.Exec(`UPDATE manager_chat_domain_receipts
					SET action_json=json_remove(action_json,'$.project_review_policy') WHERE turn_id=?`, proposal.ID); err != nil {
					t.Fatal(err)
				}
			}
			var acceptance managerchat.Turn
			chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"accept","confirm_turn_id":%q,"text":"Confirm"}`, proposal.ID), 202, &acceptance)
			parent := waitTurn(t, router, acceptance.ID, "answered").RunID
			stopRuntime := start()
			token := waitChatToken(t, root, router, parent)
			originalGrantContext := call("GET", "/context", "", token, 200)["project_delegation"].(map[string]any)
			originalDeadline := originalGrantContext["review_until"]
			if scenario == "new delivery" {
				if originalGrantContext["purposeful_review"] != nil {
					t.Fatalf("old proposal silently acquired broader review permission: %v", originalGrantContext)
				}
				call("POST", "/checkpoint", `{"summary":"One review needed","review_purpose":"sample","next":"Read the sample mailbox","after":"1m"}`, token, 409)
			}
			postDelivery := func(summary string) {
				call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_delivered","actor":"sample collector","summary":%q}`, work, summary), "", 201)
			}
			if !purposeful {
				postDelivery("Baseline 17")
			}
			cp := func(after string, status int) map[string]any {
				if purposeful {
					return call("POST", "/checkpoint", fmt.Sprintf(`{"summary":"Waiting for the sample collector","review_purpose":"sample certificate","review_work":%q,"next":"Check the mailbox for the sample certificate","after":%q}`, work, after), token, status)
				}
				return call("POST", "/checkpoint", fmt.Sprintf(`{"summary":"Waiting for the sample collector","ready_work":%q,"next":"Verify the new sample count if delivered","after":%q}`, work, after), token, status)
			}
			cp("2h", 400)
			after := "1ms"
			if purposeful || operatorInput {
				after = "30m"
			}
			var b, c, previousFinding string
			if operatorInput {
				b = call("POST", "/work", fmt.Sprintf(`{"title":"Second sample","mission_id":%q}`, project), "", 201)["id"].(string)
				c = call("POST", "/work", fmt.Sprintf(`{"title":"Third sample","mission_id":%q}`, project), "", 201)["id"].(string)
				previousFinding = call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"Second sample already verified"}`, b), token, 201)["id"].(string)
			}
			armed := cp(after, 200)
			sid := armed["handoff_schedule_id"].(string)
			pending := armed["handoff_pending_id"].(string)
			if cp(after, 200)["handoff_schedule_id"] != sid {
				t.Fatal("duplicate schedule")
			}
			if operatorInput {
				settle := func(id string) {
					fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
					waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
				}
				settle(parent)
				originalGrant := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)["project_delegation"]
				originalClock := call("GET", "/schedules/"+sid, "", "", 200)
				other := call("POST", "/missions", `{"kind":"project","title":"Unrelated samples"}`, "", 201)["id"].(string)
				var wrong managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"wrong-order","reply_to_turn":%q,"project_id":%q,"text":%q}`, proposal.ID, other, adjustment), 202, &wrong)
				if failed := waitTurn(t, router, wrong.ID, "failed"); failed.Error == nil || failed.Error.Code != "project_delegation_unresolved" {
					t.Fatalf("cross-project instruction: %+v", failed)
				}
				body := fmt.Sprintf(`{"request_id":"adjust-order","reply_to_turn":%q,"project_id":%q,"text":%q}`, proposal.ID, project, adjustment)
				if scenario == "user continues within scope" {
					comment := call("POST", "/updates", fmt.Sprintf(`{"kind":"progress","target_type":"work","target_id":%q,"summary":"Collector noted that both samples arrived"}`, c), "", 201)
					var forwarded int
					if err := db.QueryRow("SELECT count(*) FROM events WHERE source_key LIKE 'project-instruction:%'").Scan(&forwarded); err != nil || forwarded != 0 || comment["target_id"] != c || len(call("GET", "/runs", "", "", 200)["items"].([]any)) != 1 {
						t.Fatalf("passive progress changed execution: %v %d %v", comment, forwarded, err)
					}
				}
				var turn managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", body, 202, &turn)
				reply := waitTurn(t, router, turn.ID, "answered")
				if reply.Action == nil || reply.Action.Status != "completed" || reply.Action.ConfirmationPending {
					t.Fatalf("adjustment did not reach original Manager: %+v", reply)
				}
				if scenario == "user continues within scope" {
					wire, err := os.ReadFile(filepath.Join(root, "wire"))
					if err != nil {
						t.Fatal(err)
					}
					var matched int
					for _, line := range strings.Split(strings.TrimSpace(string(wire)), "\n") {
						var rpc struct {
							Method string
							Params struct{ Prompt []struct{ Text string } }
						}
						if err := json.Unmarshal([]byte(line), &rpc); err != nil {
							t.Fatal(err)
						}
						if rpc.Method != "session/prompt" {
							continue
						}
						var input managerchat.ReasoningInput
						if err := json.Unmarshal([]byte(rpc.Params.Prompt[0].Text), &input); err != nil {
							t.Fatal(err)
						}
						if input.Message.Text != adjustment {
							continue
						}
						matched++
						q := input.QuotedReply
						if q == nil || q.TurnID != proposal.ID {
							t.Fatal("missing quoted proposal")
						}
						g := q.ActiveProjectGrant
						if input.Message.ProjectID == other && g != nil || input.Message.ProjectID == project &&
							(g == nil || g.Revision != 1 || g.Original != grant || g.ConfirmedByWebTurn != acceptance.ID) {
							t.Fatalf("incorrect grant on quoted proposal: %+v", g)
						}
					}
					if matched != 2 {
						t.Fatalf("expected both project lookups, got %d", matched)
					}
				}
				var duplicate managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", body, 202, &duplicate)
				if duplicate.ID != turn.ID {
					t.Fatal("duplicate adjustment")
				}
				nextManager := func(exclude string) (id, token string) {
					waitAction(t, func() bool {
						for _, item := range call("GET", "/runs", "", "", 200)["items"].([]any) {
							r := item.(map[string]any)
							if r["role"] == "manager" && r["status"] == "running" && r["id"] != exclude {
								id = r["id"].(string)
								return true
							}
						}
						return false
					})
					token = waitChatToken(t, root, router, id)
					native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(id)))
					if err != nil || string(native) != "native-"+strings.ToLower(parent) {
						t.Fatalf("wrong native: %s %v", native, err)
					}
					return
				}
				resumed, live := nextManager(parent)
				context := call("GET", "/context", "", live, 200)
				if inputs := context["inputs"].([]any); len(inputs) != 1 || inputs[0].(map[string]any)["payload"].(map[string]any)["operator_message"] != adjustment {
					t.Fatalf("no operator input: %v", context["inputs"])
				}
				g := context["project_delegation"].(map[string]any)
				if g["original_request"] != grant || g["review_until"] != originalDeadline || g["revision"] != float64(1) {
					t.Fatal(g)
				}
				child := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","prompt":"Verify the third sample","return_to_manager":true}`, c), live, 202)["id"].(string)
				call("POST", "/checkpoint", `{"summary":"Third sample submitted for verification"}`, live, 200)
				settle(resumed)
				childToken := waitChatToken(t, root, router, child)
				call("POST", "/checkpoint", `{"summary":"Measured 37 entries in the third sample"}`, childToken, 200)
				settle(child)
				returned, live := nextManager(resumed)
				summary := call("GET", "/runs/"+child, "", live, 200)["checkpoint"].(map[string]any)["summary"]
				finding := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"finding","summary":%q}`, c, summary), live, 201)
				call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"waiting","next":"Only the first sample remains. The collector must deliver the new sample count for the registered check."}`, summary), live, 200)
				settle(returned)
				source := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)
				if f, ok := source["manager_followup"].(map[string]any); !ok || f["update_id"] != finding["id"] || f["work_id"] != c {
					t.Fatalf("missing third sample on original delegation: %v", source)
				}
				var remaining int
				if err := db.QueryRow("SELECT COUNT(*) FROM updates WHERE target_id=? AND kind='finding' AND id<>?", b, previousFinding).Scan(&remaining); err != nil || remaining != 0 {
					t.Fatalf("second sample received another finding: %d %v", remaining, err)
				}
				var state string
				if err := db.QueryRow("SELECT state FROM pending_events WHERE id=?", pending).Scan(&state); err != nil || state != "parked" {
					t.Fatalf("first sample check lost: %s %v", state, err)
				}
				clock := call("GET", "/schedules/"+sid, "", "", 200)
				if clock["state"] != "active" || clock["next_due_at"] != originalClock["next_due_at"] || clock["revision"] != originalClock["revision"] || fmt.Sprint(source["project_delegation"]) != fmt.Sprint(originalGrant) {
					t.Fatalf("original schedule or grant changed: %v %v", clock, source["project_delegation"])
				}
			}
			stopRuntime()
			if purposeful || operatorInput {
				// Advance only the fixture clock. The normal tick and claim below handle A.
				if _, err := db.Exec("UPDATE schedules SET next_due_at=? WHERE id=? AND state='active'", time.Now().UTC().Add(-time.Second).Format("2006-01-02T15:04:05.000000000Z"), sid); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "unchanged" && !purposeful {
				postDelivery("Sample count 23")
			}
			fixtureMarker(t, root, "natural-t-"+strings.ToLower(parent))
			t.Setenv("PMC_RUNTIME_DISABLED", "1")
			stopTick := start()
			waitAction(t, func() bool { return call("GET", "/schedules/"+sid, "", "", 200)["state"] == "completed" })
			stopTick()
			state := "queued"
			if scenario == "unchanged" {
				state = "cancelled"
			}
			items := call("GET", "/pending?state="+state, "", "", 200)["items"].([]any)
			found := false
			for _, v := range items {
				item := v.(map[string]any)
				if item["id"] == pending && (!purposeful || item["kind"] == "manager.project_review") {
					found = true
				}
			}
			if !found {
				t.Fatalf("due input not %s: %v", state, items)
			}
			if scenario == "withdraw after due" {
				var withdrawal managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"text":"Stop","request_id":"stop","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":1}`, acceptance.ID, project), 202, &withdrawal)
				if withdrawal.Action == nil || withdrawal.Action.Status != "completed" {
					t.Fatal(withdrawal)
				}
			}
			if scenario == "superseded before claim" {
				call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_waiting","actor":"sample collector","summary":"Withdrawn pending a recount"}`, work), "", 201)
			}
			if purposeful {
				call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_started","actor":"sample collector","summary":"Collector resumed the certificate check"}`, work), "", 201)
			}
			t.Setenv("PMC_RUNTIME_DISABLED", "0")
			stopClaim := start()
			runs := func() []any { return call("GET", "/runs", "", "", 200)["items"].([]any) }
			if scenario != "new delivery" && !operatorInput {
				waitAction(t, func() bool {
					for _, v := range call("GET", "/pending?state=cancelled", "", "", 200)["items"].([]any) {
						if v.(map[string]any)["id"] == pending {
							return true
						}
					}
					return false
				})
				if len(runs()) != 1 {
					t.Fatal(runs())
				}
				if purposeful {
					stopClaim()
					// A second real tick reaches a separate harmless appointment while launch is disabled.
					barrier := call("POST", "/schedules", `{"target_kind":"manager","target":"unused","after":"1ms","prompt":"Fixture clock barrier"}`, "", 201)["id"].(string)
					t.Setenv("PMC_RUNTIME_DISABLED", "1")
					stopRepeat := start()
					waitAction(t, func() bool { return call("GET", "/schedules/"+barrier, "", "", 200)["state"] == "completed" })
					stopRepeat()
					count := 0
					for _, v := range call("GET", "/pending?state=all", "", "", 200)["items"].([]any) {
						item := v.(map[string]any)
						if item["kind"] == "manager.project_review" {
							count++
							if item["state"] != "cancelled" || item["id"] != pending {
								t.Fatalf("repeated tick resurrected the withdrawn check: %v", item)
							}
						}
					}
					if count != 1 || len(runs()) != 1 {
						t.Fatalf("repeated tick duplicated the review or started its native owner: %d %v", count, runs())
					}
				}
				return
			}
			var resumed string
			waitAction(t, func() bool {
				for _, v := range runs() {
					r := v.(map[string]any)
					if r["id"] != parent && r["status"] == "running" {
						resumed = r["id"].(string)
						return true
					}
				}
				return false
			})
			live := waitChatToken(t, root, router, resumed)
			native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(resumed)))
			if err != nil || string(native) != "native-"+strings.ToLower(parent) {
				t.Fatal("wrong native session", string(native), err)
			}
			delivery := call("GET", "/work/"+work, "", live, 200)["progress"].(map[string]any)["execution_report"].(map[string]any)["summary"]
			if delivery != "Sample count 23" {
				t.Fatal(delivery)
			}
			result := "Verified: " + delivery.(string)
			finding := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"finding","summary":%q}`, work, result), live, 201)
			call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"no_action"}`, result+". All available sample count checks are complete."), live, 200)
			fixtureMarker(t, root, "natural-t-"+strings.ToLower(resumed))
			waitAction(t, func() bool { return call("GET", "/runs/"+resumed, "", "", 200)["status"] == "finished" })
			origin := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)["manager_followup"].(map[string]any)
			wantRuns := 2
			if operatorInput {
				wantRuns = 5
			}
			if origin["work_id"] != work || origin["run_id"] != resumed || origin["summary"] != result || origin["update_id"] != finding["id"] || len(runs()) != wantRuns {
				t.Fatalf("origin receipt %v, runs %v", origin, runs())
			}
			if scenario == "new delivery" {
				for _, run := range runs() {
					r := run.(map[string]any)
					if r["role"] != "manager" {
						t.Fatalf("the project owner started a separate Worker: %v", r)
					}
					prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(r["id"].(string))))
					if err != nil {
						t.Fatal(err)
					}
					instructions := string(prompt)
					direct := strings.Index(instructions, "Carry out useful actions directly or use native subagents")
					explicitWorker := strings.Index(instructions, "When the user explicitly requests a separate PMC Worker")
					if direct < 0 || explicitWorker <= direct || !strings.Contains(instructions, "other independent authorized items") || !strings.Contains(instructions, "only the user can supply") {
						t.Fatalf("native owner prompt does not prioritize direct action over explicit Worker dispatch: %s", instructions)
					}
				}
			}
		})
	}
}
