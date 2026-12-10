package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// Use the actual Worker CLI, DSH headless process and settlement code. Only the
// provider, ACP decisions and HC terminal observations are local test peers.
func TestDSHSummaryCheckpointReturnsAuthorizedStage(t *testing.T) {
	dsh := os.Getenv("PMC_TEST_NATIVE_DSH")
	if dsh == "" {
		var err error
		if dsh, err = exec.LookPath("dsh"); err != nil {
			t.Skip("requires native DSH (set PMC_TEST_NATIVE_DSH)")
		}
	}
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction})
	root, start := chatWorkerFixture(t, db)
	pmc := filepath.Join(root, "pmc")
	if output, err := exec.Command("go", "build", "-o", pmc, "../../cmd/pmc").CombinedOutput(); err != nil {
		t.Fatalf("build pmc: %v: %s", err, output)
	}
	// openChat mounts the business handlers directly. Attribute this private
	// CLI endpoint to its real execution token as the server router does.
	api := http.StripPrefix("/api/v1", router)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run, err := execution.Resolve(r.Context(), db, r.Header.Get(execution.Header))
		if err != nil {
			http.Error(w, "missing live execution", http.StatusUnauthorized)
			return
		}
		api.ServeHTTP(w, r.WithContext(platform.WithActor(r.Context(), run.ID)))
	}))
	defer server.Close()
	const summary = "The sample is cobalt-73."
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string
			Messages []struct {
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) == 0 {
			t.Errorf("invalid local model request: %v", err)
			http.Error(w, "invalid request", 400)
			return
		}
		if strings.Contains(string(request.Messages[len(request.Messages)-1].Content), "tool_result") {
			streamStageCompletionResponse(w, request.Model, 2, "", "", summary)
			return
		}
		command := fmt.Sprintf("%q update add --kind result --summary %q --json && %q checkpoint --summary %q", pmc, summary, pmc, summary)
		args, _ := json.Marshal(map[string]string{"command": command, "description": "Save the scoped sample result and checkpoint"})
		streamStageCompletionResponse(w, request.Model, 1, "bash", string(args), "")
	}))
	defer provider.Close()
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"PMC_SERVER": server.URL, "PMC_CLI_BIN": pmc, "PMC_MANAGER_DSH_BIN": peer, "PMC_DSH_BIN": dsh,
		"HOME": root, "DSH_HOME": filepath.Join(root, "dsh"), "DSH_TELEMETRY_DISABLED": "1",
		"DEEPSEEK_BASE_URL": provider.URL + "/anthropic", "DEEPSEEK_API_KEY": "synthetic",
		"ACP_TEST_LOG": filepath.Join(root, "wire"), "ACP_TEST_DEFERRED_STAGES": "1",
	} {
		t.Setenv(k, v)
	}
	start()
	runningChat(t, chat)
	var turn managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"read-sample","text":"Deferred inspection web: Read the sample, then you may leave the read-only comparison for another time.","worker_profile":"dsh"}`, 202, &turn)
	turn = waitTurn(t, router, turn.ID, "dispatched")
	waitAction(t, func() bool {
		state := actionJSON(t, router, "GET", "/runs/"+turn.RunID, "", "", 200)["status"]
		return state == "running" || state == "failed"
	})
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(turn.RunID))
	var run map[string]any
	waitAction(t, func() bool {
		run = actionJSON(t, router, "GET", "/runs/"+turn.RunID, "", "", 200)
		return run["status"] == "finished" || run["status"] == "failed"
	})
	cp, _ := run["checkpoint"].(map[string]any)
	if ended, _ := run["ended_at"].(string); ended == "" || run["status"] != "finished" || run["profile"] != "dsh" || len(cp) != 1 || cp["summary"] != summary {
		t.Fatalf("DSH did not settle the recommended summary-only checkpoint: status=%v checkpoint=%v error=%v", run["status"], cp, run["error"])
	}
	var input, wake string
	if err := db.QueryRow(`SELECT p.id FROM pending_events p JOIN run_inputs i ON p.id=i.pending_id WHERE i.run_id=? AND p.target=? AND p.state='handled'`, turn.RunID, turn.WorkID).Scan(&input); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT id FROM manager_chat_turns WHERE request_id='global-work-result/'||?`, input).Scan(&wake); err != nil {
		t.Fatalf("settled input has no original Manager result: %v", err)
	}
	if got := waitTurn(t, router, wake, "answered"); got.Reply != summary {
		t.Fatalf("wrong result: %q", got.Reply)
	}
	var retained, updates, runs int
	if err := db.QueryRow(`SELECT
		(SELECT count(*) FROM manager_work_result_stages WHERE original_turn=? AND work=? AND retained_by=? AND resumed_run IS NULL),
		(SELECT count(*) FROM updates WHERE target_id=? AND run_id=? AND kind='result' AND summary=?),
		(SELECT count(*) FROM runs WHERE target=?)`, turn.ID, turn.WorkID, wake, turn.WorkID, turn.RunID, summary, turn.WorkID).Scan(&retained, &updates, &runs); err != nil || retained != 1 || updates != 1 || runs != 1 {
		t.Fatalf("retained=%d result=%d runs=%d err=%v", retained, updates, runs, err)
	}
}

func streamStageCompletionResponse(w http.ResponseWriter, model string, step int, tool, arg, answer string) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind string, fields map[string]any) {
		fields["type"] = kind
		b, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
	}
	start := map[string]any{"type": "text", "text": ""}
	delta := map[string]any{"type": "text_delta", "text": answer}
	stop := "end_turn"
	if tool != "" {
		start = map[string]any{"type": "tool_use", "name": tool, "id": fmt.Sprintf("t%d", step), "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": arg}
		stop = "tool_use"
	}
	event("message_start", map[string]any{"message": map[string]any{"id": "m", "type": "message", "role": "assistant", "model": model, "content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	event("content_block_start", map[string]any{"index": 0, "content_block": start})
	event("content_block_delta", map[string]any{"index": 0, "delta": delta})
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]string{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]any{})
}
