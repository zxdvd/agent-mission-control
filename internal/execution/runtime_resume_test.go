package execution

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestResumeReceivesNativeStartWhileCodexIsStillRunning(t *testing.T) {
	root := t.TempDir()
	harness := filepath.Join(root, "fixture-codex")
	gate := filepath.Join(root, "finish")
	if err := os.WriteFile(harness, []byte("#!/bin/sh\necho '{\"details\":{\"type\":\"metadata\"},\"type\":\"thread.started\",\"thread_id\":\"original\"}'\nwhile [ ! -e "+shellQuote(gate)+" ]; do sleep 0.05; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{codex: harness, hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_work", Attempt: 1, Dispatch: Dispatch{Role: "worker", Profile: "codex", CWD: root}}
	path, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: "original"}, token: "fixture-token", requiredNativeID: "original"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.WriteFile(gate, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}()
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
		if cfg.evidence(run).nativeID == "original" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the running harness reported its thread, but the scheduler cannot read it until exit")
}

func TestCodexWorkerRetainsTerminalEventsWithUnterminatedStderr(t *testing.T) {
	root := t.TempDir()
	harness := filepath.Join(root, "fixture-codex")
	if err := os.WriteFile(harness, []byte(`#!/bin/sh
printf '%s\n' '{"type":"thread.started","thread_id":"original"}' '{"type":"turn.completed"}'
printf 'diagnostic without newline' >&2
`), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{codex: harness, hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_test", Attempt: 1, Dispatch: Dispatch{Role: "worker", Profile: "codex", CWD: root}}
	path, err := cfg.prepare(t.Context(), launchPlan{run: run}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("/bin/sh", path).Run(); err != nil {
		t.Fatal(err)
	}
	got := cfg.evidence(run)
	if got.nativeID != "original" || !got.completed || got.failed {
		t.Fatalf("successful native attempt lost its settlement evidence: %+v", got)
	}
}

func TestLegacyCodexAttemptRetainsSettlementWithoutProviderAttribution(t *testing.T) {
	cfg := runtimeConfig{dir: t.TempDir()}
	run := Run{ID: "R_existing", Attempt: 1, Dispatch: Dispatch{Role: "worker", Profile: "codex"}}
	dir := attemptPath(cfg, run)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "started"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "evidence.jsonl"), []byte(`{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: private"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := cfg.evidence(run); !got.failed || !got.started || got.codexFailure != "" {
		t.Fatalf("unexpected legacy evidence: %+v", got)
	}
}
