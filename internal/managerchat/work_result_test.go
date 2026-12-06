package managerchat_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestGlobalManagerSettlesItsOwnWorkerHandoffOnce(t *testing.T) {
	config := managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction}
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config)
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	wire := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", wire)
	start()
	history := func() []managerchat.Turn {
		var h page
		chatRequest(t, router, "GET", "/manager/chat", "", 200, &h)
		return h.Items
	}
	stop := runningChat(t, chat)
	assign := func(id string) managerchat.Turn {
		return waitTurn(t, router, sendTurn(t, router, id, "Delegate a sample measurement and record its value on the original card when it returns.").ID, "dispatched")
	}
	valid, stale := assign("sample-a"), assign("sample-b")
	stop()
	finish := func(turn managerchat.Turn) string {
		value := platform.ID("sample")
		token := waitChatToken(t, root, router, turn.RunID)
		cp := fmt.Sprintf(`{"summary":%q,"next":"Review the measurement on this card"}`, value)
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(turn.RunID))
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/runs/"+turn.RunID, "", "", 200)["status"] == "finished"
		})
		actionJSON(t, router, "POST", "/checkpoint", cp, token, 200)
		return value
	}
	val := finish(valid)
	finish(stale)
	h := history()
	if len(h) != 4 || h[2].State != "queued" || h[3].State != "queued" {
		t.Fatalf("need one queued receipt per handled input after settlement; got %d turns", len(h))
	}
	actionJSON(t, router, "PATCH", "/work/"+stale.WorkID, `{"continuation_md":"Operator replaced the next step"}`, "", 200)
	resume := func() func() { return runningChat(t, managerchat.New(db, config)) }
	stop = resume()
	waitTurn(t, router, h[2].ID, "answered")
	waitTurn(t, router, h[3].ID, "answered")
	stop()
	resume()
	for work, want := range map[string]string{valid.WorkID: "Verified " + val, stale.WorkID: "Operator replaced the next step"} {
		if got := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)["continuation_md"]; got != want {
			t.Fatalf("Work %s got %q want %q", work, got, want)
		}
		if len(actionJSON(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any)) != 1 {
			t.Fatal("Worker repeated")
		}
	}
	raw, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	if len(history()) != 4 || strings.Count(string(raw), `"session/prompt"`) != 3 || strings.Count(string(raw), `"session/resume"`) != 2 {
		t.Fatal("lost session or repeated a prompt")
	}
}
