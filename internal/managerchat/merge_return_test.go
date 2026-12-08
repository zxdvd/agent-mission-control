package managerchat_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestProjectManagerReceivesItsRequestedMergeReceipt(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	start()
	call := func(method, path, body, token string, status int) map[string]any {
		return actionJSON(t, router, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Review"}`, "", 201)["id"].(string)
	work := call("POST", "/work", fmt.Sprintf(`{"title":"Read merge proof","mission_id":%q}`, project), "", 201)["id"].(string)
	parent := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","target":"review","project_id":%q,"profile":"dsh","prompt":"Follow the approved reviews"}`, project), "", 202)["id"].(string)
	token := waitChatToken(t, root, router, parent)
	observe := func(a string, at time.Time, facts string) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, err = ledger.Observe(t.Context(), tx, a, ledger.Observation{Status: "synced", ExternalUpdatedAt: at.UTC().Format(time.RFC3339Nano), Snapshot: json.RawMessage(facts)})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	outside := call("POST", "/work", `{"title":"Outside the project"}`, "", 201)["id"].(string)
	var child, schedule string
	for i, mode := range []string{"withdraw", "takeover", "deliver"} {
		a := call("POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/fixture/code/-/merge_requests/%d","work_id":%q}`, i+1, work), "", 201)["id"].(string)
		observe(a, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
		body := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q,"return_to_manager":true,"request_id":%q}`, work, a, mode)
		call("POST", "/schedules", body, "", 400)
		call("POST", "/schedules", strings.Replace(body, work, outside, 1), token, 409)
		schedule = call("POST", "/schedules", body, token, 201)["id"].(string)
		if call("POST", "/schedules", body, token, 201)["id"] != schedule {
			t.Fatal("retry created another wait")
		}
		switch mode {
		case "takeover":
			call("POST", "/runs/"+parent+"/takeover", "{}", "", 200)
		case "deliver":
			call("POST", "/checkpoint", `{"summary":"Waiting for confirmed results"}`, token, 200)
			fixtureMarker(t, root, "natural-t-"+strings.ToLower(parent))
			waitAction(t, func() bool { return call("GET", "/runs/"+parent, "", "", 200)["status"] == "finished" })
		}
		at := time.Now().UTC()
		facts := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, at.Format(time.RFC3339Nano))
		observe(a, at, facts)
		observe(a, at, facts)
		waitAction(t, func() bool {
			r, ok := call("GET", "/schedules/"+schedule, "", "", 200)["latest_run"].(map[string]any)
			if !ok || r["status"] != "finished" {
				return false
			}
			child = r["id"].(string)
			return true
		})
		if mode == "takeover" {
			call("POST", "/runs/"+parent+"/resume", "{}", "", 200)
		}
		if mode == "withdraw" {
			call("POST", "/schedules/"+schedule+"/cancel", "{}", "", 200)
		}
	}
	var successor string
	waitAction(t, func() bool {
		for _, item := range call("GET", "/runs?target=review", "", "", 200)["items"].([]any) {
			r := item.(map[string]any)
			if r["id"] != parent && r["status"] == "running" {
				successor = r["id"].(string)
				return true
			}
		}
		return false
	})
	ctx := call("GET", "/context", "", waitChatToken(t, root, router, successor), 200)
	inputs := ctx["inputs"].([]any)
	if len(inputs) != 1 {
		t.Fatalf("unexpected Manager inputs: %v", inputs)
	}
	result := inputs[0].(map[string]any)["payload"].(map[string]any)
	if result["child_run_id"] != child || result["work_id"] != work || result["parent_run_id"] != parent {
		t.Fatalf("wrong result: %v", result)
	}
	native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(successor)))
	if err != nil || string(native) != "native-"+strings.ToLower(parent) {
		t.Fatalf("resumed session %q: %v", native, err)
	}
	if got := call("GET", "/schedules/"+schedule, "", "", 200)["latest_run"].(map[string]any)["id"]; got != child {
		t.Fatalf("original Work receipt replaced: %v", got)
	}
	if queued := call("GET", "/pending?target=review&state=queued", "", "", 200)["items"].([]any); len(queued) != 0 {
		t.Fatalf("duplicate return: %v", queued)
	}
}
