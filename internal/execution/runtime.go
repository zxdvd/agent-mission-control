package execution

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type runtimeConfig struct {
	hc, codex, dsh, cli, dir, host, server, cwd string
	workSlots, urgentSlots, managerSlots        int
	disabled                                    bool
	gerritWatch                                 GerritWatchMatcher
}

func envOr(name, def string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return def
}
func slotCount(name string, def int) int {
	v, err := strconv.Atoi(os.Getenv(name))
	if err != nil || v < 0 {
		return def
	}
	return v
}

func loadRuntime() runtimeConfig {
	host, _ := os.Hostname()
	cwd, _ := os.Getwd()
	dir := envOr("PMC_RUNTIME_DIR", filepath.Join(envOr("PMC_DATA_DIR", "data"), "runtime"))
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return runtimeConfig{
		hc: envOr("PMC_HC_BIN", "hc"), codex: envOr("PMC_CODEX_BIN", "codex"), dsh: envOr("PMC_DSH_BIN", "dsh"), cli: os.Getenv("PMC_CLI_BIN"),
		dir: dir, host: host, server: envOr("PMC_SERVER", "http://127.0.0.1:8080"), cwd: envOr("PMC_AGENT_CWD", cwd),
		workSlots: slotCount("PMC_WORK_SLOTS", 20), urgentSlots: slotCount("PMC_URGENT_SLOTS", 3), managerSlots: slotCount("PMC_MANAGER_SLOTS", 1),
		disabled: os.Getenv("PMC_RUNTIME_DISABLED") == "1",
	}
}

type runtimePrograms struct {
	harness  string
	cli      string
	launcher launcherDigest
}

func (c runtimeConfig) available(profile string) (runtimePrograms, string) {
	return c.availableFor(Dispatch{Profile: profile})
}

func (c runtimeConfig) availableFor(d Dispatch) (runtimePrograms, string) {
	return c.runtimePrograms(roleProfile(d), d.Role, d.model, true)
}

func (c runtimeConfig) runtimePrograms(profile, role string, selected *ModelSelection, cached bool) (runtimePrograms, string) {
	if c.disabled {
		return runtimePrograms{}, "automatic runtime is disabled"
	}
	if _, err := exec.LookPath(c.hc); err != nil {
		return runtimePrograms{}, "Herdr Core executable is unavailable"
	}
	var binary string
	switch profile {
	case "codex":
		binary = c.codex
	case "dsh":
		binary = c.dsh
	default:
		return runtimePrograms{}, "runtime profile is unsupported: " + profile
	}
	if selected.hasLauncher() {
		entry, err := selected.approvedLauncher(profile, role, cached)
		if err != nil {
			return runtimePrograms{}, err.Error()
		}
		cli, reason := c.cliPath()
		return runtimePrograms{harness: entry.path, cli: cli, launcher: entry}, reason
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return runtimePrograms{}, "harness executable is unavailable: " + profile
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return runtimePrograms{}, "harness path cannot be resolved"
	}
	cli, reason := c.cliPath()
	return runtimePrograms{harness: path, cli: cli}, reason
}

func (c runtimeConfig) cliPath() (string, string) {
	executablePath := func(candidate string) string {
		path, err := exec.LookPath(candidate)
		if err != nil {
			return ""
		}
		path, err = filepath.Abs(path)
		if err != nil || strings.ContainsAny(path, "\x00\r\n") {
			return ""
		}
		return path
	}
	if c.cli != "" {
		if path := executablePath(c.cli); path != "" {
			return path, ""
		}
		return "", "PMC_CLI_BIN does not resolve to a usable executable"
	}
	if path := executablePath("pmc"); path != "" {
		return path, ""
	}
	if self, err := os.Executable(); err == nil {
		if path := executablePath(filepath.Join(filepath.Dir(self), "pmc")); path != "" {
			return path, ""
		}
	}
	return "", "PMC CLI is unavailable; install pmc beside pmc-server, add it to the server PATH, or set PMC_CLI_BIN"
}

func (c runtimeConfig) store(profile string) string {
	if profile == "codex" {
		return envOr("CODEX_HOME", filepath.Join(os.Getenv("HOME"), ".codex"))
	}
	return envOr("DSH_HOME", envOr("XDG_STATE_HOME", filepath.Join(os.Getenv("HOME"), ".local", "state")))
}

type terminal struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code"`
	Reason   string `json:"reason"`
	Signal   int    `json:"signal"`
}

