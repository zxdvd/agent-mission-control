package managerchat_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// The fake native harness persists just its session identity. Only the resumed
// Manager can read the result reference and decide what to record on the Work.
func TestProjectManagerReceivesOnlyItsSettledDelegation(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	dsh := filepath.Join(root, "dsh")
	const harness = `#!/bin/sh
set -eu
native="native-$CHAT_FIXTURE_RUN"
while [ "$#" -gt 0 ]; do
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
	start()
	call := func(method, path, body, token string, status int) map[string]any {
		return actionJSON(t, router, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Measurements"}`, "", 201)["id"].(string)
	work := call("POST", "/work", fmt.Sprintf(`{"title":"Measure sample","mission_id":%q}`, project), "", 201)["id"].(string)
	dispatch := func(target, prompt string) string {
		return fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","prompt":%q}`, target, prompt)
	}
	old := call("POST", "/runs", dispatch(work, "Earlier assignment"), "", 202)["id"].(string)
	oldToken := waitChatToken(t, root, router, old)
	parent := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","target":"audit","project_id":%q,"profile":"dsh","prompt":"Delegate a measurement"}`, project), "", 202)["id"].(string)
	parentToken := waitChatToken(t, root, router, parent)
	body := strings.TrimSuffix(dispatch(work, "Measure once"), "}") + `,"return_to_manager":true,"request_id":"measure-once"}`
	call("POST", "/runs", body, "", 400)
	call("POST", "/runs", body, oldToken, 409)
	foreign := call("POST", "/work", `{"title":"Outside this project"}`, "", 201)["id"].(string)
	call("POST", "/runs", strings.Replace(body, work, foreign, 1), parentToken, 409)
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
	settle(successor, managerToken, "Recorded the next step")
	if len(pending()) != 2 || len(runs(work)) != 2 || len(runs("audit")) != 2 {
		t.Fatal("unexpected repeat dispatch or return")
	}
}
