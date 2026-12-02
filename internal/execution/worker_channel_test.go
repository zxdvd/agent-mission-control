package execution_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexWorkerPreservesPMCNetworkDenial(t *testing.T) {
	testCodexWorkerChannelFailure(t, "permission", "socket: operation not permitted")
}

func TestCodexWorkerReportsPMCConnectionRefused(t *testing.T) {
	testCodexWorkerChannelFailure(t, "refused", "connect: connection refused")
}

func testCodexWorkerChannelFailure(t *testing.T, source, want string) {
	t.Helper()
	run := runWorkerChannelFixture(t, source)
	reason, _ := run["error"].(string)
	if run["status"] != "failed" || run["attempt"] != float64(1) || run["needs_review"] != true || !strings.Contains(reason, "pmc context") ||
		!strings.Contains(reason, "127.0.0.1:18135") || !strings.Contains(reason, want) ||
		(source == "refused" && strings.Contains(strings.ToLower(reason), "sandbox")) {
		t.Fatalf("Run should report the actual failed command and stop before a reminder: %+v", run)
	}
}

func TestCodexWorkerIgnoresUnrelatedNetworkClaims(t *testing.T) {
	for _, source := range []string{"agent-text", "unrelated-tool", "different-server", "different-attempt"} {
		t.Run(source, func(t *testing.T) {
			run := runWorkerChannelFixture(t, source)
			if run["status"] != "failed" || run["attempt"] != float64(2) || run["error"] != "Harness completed without a checkpoint" {
				t.Fatalf("expected the ordinary missing-checkpoint outcome: %+v", run)
			}
		})
	}
}

func TestCodexWorkerFinishesWhenCheckpointWasSavedAfterNetworkDenial(t *testing.T) {
	run := runWorkerChannelFixture(t, "saved-checkpoint")
	if run["status"] != "finished" || run["attempt"] != float64(1) || run["needs_review"] != false || run["checkpoint"] == nil {
		t.Fatalf("a saved checkpoint should settle a successful attempt: %+v", run)
	}
}

func runWorkerChannelFixture(t *testing.T, source string) map[string]any {
	t.Helper()
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_AGENT_CWD", root)
	if source == "saved-checkpoint" {
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)
		t.Setenv("PMC_SERVER", server.URL)
	} else {
		t.Setenv("PMC_SERVER", "http://127.0.0.1:18135")
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex-home"))
	putLaunchFixture(t, os.Getenv("PMC_HC_BIN"), `#!/bin/sh
case "$1" in
run)
  until [ "$1" = -- ]; do shift; done
  shift
  "$@" >/dev/null || exit 1
  printf '%s\n' '{"address":"t1","state":"live"}'
  ;;
ls) printf '%s\n' '{"terminals":[{"address":"t1"}]}' ;;
get) printf '%s\n' '{"address":"t1","state":"finished","exit_code":0}' ;;
*) exit 1 ;;
esac
`)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	putLaunchFixture(t, os.Getenv("PMC_CODEX_BIN"), fmt.Sprintf(`#!/bin/sh
PMC_TEST_WORKER_CHANNEL=%s exec "%s" -test.run '^TestWorkerChannelHarness$'
`, source, binary))
	work := request(t, router, "POST", "/work", `{"title":"Read inputs via the Worker channel"}`, "", 201)["id"].(string)
	runID := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "work", "target": work, "profile": "codex", "prompt": "Read the fixed inputs",
	}, 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	var run map[string]any
	waitFor(t, func() bool {
		run = request(t, router, "GET", "/runs/"+runID, "", "", 200)
		return run["status"] == "failed" || run["status"] == "finished"
	})
	return run
}

func TestWorkerChannelHarness(t *testing.T) {
	source := os.Getenv("PMC_TEST_WORKER_CHANNEL")
	if source == "" {
		return
	}
	token, server := os.Getenv("PMC_EXECUTION_CONTEXT"), os.Getenv("PMC_SERVER")
	scopedToken, scopedServer := token, server
	switch source {
	case "different-attempt":
		scopedToken = strings.Repeat("a", 64)
	case "different-server":
		scopedServer = "http://127.0.0.1:19999"
	}
	contextHash := sha256.Sum256([]byte(scopedToken))
	scope := sha256.Sum256(fmt.Appendf(nil, "pmc-execution-network-failure-v1\x00%s\x00%x", scopedServer, contextHash))
	const thread = "01a23722-923a-7fc1-ad7c-80c2cb596ccb"
	fmt.Printf("{\"type\":\"thread.started\",\"thread_id\":%q}\n", thread)
	failure := "socket EPERM"
	if source == "refused" {
		failure = "connect ECONNREFUSED"
	}
	receipt := fmt.Sprintf("pmc-execution-network-failure-v1 %x context %s\n", scope, failure)
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "12", "02")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-2026-12-02T22-22-22-"+thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	enc := json.NewEncoder(file)
	tool := "exec_command"
	if source == "unrelated-tool" {
		tool = "unrelated_tool"
	}
	payloads := []map[string]any{
		{"type": "function_call", "name": tool, "call_id": "call_1"},
		{"type": "function_call_output", "call_id": "call_1", "output": "Output:\n" + receipt},
	}
	if source == "agent-text" {
		payloads = []map[string]any{{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": receipt}}}}
	}
	for _, payload := range payloads {
		if err := enc.Encode(map[string]any{"type": "response_item", "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	if source == "saved-checkpoint" {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server+"/checkpoint", strings.NewReader(`{"summary":"Reached PMC after an earlier failed call"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-PMC-Execution-Context", token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("could not save fixture checkpoint: %d", res.StatusCode)
		}
	}
	fmt.Println(`{"type":"turn.completed"}`)
}
