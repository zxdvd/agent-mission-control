package execution

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLaunchHonorsOperatorPermissionOverrides(t *testing.T) {
	for _, test := range []struct {
		name, profile      string
		codex, dsh, native string
		option, value      string
		wantError          string
	}{
		{name: "Codex explicit sandbox", profile: "codex", codex: "workspace-write", option: "--sandbox", value: "workspace-write"},
		{name: "Codex native configuration", profile: "codex", codex: "inherit"},
		{name: "Codex invalid sandbox", profile: "codex", codex: "misspelled", wantError: "PMC_CODEX_SANDBOX"},
		{name: "DSH native environment", profile: "dsh", native: "read-only"},
		{name: "DSH native configuration", profile: "dsh", dsh: "inherit"},
		{name: "DSH explicit preset", profile: "dsh", dsh: "workspace-write", option: "--permission-mode", value: "workspace-write"},
		{name: "unsupported runtime", profile: "claude", wantError: "runtime profile is unsupported: claude"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PMC_CODEX_SANDBOX", test.codex)
			t.Setenv("PMC_DSH_PERMISSION_MODE", test.dsh)
			t.Setenv("DSH_PERMISSION_MODE", test.native)
			root := t.TempDir()
			log := filepath.Join(root, "native-arguments")
			harness := filepath.Join(root, "native-harness")
			fixture := "#!/bin/sh\nprintf '%s\\0' \"$@\" > " + shellQuote(log) + "\n"
			if err := os.WriteFile(harness, []byte(fixture), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := runtimeConfig{codex: harness, dsh: harness, hc: "/bin/sh", cli: "/bin/sh", dir: root}
			run := Run{ID: "R_permissions", Attempt: 1, Dispatch: Dispatch{Profile: test.profile, CWD: root, Role: "worker", Prompt: "Fixture"}}
			path, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: "fixture-session"}, token: "fixture-token"}, nil)
			if test.wantError != "" {
				if path != "" || err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("invalid runtime settings prepared %q: %v", path, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if data, err := exec.CommandContext(t.Context(), "/bin/sh", path).CombinedOutput(); err != nil {
				t.Fatalf("run process argv fixture: %v %s", err, data)
			}
			args := capturedArgs(t, log)
			if test.option != "" {
				requireNativeOption(t, args, test.option, test.value)
			}
			for _, flag := range []string{"--dangerously-bypass-approvals-and-sandbox", "--approval-policy", "--sandbox", "--permission-mode"} {
				if flag != test.option && slices.Contains(args, flag) {
					t.Fatalf("operator permission override received unexpected %s: %q", flag, args[:len(args)-1])
				}
			}
		})
	}
}
