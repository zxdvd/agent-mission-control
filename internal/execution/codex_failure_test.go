package execution_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
)

func TestCodexWorkerFailureCategory(t *testing.T) {
	const generic = "Process ended without confirmed successful Harness completion"
	const unknown = "Codex: unknown failure"
	const unsupported = "Codex: model unsupported by the current provider"
	for _, tc := range []struct{ name, message, want string }{
		{"unsupported code", `{"error":{"code":"unsupported_model","message":"private fixture"}}`, unsupported},
		{"account detail", `{"detail":"The 'synthetic-alt' model is not supported when using Codex with a ChatGPT account."}`, unsupported},
		{"authentication", "unexpected status 401 Unauthorized: private account, url: https://fixture.invalid/private", "Codex: provider authentication failed"},
		{"rate limit", "exceeded retry limit, last status: 429 Too Many Requests", "Codex: provider rate limit reached"},
		{"unavailable", "unexpected status 503 Service Unavailable: private body, url: https://fixture.invalid/private", "Codex: provider temporarily unavailable"},
		{"bad gateway", "unexpected status 502 Bad Gateway: private body", "Codex: provider temporarily unavailable"},
		{"gateway timeout", "unexpected status 504 Gateway Timeout: private body", "Codex: provider temporarily unavailable"},
		{"unrecognized", "unexpected status 400 Bad Request: saw 401 Unauthorized", unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line, err := json.Marshal(map[string]any{"type": "turn.failed", "error": map[string]string{"message": tc.message}})
			if err != nil {
				t.Fatal(err)
			}
			run := runFailedWorkerFixture(t, "codex", "printf 'partial progress' >&2\ncat <<'JSON'\n"+string(line)+"\nJSON")
			checkFailedWorkerReceipt(t, run, tc.want)
		})
	}
	t.Run("stderr and nonterminal output", func(t *testing.T) {
		run := runFailedWorkerFixture(t, "codex", `echo '{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: private"}}' >&2
echo '{"type":"error","message":"unexpected status 503 Service Unavailable: private"}'
echo '{"type":"item.completed","item":{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: private"}}}'`)
		checkFailedWorkerReceipt(t, run, generic)
	})
}

func TestDSHWorkerFailureReceipt(t *testing.T) {
	const generic = "Process ended without confirmed successful Harness completion"
	for _, tc := range []struct{ reason, want string }{
		{`{"kind":"error","error":{"code":"MISSING_CREDENTIAL","message":"private fixture"}}`, "DSH：请在执行主机上为所选模型的提供方配置认证"},
		{`{"kind":"error","error":{"code":"UNKNOWN","message":"private fixture MISSING_CREDENTIAL"}}`, generic},
		{`{"kind":"max-tokens"}`, "本轮达到模型输出上限，未完成交付。可缩小任务范围或调整模型输出上限。"},
	} {
		events := `echo '{"type":"session","sessionId":"fixture-session"}'
echo '{"type":"final","sessionId":"fixture-session","reason":` + tc.reason + `,"text":""}'
echo 'dsh: MISSING_CREDENTIAL: private fixture' >&2`
		checkFailedWorkerReceipt(t, runFailedWorkerFixture(t, "dsh", events), tc.want)
	}
}

func checkFailedWorkerReceipt(t *testing.T, run map[string]any, reason string) {
	t.Helper()
	if run["error"] != reason+" (exit 1)" || run["needs_review"] != true || run["attempt"] != float64(1) {
		t.Fatalf("unexpected Run receipt: %+v", run)
	}
}

func runFailedWorkerFixture(t *testing.T, profile, events string) map[string]any {
	t.Helper()
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_AGENT_CWD", root)
	putLaunchFixture(t, os.Getenv("PMC_HC_BIN"), `#!/bin/sh
case "$1" in
run)
  until [ "$1" = -- ]; do shift; done
  shift
  "$@" >/dev/null 2>&1
  test "$?" = 1 || exit 1
  echo '{"address":"t1","state":"live"}' ;;
ls) echo '{"terminals":[{"address":"t1"}]}' ;;
get) echo '{"address":"t1","state":"finished","exit_code":1}' ;;
*) exit 1 ;;
esac
`)
	bin := os.Getenv("PMC_CODEX_BIN")
	if profile == "dsh" {
		t.Setenv("PMC_DSH_BIN", bin)
	} else {
		events = `echo '{"type":"thread.started","thread_id":"fixture-thread"}'` + "\n" + events
	}
	putLaunchFixture(t, bin, "#!/bin/sh\n"+events+"\nexit 1\n")
	work := request(t, router, "POST", "/work", `{"title":"Synthetic provider check"}`, "", 201)
	id := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "work", "target": work["id"], "profile": profile, "prompt": "Check",
	}, 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	var run map[string]any
	waitFor(t, func() bool {
		run = request(t, router, "GET", "/runs/"+id, "", "", 200)
		return run["status"] == "failed"
	})
	return run
}

func TestWorkerFailureReasonRequiresAnEntireFixedReceipt(t *testing.T) {
	const auth = "Codex: provider authentication failed"
	for _, receipt := range []string{auth, auth + " (exit 1)", auth + " (exit -1)"} {
		if got := execution.WorkerFailureReason(receipt); got != receipt {
			t.Errorf("normalized receipt %q became %q", receipt, got)
		}
	}
	for _, receipt := range []string{"arbitrary runtime error", "prefix " + auth, auth + "\nextra", auth + " (exit 1) extra", auth + " (exit 1 extra)", auth + " (exit 01)"} {
		if got := execution.WorkerFailureReason(receipt); got != "" {
			t.Errorf("unrecognized receipt %q was exposed", receipt)
		}
	}
}
