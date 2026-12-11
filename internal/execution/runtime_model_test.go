package execution

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCodexReceivesSelectedModelAndEffortOnFreshAndResumedTurns(t *testing.T) {
	t.Setenv("PMC_CODEX_SANDBOX", "")
	root := t.TempDir()
	log := filepath.Join(root, "native-arguments")
	harness := filepath.Join(root, "fixture-codex")
	if err := os.WriteFile(harness, []byte("#!/bin/sh\nprintf '%s\\0' \"$@\" > "+shellQuote(log)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{codex: harness, hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_fixture", Attempt: 1, Dispatch: Dispatch{Profile: "codex", CWD: root, Role: "manager", Prompt: "UNIQUE original task"}}
	run.ModelSelection = &ModelSelection{PresetID: "precise", Profile: "codex", Model: "fixture-model", Effort: "high", Source: "explicit_preset", Locked: true}
	unsafeText := "Prefer one 'quoted' model. $(touch " + filepath.Join(root, "ran-as-shell") + ")"
	policy := &ModelPolicy{Guidance: unsafeText, Presets: []ModelPreset{{ID: "precise", Profile: "codex", Model: "fixture-model", Effort: "high"}}, Defaults: ModelDefaults{Manager: "precise"}}
	for index, turn := range []struct {
		label, session string
		reminder       bool
	}{
		{label: "fresh"}, {label: "resume", session: "known-session"}, {label: "checkpoint reminder", session: "known-session", reminder: true},
	} {
		t.Run(turn.label, func(t *testing.T) {
			run.ID = "R_fixture_" + turn.label
			if turn.reminder {
				run.Attempt = 2
			}
			path, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: turn.session}, token: "fixture-token"}, policy)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := exec.CommandContext(t.Context(), "/bin/sh", path).CombinedOutput(); err != nil {
				t.Fatalf("run process argv fixture: %v %s", err, data)
			}
			args := capturedArgs(t, log)
			if !slices.Contains(args, "--dangerously-bypass-approvals-and-sandbox") || slices.Contains(args, "--sandbox") {
				t.Fatalf("Codex did not receive its native unattended default: %q", args[:len(args)-1])
			}
			requireNativeOption(t, args, "--model", "fixture-model")
			requireNativeOption(t, args, "--config", `model_reasoning_effort="high"`)
			if resume := slices.Contains(args, "resume") && slices.Contains(args, turn.session); resume != (index > 0) {
				t.Fatalf("unexpected native session position in %q", args)
			}
			prompt := args[len(args)-1]
			if turn.reminder {
				if strings.Contains(prompt, "UNIQUE original task") || !strings.Contains(prompt, "Only record the outcome") {
					t.Fatalf("unexpected checkpoint reminder: %q", prompt)
				}
			} else {
				for _, text := range []string{unsafeText, `"manager":"precise"`, `"model":"fixture-model"`, "locked", "UNIQUE original task", "settings models get --json"} {
					if !strings.Contains(prompt, text) {
						t.Fatalf("launch prompt is missing %q", text)
					}
				}
			}
			if _, err := os.Stat(filepath.Join(root, "ran-as-shell")); !os.IsNotExist(err) {
				t.Fatal("advisory guidance ran as a shell instruction")
			}
		})
	}
}

