package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func installDelegatingDSH(t *testing.T, root string) {
	t.Helper()
	dsh := filepath.Join(root, "dsh")
	const harness = `#!/bin/sh
set -eu
native="native-$CHAT_FIXTURE_RUN"
while [ "$#" -gt 0 ]; do
  if [ "$#" -eq 1 ]; then printf '%s' "$1" > "$CHAT_FIXTURE_DIR/prompt-$CHAT_FIXTURE_RUN"; fi
  if [ "$1" = --session-id ]; then
    native="$2"; shift
    test -f "$CHAT_FIXTURE_DIR/$native"
  fi
  shift
done
touch "$CHAT_FIXTURE_DIR/$native"
printf '%s' "$native" > "$CHAT_FIXTURE_DIR/session-$CHAT_FIXTURE_RUN"
printf '%s' "$PMC_EXECUTION_CONTEXT" > "$CHAT_FIXTURE_DIR/token-$CHAT_FIXTURE_RUN"
printf '{"type":"session","sessionId":"%s"}\n' "$native"
printf '{"type":"final","sessionId":"%s","reason":{"kind":"completed"}}\n' "$native"
`
	if err := os.WriteFile(dsh, []byte(harness), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_DSH_BIN", dsh)
}

// The fake native harness persists just its session identity. Only the resumed
// Manager can read the result reference and decide what to record on the Work.
func TestProjectManagerReceivesOnlyItsSettledDelegation(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{GlobalACP: true, LoadFacts: managerchat.LoadFacts})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	start()
	// Match pmc-server's execution attribution for Work updates.
	attributed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := r.Header.Get(execution.Header); token != "" {
			if run, err := execution.Resolve(r.Context(), db, token); err == nil {
				r = r.WithContext(platform.WithActor(r.Context(), run.ID))
			}
		}
		router.ServeHTTP(w, r)
	})
	call := func(method, path, body, token string, status int) map[string]any {
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Measurements"}`, "", 201)["id"].(string)
	work := call("POST", "/work", `{"title":"Measure sample"}`, "", 201)["id"].(string)
	oldFinding := call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"Baseline sample was recorded"}`, work), "", 201)
	dispatch := func(target, prompt string) string {
		return fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","prompt":%q}`, target, prompt)
	}
	old := call("POST", "/runs", dispatch(work, "Earlier assignment"), "", 202)["id"].(string)
	oldToken := waitChatToken(t, root, router, old)
	const assignment = "Keep the sample measurement module moving in Measurements. Choose independent checks from existing work, then use the results to decide what to do next. Read-only checks and PMC notes only. The existing Measure sample card belongs to Measurements; record that association if missing."
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(root, "wire")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", wire)
	// Script the model choice; separately check the actual routing contract sent to ACP.
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","target":"audit","project_id":"Measurements","prompt":%q}}`, assignment)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","reply":"Coordinate the checks","operation_name":"create_run","operation_args":%q}}`, assignment, args))
	runningChat(t, chat)
	turn := waitTurn(t, router, sendTurn(t, router, "module-review", assignment).ID, "answered")
	parent := turn.RunID
	if parent == "" || turn.Action == nil || turn.Action.Status != "completed" || call("GET", "/runs/"+parent, "", "", 200)["prompt"] != assignment {
		t.Fatalf("missing scoped Manager dispatch: %+v", turn)
	}
	policy, err := os.ReadFile(wire + ".instructions")
	if err != nil || !strings.Contains(string(policy), "who chooses the next work after results arrive") || !strings.Contains(string(policy), "--return-to-manager") {
		t.Fatalf("ACP routing instructions do not distinguish ongoing ownership from a bounded Worker assignment: %v", err)
	}
	parentToken := waitChatToken(t, root, router, parent)
	body := strings.TrimSuffix(dispatch(work, "Measure once"), "}") + `,"return_to_manager":true,"request_id":"measure-once"}`
	call("POST", "/runs", body, "", 400)
	call("POST", "/runs", body, oldToken, 409)
	call("POST", "/runs", body, parentToken, 409) // An unowned Work cannot return to this project.
	other := call("POST", "/missions", `{"kind":"project","title":"Calibration"}`, "", 201)["id"].(string)
	foreign := call("POST", "/work", fmt.Sprintf(`{"title":"Outside this project","mission_id":%q}`, other), "", 201)["id"].(string)
	call("POST", "/runs", strings.Replace(body, work, foreign, 1), parentToken, 409)
	original := call("GET", "/work/"+work, "", parentToken, 200)
	if original["mission_id"] != "" || original["parent_id"] != "" {
		t.Fatalf("expected an unowned original Work: %v", original)
	}
	link := fmt.Sprintf(`{"mission_id":%q,"expected_revision":%v}`, project, original["revision"])
	linked := call("PATCH", "/work/"+work, link, parentToken, 200)
	if linked["id"] != work || linked["mission_id"] != project {
		t.Fatalf("wrong project link: %v", linked)
	}
	call("PATCH", "/work/"+work, link, parentToken, 409)
	if got := call("POST", "/runs", body, parentToken, 202)["id"]; got != old {
		t.Fatalf("expected active Run receipt, got %v", got)
	}
	call("POST", "/runs", body, parentToken, 202)
	settle := func(id, token, summary string) {
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q}`, summary), token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
		waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
	}
	settle(parent, parentToken, "Delegated the measurement")
	message := func() map[string]any { return call("GET", "/manager/chat/messages/"+turn.ID, "", "", 200) }
	if waiting := message(); waiting["run_summary"] != "Delegated the measurement" || waiting["manager_followup"] != nil {
		t.Fatalf("expected the original receipt while waiting for its return: %v", waiting)
	}
	settle(old, oldToken, "Earlier observation")
	runs := func(target string) []any { return call("GET", "/runs?target="+target, "", "", 200)["items"].([]any) }
	var child string
	waitAction(t, func() bool {
		for _, item := range runs(work) {
			r := item.(map[string]any)
			if r["id"] != old && r["status"] == "running" {
				child = r["id"].(string)
				return true
			}
		}
		return false
	})
	childToken := waitChatToken(t, root, router, child)
	childInputs := call("GET", "/context", "", childToken, 200)["inputs"].([]any)
	if len(childInputs) != 1 {
		t.Fatalf("delegated inputs: %v", childInputs)
	}
	delegatedID := childInputs[0].(map[string]any)["id"]
	value := platform.ID("measurement")
	call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q}`, value), childToken, 200)
	pending := func() []any { return call("GET", "/pending?target=audit&state=all", "", "", 200)["items"].([]any) }
	if len(pending()) != 1 {
		t.Fatal("old Run or unsettled checkpoint woke the Manager")
	}
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(child))
	var successor string
	waitAction(t, func() bool {
		for _, item := range runs("audit") {
			r := item.(map[string]any)
			if r["id"] != parent && r["status"] == "running" {
				successor = r["id"].(string)
				return true
			}
		}
		return false
	})
	managerToken := waitChatToken(t, root, router, successor)
	ctx := call("GET", "/context", "", managerToken, 200)
	inputs := ctx["inputs"].([]any)
	if len(inputs) != 1 {
		t.Fatalf("resumed inputs: %v", inputs)
	}
	receipt := inputs[0].(map[string]any)["payload"].(map[string]any)
	if receipt["delegated_input_id"] != delegatedID || receipt["child_run_id"] != child || receipt["work_id"] != work || receipt["parent_run_id"] != parent || ctx["project"].(map[string]any)["id"] != project {
		t.Fatalf("wrong result reference: %v", receipt)
	}
	native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(successor)))
	if err != nil || string(native) != "native-"+strings.ToLower(parent) {
		t.Fatalf("resumed session %s: %v", native, err)
	}
	prompt, err := os.ReadFile(filepath.Join(root, "prompt-"+strings.ToLower(successor)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "Lead the checkpoint summary and any finding or result you record with the verified outcome and the scope checked.") {
		t.Fatal("the resumed Manager was not told to lead the saved receipt with the verified result")
	}
	result := call("GET", "/runs/"+receipt["child_run_id"].(string), "", managerToken, 200)["checkpoint"].(map[string]any)["summary"].(string)
	next, _ := json.Marshal(map[string]string{"kind": "progress", "target_type": "work", "target_id": receipt["work_id"].(string), "summary": "Verify " + result})
	note := call("POST", "/updates", string(next), managerToken, 201)
	if note["target_id"] != work || note["summary"] != "Verify "+value {
		t.Fatalf("wrong next step: %v", note)
	}
	notes := call("GET", "/updates?target_type=work&target_id="+work+"&kind=progress", "", "", 200)["items"].([]any)
	if len(notes) != 1 || notes[0].(map[string]any)["id"] != note["id"] {
		t.Fatalf("saved next step: %v", notes)
	}
	findings := call("GET", "/updates?target_type=work&target_id="+work+"&kind=finding", "", managerToken, 200)["items"].([]any)
	if len(findings) != 1 || findings[0].(map[string]any)["id"] != oldFinding["id"] {
		t.Fatalf("original Work history changed: %v", findings)
	}
	const conclusion = "The current sample returned 14 passing checks versus 11 on the baseline, within the same local scope."
	finding := conclusion + "\n\n" + strings.Repeat("Reviewed the saved comparison with the same fixture and inputs. ", 6)
	proved := call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":%q}`, work, finding), managerToken, 201)
	if proved["run_id"] != successor {
		t.Fatalf("finding was not attributed to the resumed Manager: %v", proved)
	}
	settle(successor, managerToken, "Recorded the next step")
	handled := call("GET", "/pending?target=audit&state=handled", "", "", 200)["items"].([]any)
	if len(handled) != 2 || len(pending()) != 2 || len(runs(work)) != 2 || len(runs("audit")) != 2 {
		t.Fatal("unexpected repeat dispatch or return")
	}
	// Another request in this project and native session is not part of this return.
	session := call("GET", "/runs/"+successor, "", "", 200)["session_id"].(string)
	unrelated := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","target":"audit","project_id":%q,"session_id":%q,"prompt":"A separate request"}`, project, session), "", 202)["id"].(string)
	unrelatedToken := waitChatToken(t, root, router, unrelated)
	call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"A separate finding on the same card"}`, work), unrelatedToken, 201)
	otherWork := call("POST", "/work", fmt.Sprintf(`{"title":"Separate measurement","mission_id":%q}`, project), "", 201)["id"].(string)
	call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"Result from the separate request"}`, otherWork), unrelatedToken, 201)
	settle(unrelated, unrelatedToken, "Handled a separate request")
	verify := func(item map[string]any) {
		t.Helper()
		followup, _ := item["manager_followup"].(map[string]any)
		if item["run_id"] != parent || item["run_summary"] != "Delegated the measurement" || followup["run_id"] != successor ||
			followup["work_id"] != work || followup["update_id"] != proved["id"] || !strings.HasPrefix(fmt.Sprint(followup["summary"]), conclusion) {
			t.Fatalf("expected the completed return on the original receipt: %v", item)
		}
		refs, _ := item["reply_refs"].([]any)
		if len(refs) != 1 || refs[0].(map[string]any)["id"] != work {
			t.Fatalf("expected only the attributable Work result, got %v", refs)
		}
	}
	verify(message())
	for _, item := range call("GET", "/manager/chat", "", "", 200)["items"].([]any) {
		if item := item.(map[string]any); item["id"] == turn.ID {
			verify(item)
			return
		}
	}
	t.Fatal("original receipt missing from conversation history")
}

