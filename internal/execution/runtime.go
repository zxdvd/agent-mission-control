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
	hc, codex, dsh, dir, host, server, cwd string
	workSlots, urgentSlots, managerSlots   int
	disabled                               bool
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
		hc: envOr("PMC_HC_BIN", "hc"), codex: envOr("PMC_CODEX_BIN", "codex"), dsh: envOr("PMC_DSH_BIN", "dsh"),
		dir: dir, host: host, server: envOr("PMC_SERVER", "http://127.0.0.1:8080"), cwd: envOr("PMC_AGENT_CWD", cwd),
		workSlots: slotCount("PMC_WORK_SLOTS", 20), urgentSlots: slotCount("PMC_URGENT_SLOTS", 3), managerSlots: slotCount("PMC_MANAGER_SLOTS", 1),
		disabled: os.Getenv("PMC_RUNTIME_DISABLED") == "1",
	}
}

func (c runtimeConfig) available(profile string) (string, string) {
	if c.disabled {
		return "", "automatic runtime is disabled"
	}
	if _, err := exec.LookPath(c.hc); err != nil {
		return "", "Herdr Core executable is unavailable"
	}
	var binary string
	switch profile {
	case "codex":
		binary = c.codex
	case "dsh":
		binary = c.dsh
	default:
		return "", "runtime profile is unsupported: " + profile
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", "harness executable is unavailable: " + profile
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", "harness path cannot be resolved"
	}
	return path, ""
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

const agentPrompt = "Use the PMC CLI for this execution. Start with `pmc context` to read the assigned responsibility, fixed inputs and latest external facts. Before finishing, run `pmc checkpoint --summary 'actual result'` and include any real follow-up or unprocessed inputs. Only the primary agent writes the checkpoint."
const checkpointPrompt = "Only record the outcome of the original PMC execution task. Do not perform it again. Read the current context, verify known results, then use `pmc checkpoint` to record what actually happened or identify unprocessed work."

func (c runtimeConfig) prepare(r Run, s Session, token string) (string, error) {
	binary, reason := c.available(r.Profile)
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
	prompt := agentPrompt + "\n\n" + r.Prompt
	if r.Attempt > 1 {
		prompt = checkpointPrompt
	}
	var args []string
	switch r.Profile {
	case "codex":
		args = []string{binary, "exec"}
		if sandbox := os.Getenv("PMC_CODEX_SANDBOX"); sandbox == "read-only" || sandbox == "workspace-write" || sandbox == "danger-full-access" {
			args = append(args, "--sandbox", sandbox)
		}
		if s.NativeID != "" {
			args = append(args, "resume")
		}
		args = append(args, "--json", "--skip-git-repo-check")
		if s.NativeID != "" {
			args = append(args, s.NativeID)
		}
		args = append(args, prompt)
	case "dsh":
		args = []string{binary, "--profile", "headless", "--json"}
		if s.NativeID != "" {
			args = append(args, "--session-id", s.NativeID)
		}
		args = append(args, prompt)
	}

	var script strings.Builder
	script.WriteString("#!/bin/sh\numask 077\n")
	script.WriteString("rm -f -- " + shellQuote(path) + "\n")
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
	script.WriteString("mkfifo -- " + fifo + " || exit 125\n")
	script.WriteString("printf 1 > " + start + " || exit 125\n")
	script.WriteString(`awk '/"type"[[:space:]]*:[[:space:]]*"(thread.started|turn.completed|turn.failed|session|final)"/ { print >> evidence; fflush(evidence) } { print; fflush() }' evidence=` + evidence + " < " + fifo + " &\n")
	for i, arg := range args {
		if i != 0 {
			script.WriteByte(' ')
		}
		script.WriteString(shellQuote(arg))
	}
	script.WriteString(" > " + fifo + " 2>&1\n")
	script.WriteString("status=$?\nwait\nrm -f -- " + fifo + "\nexit \"$status\"\n")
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

type runtimeEvidence struct {
	nativeID  string
	started   bool
	completed bool
	failed    bool
}

func (c runtimeConfig) evidence(r Run) runtimeEvidence {
	dir := attemptPath(c, r)
	_, err := os.Stat(filepath.Join(dir, "started"))
	evidence := runtimeEvidence{started: err == nil}
	file, err := os.Open(filepath.Join(dir, "evidence.jsonl"))
	if err != nil {
		return evidence
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var event struct {
			Type      string `json:"type"`
			ThreadID  string `json:"thread_id"`
			SessionID string `json:"sessionId"`
			Reason    struct {
				Kind string `json:"kind"`
			} `json:"reason"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		switch event.Type {
		case "thread.started":
			if r.Profile == "codex" {
				evidence.nativeID = event.ThreadID
			}
		case "session":
			if r.Profile == "dsh" {
				evidence.nativeID = event.SessionID
			}
		case "turn.completed":
			if r.Profile == "codex" {
				evidence.completed = true
			}
		case "turn.failed":
			if r.Profile == "codex" {
				evidence.failed = true
			}
		case "final":
			if r.Profile == "dsh" {
				evidence.completed = event.Reason.Kind == "completed"
				evidence.failed = !evidence.completed
			}
		}
	}
	return evidence
}