func TestDSHHeadlessReceivesSelectionThroughAnAttemptLocalPatch(t *testing.T) {
	t.Setenv("DSH_PERMISSION_MODE", "")
	t.Setenv("PMC_DSH_PERMISSION_MODE", "")
	root := t.TempDir()
	log, receipt := filepath.Join(root, "native-arguments"), filepath.Join(root, "applied-patch")
	harness := filepath.Join(root, "fixture-dsh")
	fixture := `#!/bin/sh
patch=''
for arg in "$@"; do
  if [ "$previous" = '--patch' ]; then patch="$arg"; fi
  previous="$arg"
done
case "$*" in
  *--dump-config*)
    printf '%s\n' '- id: other-native-plugin' '  disabled: !!js process.platform === "win32"'
    printf '%s\n' '- id: agent-default-model' "  name: '@deepseek-ai/dsh-agent-default-model'" '  config:' '    provider: deepseek-official'
    if [ -n "$patch" ]; then
      printf '%s\n' '    model: deepseek-v4-pro'
      case $(cat -- "$patch") in
        *'"reasoningEffort":"max"'*) printf '%s\n' '    reasoningEffort: max' ;;
        *) printf '%s\n' '    reasoningEffort: high' ;;
      esac
    else
      printf '%s\n' '    model: deepseek-flash' '    reasoningEffort: high'
    fi
    printf '%s\n' '- id: llm-deepseek' "  name: '@deepseek-ai/dsh-llm-deepseek-api-key'"
    exit 0
    ;;
esac
printf '%s\0' "$@" > ` + shellQuote(log) + `
test -n "$patch" && cp -- "$patch" ` + shellQuote(receipt) + `
exit 0
`
	if err := os.WriteFile(harness, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{dsh: harness, hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_dsh_fixture", Attempt: 1, Dispatch: Dispatch{Profile: "dsh", CWD: root, Role: "manager", TargetKind: "manager", ProjectID: "M_fixture", Prompt: "Delegated task"}}
	run.ModelSelection = &ModelSelection{PresetID: "deep", Profile: "dsh", Model: "deepseek-v4-pro", Effort: "max", Source: "explicit_preset"}
	path, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{NativeID: "existing-dsh-session"}, token: "fixture-token"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := exec.CommandContext(t.Context(), "/bin/sh", path).CombinedOutput(); err != nil {
		t.Fatalf("native runtime fixture: %v %s", err, data)
	}
	args := capturedArgs(t, log)
	requireNativeOption(t, args, "--profile", "headless")
	requireNativeOption(t, args, "--session-id", "existing-dsh-session")
	requireNativeOption(t, args, "--permission-mode", "danger-full-access")
	requireNativeOption(t, args, "--approval-policy", "never")
	prompt := args[len(args)-1]
	if !strings.HasPrefix(prompt, "You are the assigned PMC Manager. Load the pmc-manager skill first.\n\n") {
		t.Fatal("project Manager must receive its role and skill before the execution instructions")
	}
	if strings.Contains(prompt, "Carry out useful actions directly or use native subagents") {
		t.Fatal("a bounded Manager run received the continuing project-owner instructions")
	}
	raw, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal("the DSH launch did not load a model patch")
	}
	var entries []struct {
		ID     string            `json:"id"`
		Config map[string]string `json:"config"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 1 {
		t.Fatalf("invalid native config patch %s: %v", raw, err)
	}
	entry := entries[0]
	if entry.ID != "agent-default-model" || entry.Config["provider"] != "deepseek-official" || entry.Config["model"] != "deepseek-v4-pro" || entry.Config["reasoningEffort"] != "max" {
		t.Fatalf("DSH received unexpected model settings: %+v", entry)
	}
	for i, arg := range args {
		if arg == "--patch" {
			if _, err := os.Stat(args[i+1]); !os.IsNotExist(err) {
				t.Fatal("launch patch remained after the attempt")
			}
		}
	}
	run.ModelSelection.Effort = ""
	run.scope = projectGrantScope + "fixture"
	path, err = cfg.prepare(t.Context(), launchPlan{run: run, session: Session{}, token: "fixture-token"}, nil)
	if err != nil {
		t.Fatalf("model-only selection should retain a native default effort: %v", err)
	}
	if data, err := exec.CommandContext(t.Context(), "/bin/sh", path).CombinedOutput(); err != nil {
		t.Fatalf("native runtime fixture: %v %s", err, data)
	}
	args = capturedArgs(t, log)
	requireNativeOption(t, args, "--permission-mode", "danger-full-access")
	requireNativeOption(t, args, "--approval-policy", "never")
	for _, want := range []string{"confirmed_by_web_turn records that the user already confirmed", "Project owner section", "Carry out useful actions directly or use native subagents", "other independent authorized items", "only the user can supply"} {
		if !strings.Contains(args[len(args)-1], want) {
			t.Errorf("native project owner did not receive %q", want)
		}
	}
	raw, err = os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 1 || entries[0].Config["reasoningEffort"] != "high" {
		t.Fatalf("model-only launch lost the configured native effort: %s (%v)", raw, err)
	}
	run.ModelSelection.Model = "not-in-the-native-catalog"
	if _, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{}, token: "fixture-token"}, nil); err == nil || !strings.Contains(err.Error(), "DSH catalog") {
		t.Fatalf("unrecognized DSH model should fail preparation: %v", err)
	}
}

func TestInstalledDSHWorkPreflightsTheConfiguredModel(t *testing.T) {
	binary := os.Getenv("PMC_TEST_DSH")
	if binary == "" {
		t.Skip("set PMC_TEST_DSH to an installed DSH Headless executable")
	}
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("DSH_TELEMETRY_DISABLED", "1")
	root := t.TempDir()
	cfg := runtimeConfig{dsh: binary, hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_installed_dsh", Attempt: 1, Dispatch: Dispatch{Profile: "dsh", CWD: root, Role: "worker", Prompt: "Fixture"}}
	run.ModelSelection = &ModelSelection{Profile: "dsh", Model: "deepseek-v4-pro", Effort: "max", Source: "explicit_model"}
	if _, err := cfg.prepare(t.Context(), launchPlan{run: run, session: Session{}, token: "fixture-token"}, nil); err != nil {
		t.Fatalf("installed DSH rejected a known model and effort in preparation: %v", err)
	}
}

func capturedArgs(t *testing.T, log string) []string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

func requireNativeOption(t *testing.T, args []string, option, value string) {
	t.Helper()
	for i := 1; i < len(args); i++ {
		if args[i-1] == option && args[i] == value {
			return
		}
	}
	t.Fatalf("native argv does not include %s %s: %q", option, value, args)
}

func TestDSHWorkerSelectsUniqueConfiguredRoute(t *testing.T) {
	root := t.TempDir()
	harness := filepath.Join(root, "dsh")
	fixture := `#!/bin/sh
case " $* " in
  *" --dump-config "*) ;;
  *) # Capture what the prepared Worker actually receives.
    while [ "$#" -gt 1 ]; do
      if [ "$1" = "--patch" ]; then cp "$2" "$DSH_FIXTURE_PATCH"; exit $?; fi
      shift
    done
    exit 1 ;;
esac
if [ "$3" = "--patch" ]; then
  grep -Fq '"config":{"provider":"lab-gateway","model":"review-small"}' "$4" || exit 4
  route=lab-gateway
  model=review-small
else
  route=deepseek-official
  model=deepseek-flash
  effort=', reasoningEffort: high'
fi
cat <<END
- id: agent-default-model
  name: '@deepseek-ai/dsh-agent-default-model'
  config: {provider: $route, model: $model$effort}
- id: llm-deepseek
  name: '@deepseek-ai/dsh-llm-deepseek-api-key'
- id: llm-pi-ai
  name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      lab-gateway: {api: openai-completions, baseURL: 'https://fixture.invalid/v1', models: [{id: review-small}]}
END
if [ -f ambiguous ]; then
 echo "      other-gateway: {api: openai-completions, baseURL: 'https://other.invalid/v1', models: [{id: review-small}]}"
fi
`
	if err := os.WriteFile(harness, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{dsh: harness, hc: "/bin/sh", cli: "/bin/sh", dir: root}
	run := Run{ID: "R_fixture", Attempt: 1, Dispatch: Dispatch{Profile: "dsh", CWD: root, Role: "worker", Prompt: "Inspect the sample"}}
	run.ModelSelection = &ModelSelection{Profile: "dsh", Model: "review-small", PresetID: "review", Source: "explicit_preset"}
	script, err := cfg.prepare(t.Context(), launchPlan{run: run, token: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(root, "worker-model.json")
	t.Setenv("DSH_FIXTURE_PATCH", receipt)
	if err := exec.CommandContext(t.Context(), "/bin/sh", script).Run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(receipt)
	if err != nil || !strings.Contains(string(data), `"config":{"provider":"lab-gateway","model":"review-small"}`) {
		t.Fatalf("unexpected Worker model overlay: %s (%v)", data, err)
	}
	if err := os.WriteFile(filepath.Join(root, "ambiguous"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.prepare(t.Context(), launchPlan{run: run, token: "fixture"}, nil); err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("duplicate model on different routes: %v", err)
	}
}
