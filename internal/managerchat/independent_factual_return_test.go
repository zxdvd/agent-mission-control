package managerchat_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestIndependentWebWorkersReturnRequestedFactsWithoutANextStep(t *testing.T) {
	config := managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction}
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config)
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := filepath.Abs("testdata/worker-dsh.py")
	if err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(root, "wire")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_DSH_BIN", worker)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", wire)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, router, method, path, body, token, status)
	}
	call("PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"worker-choice","profile":"dsh","model":"fixture-worker"}]}`, "", 200)
	const verified = "Verified the saved result: Kite had 37 records."
	type sample struct {
		title, summary, work, run, input string
		returnResult                     bool
		continuation                     any
	}
	samples := []sample{
		{title: "Kite sample", summary: "Kite had 37 records.", returnResult: true},
		{title: "Dune sample", summary: "Dune had 29 records.", returnResult: true},
		{title: "Reed sample", summary: "Reed had 43 records."},
	}
	var assignments []map[string]any
	for i := range samples {
		s := &samples[i]
		s.work = call("POST", "/work", fmt.Sprintf(`{"title":%q,"continuation_md":"The operator handles sign-off separately."}`, s.title), "", 201)["id"].(string)
		assignments = append(assignments, map[string]any{
			"kind": "continue_work", "work_id": s.work, "instruction": "Read the saved count without changing the sample.",
			"change_model": true, "model_preset": "worker-choice", "return_to_manager": s.returnResult,
		})
	}
	original := fmt.Sprintf("Delegate a sample measurement on each of these existing cards: %s, %s, and %s. Bring the first two results back here. For the third, keep the result on the card. These are one-time read-only checks.", samples[0].work, samples[1].work, samples[2].work)
	decisions := map[string]any{original: map[string]any{"kind": "delegate_work", "reply": "Check the three original cards.", "assignments": assignments}}
	setDecisions := func() {
		body, err := json.Marshal(decisions)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("ACP_TEST_DECISIONS", string(body))
	}
	setDecisions()
	start()
	stopChat := runningChat(t, chat)
	turn := waitTurn(t, router, sendTurn(t, router, "measure-samples", original).ID, "dispatched")
	if turn.Action == nil || len(turn.Action.Assignments) != len(samples) {
		t.Fatalf("expected one real Work receipt per admitted assignment: %+v", turn)
	}
	stopChat()

	for i := range samples {
		s := &samples[i]
		a := turn.Action.Assignments[i]
		if a.Work != s.work || a.Run == "" {
			t.Fatalf("assignment did not dispatch on the original Work: %+v", a)
		}
		s.run = a.Run
		token := waitChatToken(t, root, router, s.run)
		inputs := call("GET", "/context", "", token, 200)["inputs"].([]any)
		if len(inputs) != 1 {
			t.Fatalf("expected the input actually handled by %s: %v", s.run, inputs)
		}
		s.input = inputs[0].(map[string]any)["id"].(string)
		checkpoint := fmt.Sprintf(`{"summary":%q}`, s.summary)
		call("POST", "/checkpoint", checkpoint, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(s.run))
		waitAction(t, func() bool { return call("GET", "/runs/"+s.run, "", "", 200)["status"] == "finished" })
		call("POST", "/checkpoint", checkpoint, token, 200) // Duplicate terminal report.
		s.continuation = call("GET", "/work/"+s.work, "", "", 200)["continuation_md"]
		message := fmt.Sprintf("原委托 Work %s 的 Worker %s 已处理输入并留下交接。", s.work, s.run)
		if i == 0 {
			decisions[message] = map[string]any{"kind": "update_work", "reply": "Recorded the verified result", "work_id": s.work, "instruction": verified}
		} else {
			decisions[message] = map[string]any{"kind": "reply", "reply": s.summary}
		}
	}
	setDecisions()
	history := func() page {
		var h page
		chatRequest(t, router, "GET", "/manager/chat", "", 200, &h)
		return h
	}
	if h := history(); len(h.Items) != 3 || h.Items[1].State != "queued" || h.Items[2].State != "queued" {
		t.Fatalf("expected only the two requested returns, queued for the original Manager before restart: %+v", h.Items)
	}
	stopChat = runningChat(t, managerchat.New(db, config))
	results := map[string]sample{}
	for _, s := range samples {
		if s.returnResult {
			results["global-work-result/"+s.input] = s
		}
	}
	for _, queued := range history().Items[1:] {
		out := waitTurn(t, router, queued.ID, "answered")
		if s, ok := results[out.RequestID]; !ok || (s.work != samples[0].work && out.Reply != s.summary) || out.RunID != "" {
			t.Fatalf("unexpected Manager outcome for the handled input: %+v", out)
		}
	}
	stopChat()

	raw, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	var native string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var rpc struct {
			Method string
			Params struct {
				SessionID string
				Prompt    []struct{ Text string }
			}
		}
		if err := json.Unmarshal([]byte(line), &rpc); err != nil {
			t.Fatal(err)
		}
		if rpc.Method != "session/prompt" {
			continue
		}
		var in managerchat.ReasoningInput
		if err := json.Unmarshal([]byte(rpc.Params.Prompt[0].Text), &in); err != nil {
			t.Fatal(err)
		}
		if in.Message.RequestID == turn.RequestID {
			native = rpc.Params.SessionID
			continue
		}
		s, ok := results[in.Message.RequestID]
		if !ok || seen[in.Message.RequestID] || native == "" || native != rpc.Params.SessionID {
			t.Fatalf("input was duplicated or routed to a different native session: %s (%q)", in.Message.RequestID, rpc.Params.SessionID)
		}
		var facts struct {
			Result struct {
				Work   string            `json:"work_id"`
				Run    string            `json:"run_id"`
				Scope  string            `json:"original_request"`
				Sum    string            `json:"summary"`
				Stages []json.RawMessage `json:"available_stages"`
			} `json:"delegated_work_result"`
		}
		if err := json.Unmarshal(in.Facts, &facts); err != nil {
			t.Fatal(err)
		}
		f := facts.Result
		if f.Work != s.work || f.Run != s.run || f.Scope != original || f.Sum != s.summary || len(f.Stages) != 0 {
			t.Fatalf("received the wrong fact or conferred stage authority: %+v", f)
		}
		seen[in.Message.RequestID] = true
	}
	if len(seen) != 2 || len(history().Items) != 3 || len(call("GET", "/runs", "", "", 200)["items"].([]any)) != 3 {
		t.Fatalf("unexpected runs, missing consumption, or duplicate delivery: %v", seen)
	}
	var source managerchat.Turn
	chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &source)
	if source.Action == nil || len(source.Action.Assignments) != len(samples) {
		t.Fatalf("original per-item receipts changed: %+v", source)
	}
	for i, s := range samples {
		if w := call("GET", "/work/"+s.work, "", "", 200); w["continuation_md"] != s.continuation || source.Action.Assignments[i].SettledSummary != s.summary {
			t.Fatalf("continuation was rewritten or original Web delivery lost for %s", s.title)
		}
	}
	updates := call("GET", "/updates?kind=progress&target_type=work&target_id="+samples[0].work, "", "", 200)["items"].([]any)
	if len(updates) != 1 || updates[0].(map[string]any)["summary"] != verified {
		t.Fatalf("verified result missing or repeated on its original card: %v", updates)
	}
}
