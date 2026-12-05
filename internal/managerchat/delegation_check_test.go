package managerchat_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOneShotDelegationCheckUsesOnlyStillMissingReceipts(t *testing.T) {
	for _, tc := range []struct {
		name           string
		all, beforeDue bool
	}{{"all returned before timer due", true, true}, {"all returned after timer queued", true, false}, {"one still missing at claim", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			db, router := actionFixture(t)
			root, start := chatWorkerFixture(t, db)
			installDelegatingDSH(t, root)
			hc := filepath.Join(root, "hc-exit")
			const terminal = `#!/bin/sh
if [ "$1" = get ] && [ -f "$CHAT_FIXTURE_DIR/fail-$3" ]; then
  printf '{"address":"%s","state":"finished","exit_code":17}\n' "$3"
else
  exec "$CHAT_FIXTURE_DIR/hc" "$@"
fi
`
			if err := os.WriteFile(hc, []byte(terminal), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PMC_HC_BIN", hc)
			t.Setenv("PMC_MANAGER_SLOTS", "1")
			start()
			call := func(method, path, body, token string, status int) map[string]any {
				return actionJSON(t, router, method, path, body, token, status)
			}
			project := call("POST", "/missions", `{"kind":"project","title":"Measurements"}`, "", 201)["id"].(string)
			parent := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","target":"audit","project_id":%q,"independent":true,"profile":"dsh","prompt":"Delegate two checks"}`, project), "", 202)["id"].(string)
			token := waitChatToken(t, root, router, parent)
			type assignment struct{ work, run, token, input string }
			delegate := func(name string) assignment {
				w := call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, name, project), "", 201)["id"].(string)
				r := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"codex","prompt":"Check the sample","return_to_manager":true}`, w), token, 202)["id"].(string)
				wt := waitChatToken(t, root, router, r)
				input := call("GET", "/context", "", wt, 200)["inputs"].([]any)[0].(map[string]any)["id"].(string)
				return assignment{w, r, wt, input}
			}
			a, b := delegate("Sample A"), delegate("Sample B")
			cp := call("POST", "/checkpoint", `{"summary":"Delegated both samples","after":"1ms","check_delegations":true}`, token, 200)
			schedule := cp["handoff_schedule_id"]
			checkState := func() string {
				for _, i := range call("GET", "/pending?target=audit&state=all", "", "", 200)["items"].([]any) {
					p := i.(map[string]any)
					if p["schedule_id"] == schedule {
						return p["state"].(string)
					}
				}
				return ""
			}
			finish := func(id string) {
				fixtureMarker(t, root, "natural-t-"+strings.ToLower(id))
				waitAction(t, func() bool { return call("GET", "/runs/"+id, "", "", 200)["status"] == "finished" })
			}
			// The original Manager must settle before its checkpoint schedule can fire.
			// Occupy its slot to place result arrivals between enqueue and claim.
			holder := call("POST", "/runs", `{"target_kind":"manager","target":"capacity","profile":"dsh","prompt":"Hold the Manager slot"}`, "", 202)["id"].(string)
			if !tc.beforeDue {
				finish(parent)
				waitAction(t, func() bool { return checkState() == "queued" })
			}
			call("POST", "/checkpoint", `{"summary":"Sample A measured"}`, a.token, 200)
			finish(a.run)
			if tc.all {
				fixtureMarker(t, root, "fail-t-"+strings.ToLower(b.run))
				waitAction(t, func() bool { return call("GET", "/runs/"+b.run, "", "", 200)["status"] == "failed" })
			}
			if tc.beforeDue {
				finish(parent)
			}
			holderToken := waitChatToken(t, root, router, holder)
			if tc.beforeDue {
				waitAction(t, func() bool { return call("GET", "/schedules/"+schedule.(string), "", "", 200)["state"] == "completed" })
				if state := checkState(); state != "handled" {
					t.Fatalf("all receipts existed when the timer fired; check state = %s", state)
				}
			}
			call("POST", "/checkpoint", `{"summary":"Capacity released"}`, holderToken, 200)
			finish(holder)
			managerRuns := func() []any { return call("GET", "/runs?target=audit", "", "", 200)["items"].([]any) }
			nextManager := func() (string, string, map[string]any) {
				var id string
				waitAction(t, func() bool {
					for _, item := range managerRuns() {
						r := item.(map[string]any)
						if r["status"] == "running" {
							id = r["id"].(string)
							return true
						}
					}
					return false
				})
				mt := waitChatToken(t, root, router, id)
				ctx := call("GET", "/context", "", mt, 200)
				native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(id)))
				if err != nil || string(native) != "native-"+strings.ToLower(parent) || ctx["project"].(map[string]any)["id"] != project {
					t.Fatalf("wrong destination: %s, %v", native, err)
				}
				return id, mt, ctx
			}
			results := 1
			if tc.all {
				results = 2
			}
			for i := 0; i < results; i++ {
				id, mt, ctx := nextManager()
				in := ctx["inputs"].([]any)
				if len(in) != 1 || in[0].(map[string]any)["kind"] != "manager.delegation_result" {
					t.Fatalf("normal receipt should have priority: %v", in)
				}
				call("POST", "/checkpoint", `{"summary":"Reviewed the result"}`, mt, 200)
				finish(id)
			}
			if !tc.all {
				id, mt, ctx := nextManager()
				prompt := ctx["run"].(map[string]any)["prompt"].(string)
				if !strings.Contains(prompt, b.work) || !strings.Contains(prompt, b.input) || strings.Contains(prompt, a.work) || strings.Contains(prompt, a.input) {
					t.Fatalf("incorrect missing input list: %s", prompt)
				}
				call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"Repeat the sample check"}`, b.work), mt, 409)
				call("POST", "/schedules", `{"target_kind":"manager","target":"audit","prompt":"Poll again","every":"1m"}`, mt, 409)
				call("POST", "/checkpoint", `{"summary":"Still waiting","after":"1ms","next":"Poll again"}`, mt, 409)
				call("POST", "/checkpoint", `{"summary":"Still waiting for Sample B"}`, mt, 200)
				finish(id)
			}
			waitAction(t, func() bool { return checkState() == "handled" })
			if len(managerRuns()) != 3 || len(call("GET", "/schedules", "", "", 200)["items"].([]any)) != 1 {
				t.Fatal("extra Manager launch or timer")
			}
			for _, w := range []string{a.work, b.work} {
				if len(call("GET", "/runs?target="+w, "", "", 200)["items"].([]any)) != 1 {
					t.Fatal("Worker was dispatched again")
				}
			}
		})
	}
}