func (c runtimeConfig) hcJSON(ctx context.Context, out any, args ...string) error {
	call, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(call, c.hc, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if call.Err() != nil {
			return call.Err()
		}
		// Keep output streams out of the ledger. A machine-readable HC error kind still helps with diagnosis.
		var decoded struct {
			Error struct {
				Kind string `json:"kind"`
			} `json:"error"`
		}
		if json.Unmarshal(stdout.Bytes(), &decoded) != nil {
			_ = json.Unmarshal(stderr.Bytes(), &decoded)
		}
		if decoded.Error.Kind != "" && addressPattern.MatchString(decoded.Error.Kind) {
			return fmt.Errorf("Herdr Core %s failed (%s): %w", args[0], decoded.Error.Kind, err)
		}
		return fmt.Errorf("Herdr Core %s failed: %w", args[0], err)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(&stdout).Decode(out); err != nil {
		return fmt.Errorf("invalid Herdr Core %s response: %w", args[0], err)
	}
	return nil
}

var addressPattern = regexp.MustCompile(`^[[:alnum:]_.:/-]+$`)

func labelValues(r Run) []string {
	return []string{"pmc.run_id=" + r.ID, "pmc.attempt=" + strconv.Itoa(r.Attempt)}
}

func (c runtimeConfig) inspect(ctx context.Context, r Run) (terminal, error) {
	if r.ExecutionHost != c.host {
		return terminal{}, errors.New("execution belongs to a different host")
	}
	labels := labelValues(r)
	var found struct {
		Terminals []terminal `json:"terminals"`
	}
	err := c.hcJSON(ctx, &found, "ls", "--all", "--json", "--label", labels[0], "--label", labels[1])
	if err != nil {
		return terminal{}, err
	}
	if len(found.Terminals) != 1 {
		return terminal{}, fmt.Errorf("expected one terminal with the execution labels, found %d", len(found.Terminals))
	}
	address := found.Terminals[0].Address
	if !addressPattern.MatchString(address) || strings.HasPrefix(address, "-") {
		return terminal{}, errors.New("invalid terminal address")
	}
	if r.ExecutionRef != "" && address != r.ExecutionRef {
		return terminal{}, errors.New("terminal address differs from the recorded execution")
	}
	var out terminal
	if err = c.hcJSON(ctx, &out, "get", "--json", address); err != nil {
		return terminal{}, err
	}
	return out, nil
}

func (c runtimeConfig) stop(ctx context.Context, r Run) error {
	terminal, err := c.inspect(ctx, r)
	if err != nil {
		return err
	}
	if terminal.State == "finished" {
		return nil
	}
	return c.hcJSON(ctx, nil, "kill", "--json", terminal.Address)
}

func attemptPath(c runtimeConfig, r Run) string {
	return filepath.Join(c.dir, r.ID, strconv.Itoa(r.Attempt))
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func agentInstructions(cli string, run Run, policy *ModelPolicy) string {
	command := shellQuote(cli)
	contextCommand := "    " + command + " context"
	checkpointCommand := "    " + command + " checkpoint --summary 'actual result'"
	workerOnWork := run.Role == "worker" && run.TargetKind == "work"
	projectManager := run.Role == "manager" && run.TargetKind == "manager" && run.ProjectID != "" && !strings.HasPrefix(run.scope, managerChannelScope)
	projectOwner := projectManager && strings.HasPrefix(run.scope, projectGrantScope)
	if workerOnWork {
		checkpointCommand += "\n\nUse the first 1–3 sentences of --summary to answer the assignment directly with the results the user needs, key limits, and any necessary next step. " +
			"Put writeback details, versions, and evidence references afterward. Keep full details on the Work.\n\n" +
			"Add --work-followup none only if the whole Work has no remaining responsibility. Omit it if only this run has finished or the outcome is uncertain."
	} else if projectManager {
		checkpointCommand += "\n\nLead the checkpoint summary and any finding or result you record with the verified outcome and the scope checked. " +
			"Keep the opening short and include any material limit or action needed from the user. Put supporting evidence after the conclusion and leave internal IDs and execution bookkeeping in the underlying records."
	}
	if run.Attempt > 1 {
		return "Only record the outcome of the original PMC execution task. Do not perform it again. Read the current context:\n\n" +
			contextCommand + "\n\nVerify known results, then record what actually happened or identify unprocessed work:\n\n" + checkpointCommand
	}
	readContext := "Read the assigned responsibility, fixed inputs and latest external facts:\n\n" + contextCommand
	if workerOnWork {
		readContext = "Read the current assignment and its fixed inputs:\n\n" + contextCommand +
			"\n\nIf the current context supplies the assignment and all necessary facts, complete it directly. " +
			"If the result only needs to be reported for this run, use the checkpoint below. " +
			"If the user explicitly asks for a result on the Work, use " + command + " update add --kind result --summary 'actual result' --json and verify the returned record before checkpointing. " +
			"Read further records or command help only to resolve a missing fact, a resumed handoff, or a command error that affects this assignment."
	}
	intro := "Use the PMC CLI for this execution. Use the executable path below for each PMC command. "
	managerHelp := ""
	if run.Role == "manager" {
		intro = "You are the assigned PMC Manager. Load the pmc-manager skill first.\n\n" + intro
		catalogLookup := "Read the full catalog and current revision with "
		if projectOwner {
			managerHelp = "\n\nYou are the project owner in this native session. Read project_delegation in pmc context. Its confirmed_by_web_turn shows that the user already confirmed the scope. Proceed within original_request and any later restrictions, honoring separate approvals for individual actions. " +
				"Check existing execution, current evidence and ownership. On a substantive delivery, blocker, or before setting the project aside, reconsider what can advance on the original item and other independent authorized items. Carry out useful actions directly or use native subagents for independent work, and record the evidence on its original Work or Artifact. Ask through Attention only for a decision, permission, or action that only the user can supply. " +
				"Preserve registered returns. For a useful one-time review without a reliable event, use --review-purpose PURPOSE --next CONDITION --after DURATION within the authorized deadline: project_delegation.review_until when purposeful_review is true or wake_review_until on the current operator wake input. Add --review-work WORK_ID if the check has a specific Work. Use --ready-work WORK_ID --next INSTRUCTION for a concrete authorized action left ready for a later Web wake or Worker return. " +
				"When yielding the project, checkpoint what was actually achieved, what continues, and any outstanding condition, who or what resolves it, and how it will return. If nothing can proceed, record that assessment and the reason. A return supplies evidence only."
		}
		if projectManager {
			managerHelp += "\n\nWhen the user explicitly requests a separate PMC Worker and the Work, goal, authorized scope, model and working directory are clear, dispatch the Worker first with " +
				command + " run dispatch --work WORK_ID. If only the Work ID is missing, look for the same responsibility in context or with a focused " +
				command + " work list --project PROJECT_ID --q QUERY --json and reuse the matching ID. If no Work matches and the user authorized creation, use " +
				command + " work add --project PROJECT_ID --title TITLE --json and dispatch with the returned ID and the supplied instructions and options. " +
				"Leave the delegated work to the Worker. Use --return-to-manager when the result should come back to this Manager. " +
				"Confirm acceptance from the dispatch receipt. If only the result is outstanding, checkpoint the accepted dispatch and end this turn. " +
				"Consult project records or command help only if a missing detail affects dispatch or the dispatch was rejected."
			catalogLookup = "If the supplied settings lack a needed model detail or you need the current revision to save a requested preference, use "
		} else {
			managerHelp = "\n\nUse command help to find available workspace operations. To identify a project's working directory, list projects and read the matching project. Dispatch help explains project selection and directory overrides.\n\n" +
				"    " + command + " --help\n" +
				"    " + command + " project list\n" +
				"    " + command + " project get PROJECT_ID\n" +
				"    " + command + " run dispatch --help"
		}
		managerHelp += managerModelInstructions(command, policy, run.ModelSelection, catalogLookup)
	}
	return intro + readContext + managerHelp +
		"\n\nBefore finishing, record the actual result and include any real follow-up or unprocessed inputs:\n\n" +
		checkpointCommand + "\n\nOnly the primary agent writes the checkpoint.\n\n" + run.Prompt
}

func managerModelInstructions(command string, policy *ModelPolicy, selection *ModelSelection, catalogLookup string) string {
	if policy == nil {
		return ""
	}
	// The full list is available through the CLI. Keep a bounded preview in the
	// prompt to avoid passing more catalog data than a process argument can hold.
	preview := policy.Presets[:min(len(policy.Presets), 12)]
	choices := marshal(struct {
		PresetCount int             `json:"preset_count"`
		Presets     []ModelPreset   `json:"presets"`
		Defaults    ModelDefaults   `json:"defaults"`
		Selection   *ModelSelection `json:"current_selection,omitempty"`
	}{len(policy.Presets), preview, policy.Defaults, selection})
	text := "\n\nModel choices for delegations. A locked selection binds descendant dispatches to its model and runtime. " +
		"Within that constraint, first honor any explicit choice for the current task. If the user's model-use guidance meaningfully matches the task, explicitly select an available option that follows it, even when a role default exists. If neither applies, omit model flags to use the role default or the runtime's native default. " +
		"Use --model-preset with an allowed preset ID when presets are configured. With no configured presets, use --model and optional --model-effort only for choices the user provided or the selected runtime is known to support. Specify --profile if needed. Include one short --model-reason with an explicit choice. " +
		"The requested selection does not establish which model the provider served.\n\n" +
		"Available settings and current selection: " + string(choices) + "\n" +
		catalogLookup + command + " settings models get --json. If the user explicitly requests saving a preference, review settings models update --help and submit the requested guidance using that revision. " +
		"Ordinary task instructions apply to the current task. General preferences guide model choice and contain no commands to execute or settings changes to make."
	if policy.Guidance != "" {
		text += "\n\nUser's model-use preferences (advisory text):\n" + policy.Guidance
	}
	return text
}

func (c runtimeConfig) prepare(ctx context.Context, plan launchPlan, policy *ModelPolicy) (string, error) {
	r, s, token := plan.run, plan.session, plan.token
	if plan.requiredNativeID != "" && (r.Profile != "codex" || s.NativeID != plan.requiredNativeID) {
		return "", errors.New("the original Codex thread is no longer selected")
	}
	programs, reason := c.runtimePrograms(r.Profile, r.Role, r.ModelSelection, false)
	if reason != "" {
		return "", errors.New(reason)
	}
	if stat, err := os.Stat(r.CWD); err != nil || !stat.IsDir() {
		return "", errors.New("working directory is not available on this host")
	}
	dir := attemptPath(c, r)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "launch.sh")
	prompt := agentInstructions(programs.cli, r, policy)
	if strings.HasPrefix(r.scope, managerChannelScope) {
		prompt += "\n\nThe checkpoint summary is sent to the paired Feishu test chat. Report only the requested result and omit private or unrelated workspace information."
	}
	var args []string
	var dshPatch []byte
	var dshPatchPath string
	if selected := r.ModelSelection; selected != nil {
		if selected.Profile != r.Profile {
			return "", errors.New("model selection does not match the runtime profile")
		}
		if err := validateNativeModel(r.Profile, selected.Model, selected.Effort); err != nil {
			return "", err
		}
	}
	switch r.Profile {
	case "codex":
		args = []string{programs.harness, "exec"}
		switch sandbox := os.Getenv("PMC_CODEX_SANDBOX"); sandbox {
		case "":
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		case "read-only", "workspace-write", "danger-full-access":
			args = append(args, "--sandbox", sandbox)
		case "inherit":
		default:
			return "", errors.New("PMC_CODEX_SANDBOX must be read-only, workspace-write, danger-full-access, or inherit")
		}
		if s.NativeID != "" {
			args = append(args, "resume")
		}
		args = append(args, "--json", "--skip-git-repo-check")
		if selected := r.ModelSelection; selected != nil {
			args = append(args, "--model", selected.Model)
			if selected.Effort != "" {
				args = append(args, "--config", "model_reasoning_effort="+strconv.Quote(selected.Effort))
			}
		}
		if s.NativeID != "" {
			args = append(args, s.NativeID)
		}
		args = append(args, prompt)
	case "dsh":
		args = []string{programs.harness, "--profile", "headless"}
		switch permission := os.Getenv("PMC_DSH_PERMISSION_MODE"); permission {
		case "":
			if os.Getenv("DSH_PERMISSION_MODE") == "" {
				args = append(args, "--permission-mode", "danger-full-access", "--approval-policy", "never")
			}
		case "inherit":
		default:
			args = append(args, "--permission-mode", permission)
		}
		if selected := r.ModelSelection; selected != nil {
			var err error
			dshPatch, err = dshModelPatch(ctx, programs.harness, r.CWD, dir, selected)
			if err != nil {
				return "", err
			}
			dshPatchPath = filepath.Join(dir, "model-overlay.json")
			args = append(args, "--patch", dshPatchPath)
		}
		args = append(args, "--json")
		if s.NativeID != "" {
			args = append(args, "--session-id", s.NativeID)
		}
		args = append(args, prompt)
	}

	var script strings.Builder
	script.WriteString("#!/bin/sh\numask 077\n")
	script.WriteString("rm -f -- " + shellQuote(path) + "\n")
	if dshPatchPath != "" {
		quoted := shellQuote(dshPatchPath)
		script.WriteString("trap " + shellQuote("rm -f -- "+quoted) + " 0\n")
		script.WriteString("printf '%s\\n' " + shellQuote(string(dshPatch)) + " > " + quoted + " || exit 125\n")
	}
	// The one-attempt token and optional bearer stay out of HC command arguments and labels.
	for name, value := range map[string]string{
		"PMC_EXECUTION_CONTEXT": token, "PMC_SERVER": c.server, "PMC_API_TOKEN": os.Getenv("PMC_API_TOKEN"),
		"PATH": os.Getenv("PATH"),
	} {
		script.WriteString("export " + name + "=" + shellQuote(value) + "\n")
	}
	for _, env := range os.Environ() {
		name, value, ok := strings.Cut(env, "=")
		if ok && runtimeEnvName.MatchString(name) {
			script.WriteString("export " + name + "=" + shellQuote(value) + "\n")
		}
	}
	fifo := shellQuote(filepath.Join(dir, "output.fifo"))
	evidence := shellQuote(filepath.Join(dir, "evidence.jsonl"))
	start := shellQuote(filepath.Join(dir, "started"))
	if programs.launcher.path != "" {
		script.WriteString(programs.launcher.shellGuard(filepath.Join(dir, "started")))
	}
	script.WriteString("mkfifo -- " + fifo + " || exit 125\n")
	script.WriteString("capture() {\n")
	if plan.requiredNativeID == "" {
		script.WriteString(`awk '/"type"[[:space:]]*:[[:space:]]*"(thread.started|turn.completed|turn.failed|session|final)"/ { print >> evidence; fflush(evidence) } { print; fflush() }' evidence="$1"
`)
	} else {
		// Read one complete line at a time. Some awk implementations buffer a
		// pipe until it fills, hiding short startup reports from live attempts.
		script.WriteString(`while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    *'"thread.started"'*|*'"turn.completed"'*|*'"turn.failed"'*)
      if printf '%s\n' "$line" | grep -Eq '"type"[[:space:]]*:[[:space:]]*"(thread[.]started|turn[.](completed|failed))"'; then
        printf '%s\n' "$line" >> "$1"
      fi ;;
    ` + shellQuote("Error: thread/resume: thread/resume failed: no rollout found for thread id "+plan.requiredNativeID+" (code -32600)") + `)
      printf '%s\n' "$line" >> "$1" ;;
  esac
  printf '%s\n' "$line"
done
`)
	}
	script.WriteString("}\n")
	output := fifo + " 2>&1"
	cleanup := fifo
	marker := "1"
	if r.Role == "worker" && r.Profile == "codex" {
		marker = codexStdoutMarker
		errFIFO := shellQuote(filepath.Join(dir, "stderr.fifo"))
		errEvidence := shellQuote(filepath.Join(dir, "stderr-evidence.jsonl"))
		script.WriteString("mkfifo -- " + errFIFO + " || exit 125\n")
		script.WriteString("capture " + errEvidence + " < " + errFIFO + " >&2 &\n")
		output = fifo + " 2> " + errFIFO
		cleanup += " " + errFIFO
	} else if r.Role == "manager" && r.Profile == "dsh" {
		// DSH emits its JSON protocol on stdout; leave stderr visible to HC.
		output = fifo
		marker = dshStdoutMarker
	}
	script.WriteString("printf %s " + shellQuote(marker) + " > " + start + " || exit 125\n")
	script.WriteString("capture " + evidence + " < " + fifo + " &\n")
	for i, arg := range args {
		if i != 0 {
			script.WriteByte(' ')
		}
		script.WriteString(shellQuote(arg))
	}
	script.WriteString(" > " + output + "\n")
	script.WriteString("status=$?\nwait\nrm -f -- " + cleanup + "\nexit \"$status\"\n")
	if err := os.WriteFile(path, []byte(script.String()), 0600); err != nil {
		return "", err
	}
	return path, nil
}

var runtimeEnvName = regexp.MustCompile(`^(CODEX_HOME|DSH_[A-Z0-9_]+|OPENAI_[A-Z0-9_]+|DEEPSEEK_[A-Z0-9_]+|XDG_[A-Z0-9_]+|HOME|HTTP_PROXY|HTTPS_PROXY|NO_PROXY)$`)

func (c runtimeConfig) launch(ctx context.Context, r Run, script string) (terminal, error) {
	var terminal terminal
	labels := labelValues(r)
	err := c.hcJSON(ctx, &terminal, "run", "--bg", "--json", "--no-parent", "--name", strings.ToLower(r.ID), "--cwd", r.CWD, "--label", labels[0], "--label", labels[1], "--", "/bin/sh", script)
	if err == nil && (!addressPattern.MatchString(terminal.Address) || strings.HasPrefix(terminal.Address, "-")) {
		err = errors.New("Herdr Core returned no usable terminal identity")
	}
	return terminal, err
}

// Older launch scripts recorded combined stdout and stderr under a "1" marker.
const dshStdoutMarker = "dsh-json-stdout"
const codexStdoutMarker = "codex-json-stdout"
const launcherRejectedMarker = "codex-launcher-unverified"
const launcherRejectedReason = "approved Codex Worker launcher could not be verified at execution"

var dshErrorCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,47}$`)

type runtimeEvidence struct {
	dshErrorCode         string
	launcherRejected     bool
	nativeID             string
	conflictingThreads   bool
	missingThread        string
	channelError         string
	codexFailure         string
	dshMissingCredential bool
	dshMaxTokens         bool
	started              bool
	completed            bool
	failed               bool
}

func (c runtimeConfig) evidence(r Run) runtimeEvidence {
	dir := attemptPath(c, r)
	marker, err := os.ReadFile(filepath.Join(dir, "started"))
	if r.ModelSelection.hasLauncher() && string(marker) == launcherRejectedMarker {
		return runtimeEvidence{launcherRejected: true}
	}
	evidence := runtimeEvidence{started: err == nil}
	workerJSON := r.Profile == "codex" && r.Role == "worker" && string(marker) == codexStdoutMarker
	if workerJSON {
		evidence.readEvents(filepath.Join(dir, "stderr-evidence.jsonl"), r.Profile, false)
	}
	managerJSON := r.Role == "manager" && r.Profile == "dsh" && string(marker) == dshStdoutMarker
	evidence.readEvents(filepath.Join(dir, "evidence.jsonl"), r.Profile, workerJSON || managerJSON)
	return evidence
}

func (evidence *runtimeEvidence) readEvents(path, profile string, protocolStdout bool) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var event struct {
			Error     json.RawMessage `json:"error"`
			Type      string          `json:"type"`
			ThreadID  string          `json:"thread_id"`
			SessionID string          `json:"sessionId"`
			Reason    struct {
				Kind  string          `json:"kind"`
				Error json.RawMessage `json:"error"`
			} `json:"reason"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			if profile == "codex" {
				line, found := strings.CutPrefix(scanner.Text(), "Error: thread/resume: thread/resume failed: no rollout found for thread id ")
				if thread, ok := strings.CutSuffix(line, " (code -32600)"); found && ok {
					evidence.missingThread = thread
				}
			}
			continue
		}
		switch event.Type {
		case "thread.started":
			if profile == "codex" {
				if evidence.nativeID != "" && event.ThreadID != evidence.nativeID {
					evidence.conflictingThreads = true
				}
				evidence.nativeID = event.ThreadID
			}
		case "session":
			if profile == "dsh" {
				evidence.nativeID = event.SessionID
			}
		case "turn.completed":
			if profile == "codex" {
				evidence.completed = true
			}
		case "turn.failed":
			if profile == "codex" {
				evidence.failed = true
				if protocolStdout {
					evidence.codexFailure = codexFailureReason(event.Error)
				}
			}
		case "final":
			if profile == "dsh" {
				evidence.completed = event.Reason.Kind == "completed"
				evidence.failed = !evidence.completed
				evidence.dshMaxTokens = event.Reason.Kind == "max-tokens"
				var failure struct {
					Code string `json:"code"`
				}
				typedError := event.Reason.Kind == "error" && json.Unmarshal(event.Reason.Error, &failure) == nil
				evidence.dshMissingCredential = typedError && failure.Code == "MISSING_CREDENTIAL"
				evidence.dshErrorCode = ""
				if typedError && protocolStdout && event.SessionID != "" && event.SessionID == evidence.nativeID && dshErrorCodePattern.MatchString(failure.Code) {
					evidence.dshErrorCode = failure.Code
				}
			}
		}
	}
}