func TestProjectManagerReceivesConfirmedWorkerFailureOnce(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	// Let two observers read the same confirmed exit before either can record it.
	hc := filepath.Join(root, "hc-failure")
	const observer = `#!/bin/sh
if [ "$1" = get ] && [ -f "$CHAT_FIXTURE_DIR/failed-$3" ]; then
  touch "$CHAT_FIXTURE_DIR/observed-$$"
  while [ ! -f "$CHAT_FIXTURE_DIR/release" ]; do sleep 0.05; done
  printf '{"address":"%s","state":"finished","exit_code":17,"reason":"untrusted terminal text"}\n' "$3"
  exit 0
fi
exec "$CHAT_FIXTURE_DIR/hc" "$@"
`
	if err := os.WriteFile(hc, []byte(observer), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_HC_BIN", hc)
	start()
	call := func(method, path, body, token string, status int) map[string]any {
		return actionJSON(t, router, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Audit"}`, "", 201)["id"].(string)
	work := call("POST", "/work", fmt.Sprintf(`{"title":"Check samples","mission_id":%q}`, project), "", 201)["id"].(string)
	parent := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","target":"audit","project_id":%q,"profile":"dsh","prompt":"Delegate the sample check"}`, project), "", 202)["id"].(string)
	parentToken := waitChatToken(t, root, router, parent)
	child := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"codex","prompt":"Check the samples","return_to_manager":true}`, work), parentToken, 202)["id"].(string)
	childToken := waitChatToken(t, root, router, child)
	input := call("GET", "/context", "", childToken, 200)["inputs"].([]any)[0].(map[string]any)["id"]
	status := func(id string) map[string]any { return call("GET", "/runs/"+id, "", "", 200) }
	call("POST", "/checkpoint", `{"summary":"Delegated the sample check"}`, parentToken, 200)
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(parent))
	waitAction(t, func() bool { return status(parent)["status"] == "finished" })
	fixtureMarker(t, root, "unknown-t-"+strings.ToLower(child))
	waitAction(t, func() bool { return status(child)["status"] == "unknown" })
	pending := func() []any { return call("GET", "/pending?target=audit&state=all", "", "", 200)["items"].([]any) }
	if len(pending()) != 1 {
		t.Fatal("unconfirmed exit woke the Manager")
	}
	fixtureMarker(t, root, "failed-t-"+strings.ToLower(child))
	observed := func() int {
		names, err := filepath.Glob(filepath.Join(root, "observed-*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(names)
	}
	waitAction(t, func() bool { return observed() == 1 })
	start()
	waitAction(t, func() bool { return observed() >= 2 })
	fixtureMarker(t, root, "release")
	waitAction(t, func() bool { return status(child)["status"] == "failed" })
	if got := len(pending()); got != 2 {
		t.Fatalf("after confirmed exit, got %d Manager inputs including the original, want 2", got)
	}
	var resumed string
	waitAction(t, func() bool {
		for _, item := range call("GET", "/runs?target=audit", "", "", 200)["items"].([]any) {
			r := item.(map[string]any)
			if r["status"] == "running" && r["id"] != parent {
				resumed = r["id"].(string)
				return true
			}
		}
		return false
	})
	token := waitChatToken(t, root, router, resumed)
	ctx := call("GET", "/context", "", token, 200)
	inputs := ctx["inputs"].([]any)
	if len(inputs) != 1 || ctx["run"].(map[string]any)["session_id"] != status(parent)["session_id"] {
		t.Fatalf("wrong resumed Manager: %v", ctx["run"])
	}
	receipt := inputs[0].(map[string]any)["payload"].(map[string]any)
	failed := status(child)
	if receipt["delegated_input_id"] != input || receipt["child_run_id"] != child || receipt["child_attempt"] != failed["attempt"] || receipt["work_id"] != work || receipt["parent_run_id"] != parent {
		t.Fatalf("wrong failure reference: %v", receipt)
	}
	failure := receipt["failure"].(map[string]any)
	if failure["needs_review"] != true || failure["ended_at"] != failed["ended_at"] || failure["reason"] != failed["error"] || !strings.Contains(failed["error"].(string), "(exit 17)") {
		t.Fatalf("missing recorded failure facts: %v", failure)
	}
	envelope, _ := json.Marshal(ctx)
	if strings.Contains(string(envelope), "untrusted terminal text") {
		t.Fatal("raw terminal text reached Manager context")
	}
	note := call("POST", "/updates", fmt.Sprintf(`{"kind":"progress","target_type":"work","target_id":%q,"summary":"Inspect one saved sample before expanding the check"}`, receipt["work_id"]), token, 201)
	notes := call("GET", "/updates?target_type=work&target_id="+work+"&kind=progress", "", "", 200)["items"].([]any)
	if len(notes) != 1 || notes[0].(map[string]any)["id"] != note["id"] {
		t.Fatalf("missing narrower next step on original Work: %v", notes)
	}
	failed = status(child)
	if failed["status"] != "failed" || failed["needs_review"] != true || failed["ended_at"] == "" || len(call("GET", "/runs?target="+work, "", "", 200)["items"].([]any)) != 1 || len(pending()) != 2 {
		t.Fatalf("unexpected retry, reconciliation or repeated delivery: %v", failed)
	}
}
