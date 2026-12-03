package execution

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnavailableCodexWorkerLauncherNeverUsesDefault(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", "{}")
	cfg := runtimeConfig{codex: "/bin/sh", hc: "/bin/sh", cli: "/bin/sh", dir: root}
	selection, err := parseModelSelection(`{"profile":"codex","model":"fixture","launcher":"lab","launcher_binding":"original"}`)
	if err != nil {
		t.Fatal(err)
	}
	run := Run{ID: "R_fixture", Attempt: 2, Dispatch: Dispatch{Role: "worker", Profile: "codex", CWD: root}, ModelSelection: selection}
	path, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: "original"}, requiredNativeID: "original"}, nil)
	if err == nil || !strings.Contains(err.Error(), "launcher") || path != "" {
		t.Fatalf("expected a blocked launch with an actionable reason, got script %q, error %v", path, err)
	}
	if _, err := os.Stat(filepath.Join(attemptPath(cfg, run), "launch.sh")); !os.IsNotExist(err) {
		t.Fatal("an unapproved launch script was written")
	}
}

func TestCodexWorkerLauncherKeepsEntryAcrossFreshAndStrictResume(t *testing.T) {
	root := t.TempDir()
	linkedDir := filepath.Join(root, "approved-directory")
	if err := os.Symlink(root, linkedDir); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(linkedDir, "approved 'worker'")
	log := filepath.Join(root, "argv")
	content := "#!/bin/sh\n[ \"$0\" = " + shellQuote(launcher) + " ] || exit 23\nprintf '%s\\0' \"$@\" > " + shellQuote(log) + "\n"
	if err := os.WriteFile(launcher, []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", marshal(map[string]string{"lab": launcher}))
	_, binding, err := resolveCodexLauncher("lab")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{codex: filepath.Join(root, "uninstalled-default"), hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_fixture", Dispatch: Dispatch{Role: "worker", Profile: "codex", CWD: root}, ModelSelection: &ModelSelection{Profile: "codex", Model: "shared-model", Launcher: "lab", LauncherBinding: binding}}
	for _, thread := range []string{"", "original"} {
		run.Attempt++
		script, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: thread}, requiredNativeID: thread}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if output, err := exec.CommandContext(t.Context(), "/bin/sh", script).CombinedOutput(); err != nil {
			t.Fatalf("approved wrapper: %v %s", err, output)
		}
		args := capturedArgs(t, log)
		requireNativeOption(t, args, "--model", "shared-model")
		if args[0] != "exec" || slices.Contains(args, "resume") != (thread != "") || thread != "" && !slices.Contains(args, thread) {
			t.Fatalf("unexpected execution arguments: %q", args)
		}
	}
	// Same path, size and timestamps do not prove the approved script survived.
	info, err := os.Stat(launcher)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(content, "printf", "#rintf", 1)
	if err := os.WriteFile(launcher, []byte(changed), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(launcher, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	run.Dispatch.model = run.ModelSelection
	if _, reason := cfg.availableFor(run.Dispatch); reason != errLauncherChanged.Error() {
		t.Fatalf("queue poll after launcher rewrite: %q", reason)
	}
	_, err = cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: "original"}, requiredNativeID: "original"}, nil)
	if err == nil || err.Error() != errLauncherChanged.Error() {
		t.Fatalf("strict resume after launcher rewrite: %v", err)
	}
}

func TestCodexWorkerLauncherRejectsRepointingAndNonExecutables(t *testing.T) {
	root := t.TempDir()
	first, second, link := filepath.Join(root, "first"), filepath.Join(root, "second"), filepath.Join(root, "link")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", marshal(map[string]string{"lab": link}))
	if _, _, err := resolveCodexLauncher("lab"); err == nil || !strings.Contains(err.Error(), "forwarding wrapper") {
		t.Fatalf("leaf symlink should require an explicit wrapper: %v", err)
	}
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", marshal(map[string]string{"lab": first}))
	_, binding, err := resolveCodexLauncher("lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", marshal(map[string]string{"lab": second}))
	cfg := runtimeConfig{hc: "/bin/sh", cli: "/bin/sh"}
	dispatch := Dispatch{Role: "worker", Profile: "codex", model: &ModelSelection{Launcher: "lab", LauncherBinding: binding}}
	if _, reason := cfg.availableFor(dispatch); reason != errLauncherChanged.Error() {
		t.Fatalf("queue after retargeting to a byte-identical file: %q", reason)
	}
	for _, value := range []string{"codex", "https://fixture.invalid", first + " --extra", root, os.DevNull} {
		t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", marshal(map[string]string{"lab": value}))
		if _, _, err := resolveCodexLauncher("lab"); err == nil || strings.Contains(err.Error(), value) {
			t.Fatalf("expected a redacted rejection of %q, got %v", value, err)
		}
	}
}
