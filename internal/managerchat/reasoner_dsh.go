package managerchat

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

//go:embed conversation.mjs
var conversationPlugin []byte

const (
	dshMarker            = "PMC_CONVERSATION "
	dshErrorMarker       = "PMC_CONVERSATION_ERROR "
	dshPluginErrorExit   = 70
	dshSetupPhase        = "setup"
	dshProfilePhase      = "profile_verification"
	dshConversationPhase = "conversation"
)

const conversationOverlay = `[{"id":"headless-runner","disabled":true},{"insert":[{"id":"pmc-conversation","name":"./pmc-conversation.mjs"}]}]`

type dshFailure struct {
	*Failure
	phase    string
	exitCode int
	signal   int
}

func (failure *dshFailure) Unwrap() error { return failure.Failure }

func newDSHFailure(phase, code, message string) *dshFailure {
	return &dshFailure{Failure: &Failure{Code: code, Message: message}, phase: phase}
}

func decideWithDSH(ctx context.Context, request nativeRequest) (string, error) {
	binary, err := exec.LookPath(harnessPath("PMC_DSH_BIN", "dsh"))
	if err != nil {
		return "", newDSHFailure(dshSetupPhase, "dsh_start_failed", "The DSH executable could not be found or started.")
	}
	setupFailure := newDSHFailure(dshSetupPhase, "dsh_setup_failed", "Could not prepare the DSH conversation.")
	binary, err = filepath.Abs(binary)
	if err != nil {
		return "", setupFailure
	}
	dir, err := os.MkdirTemp("", "pmc-conversation-")
	if err != nil {
		return "", setupFailure
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", setupFailure
	}
	plugin, overlay := filepath.Join(dir, "pmc-conversation.mjs"), filepath.Join(dir, "conversation.json")
	if err := os.WriteFile(plugin, conversationPlugin, 0600); err != nil {
		return "", setupFailure
	}
	if err := os.WriteFile(overlay, []byte(conversationOverlay), 0600); err != nil {
		return "", setupFailure
	}
	if err := verifyDSHConversation(ctx, binary, dir, plugin, overlay); err != nil {
		return "", err
	}
	input, err := json.Marshal(request)
	if err != nil {
		return "", setupFailure
	}
	command := exec.CommandContext(ctx, binary, "--profile", "headless", "--patch", overlay, "--json", "PMC conversation provider")
	command.Dir = dir
	command.Env = conversationEnvironment()
	command.Stdin = bytes.NewReader(input)
	output, err := runDSHCommand(ctx, dshConversationPhase, command)
	if err != nil {
		return "", err
	}
	marker, response := readDSHMarker(output)
	if marker != dshMarker {
		return "", newDSHFailure(dshConversationPhase, "dsh_invalid_response", "DSH returned no valid conversation decision.")
	}
	return response, nil
}

func runDSHCommand(ctx context.Context, phase string, command *exec.Cmd) ([]byte, error) {
	var output bytes.Buffer
	command.Stdout = &output
	command.WaitDelay = 2 * time.Second
	err := command.Start()
	if err == nil {
		err = command.Wait()
	}
	if err == nil {
		return output.Bytes(), nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, newDSHFailure(phase, "dsh_timeout", "The DSH process did not finish in time.")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if command.Process == nil {
		return nil, newDSHFailure(phase, "dsh_start_failed", "The DSH process could not start.")
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, newDSHFailure(phase, "dsh_timeout", "The DSH process did not close its output in time.")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			signal := int(status.Signal())
			failure := newDSHFailure(phase, "dsh_process_signal", fmt.Sprintf("The DSH process was terminated by signal %d.", signal))
			failure.signal = signal
			return nil, failure
		}
		code := exit.ExitCode()
		if phase == dshConversationPhase && code == dshPluginErrorExit {
			if marker, code := readDSHMarker(output.Bytes()); marker == dshErrorMarker {
				if known := dshPluginFailure(code); known != nil {
					known.exitCode = dshPluginErrorExit
					return nil, known
				}
			}
		}
		message := "The DSH process exited before completing the request."
		if code > 0 {
			message = fmt.Sprintf("The DSH process exited with code %d before completing the request.", code)
		}
		failure := newDSHFailure(phase, "dsh_process_exit", message)
		failure.exitCode = code
		return nil, failure
	}
	return nil, newDSHFailure(phase, "dsh_process_failed", "The DSH process could not complete the request.")
}

// The protocol allows exactly one JSON string marker on stdout. Stderr and any
// unrecognized stdout lines stay private, even if they mention the provider.
func readDSHMarker(output []byte) (string, string) {
	var marker string
	var value *string
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 16<<10), 8*maxConversationOutput)
	for scanner.Scan() {
		line := scanner.Text()
		prefix, raw, ok := strings.Cut(line, " ")
		prefix += " "
		if !ok || (prefix != dshMarker && prefix != dshErrorMarker) {
			continue
		}
		if marker != "" || json.Unmarshal([]byte(raw), &value) != nil || value == nil {
			return "", ""
		}
		marker = prefix
	}
	if value == nil || scanner.Err() != nil {
		return "", ""
	}
	return marker, *value
}

func dshPluginFailure(code string) *dshFailure {
	const phase = dshConversationPhase
	switch code {
	case "input_read_failed":
		return newDSHFailure(phase, "dsh_input_read_failed", "DSH could not read the conversation input.")
	case "invalid_input":
		return newDSHFailure(phase, "dsh_invalid_input", "DSH received invalid conversation input.")
	case "model_setup_failed":
		return newDSHFailure(phase, "dsh_model_setup_failed", "DSH could not initialize the selected conversation model.")
	case "provider_auth":
		return newDSHFailure(phase, "dsh_provider_auth", "DSH could not authenticate the model request.")
	case "provider_credentials_missing":
		return newDSHFailure(phase, "dsh_provider_credentials_missing", "DSH could not find credentials for the selected model.")
	case "provider_context_limit":
		return newDSHFailure(phase, "dsh_provider_context_limit", "The model request exceeded the selected model's context limit.")
	case "provider_rate_limit":
		return newDSHFailure(phase, "dsh_provider_rate_limit", "DSH reported a rate limit on the model request.")
	case "provider_server":
		return newDSHFailure(phase, "dsh_provider_server", "DSH reported a provider service error on the model request.")
	case "provider_rejected":
		return newDSHFailure(phase, "dsh_provider_rejected", "DSH reported that the model request was invalid or rejected.")
	case "provider_error":
		return newDSHFailure(phase, "dsh_provider_error", "DSH reported an error on the model request.")
	case "provider_aborted":
		return newDSHFailure(phase, "dsh_provider_aborted", "The DSH model request was interrupted.")
	case "tool_output":
		return newDSHFailure(phase, "dsh_tool_output", "DSH rejected a tool call in the model response.")
	case "output_limit":
		return newDSHFailure(phase, "dsh_output_limit", "The DSH model response exceeded the conversation limit.")
	case "model_incomplete":
		return newDSHFailure(phase, "dsh_model_incomplete", "The DSH model response did not complete.")
	default:
		return nil
	}
}

func verifyDSHConversation(ctx context.Context, binary, dir, plugin, overlay string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "--profile", "headless", "--patch", overlay, "--dump-config")
	command.Dir = dir
	command.Env = conversationEnvironment()
	output, err := runDSHCommand(ctx, dshProfilePhase, command)
	if err != nil {
		return err
	}
	failure := newDSHFailure(dshProfilePhase, "dsh_profile_unverified", "This DSH Headless profile cannot be verified for tool-free conversation.")
	var entries []struct {
		ID       string    `yaml:"id"`
		Name     string    `yaml:"name"`
		Disabled yaml.Node `yaml:"disabled"`
	}
	// The composition may contain credential fields. Parse only row identities
	// and enabled states; keep its output and diagnostics private.
	if err := yaml.Unmarshal(output, &entries); err != nil {
		return failure
	}
	var modelOnly, nativeRunner int
	for _, entry := range entries {
		switch {
		case entry.ID == "headless-runner" || entry.Name == "@deepseek-ai/dsh-headless":
			if entry.Disabled.Tag != "!!bool" || entry.Disabled.Value != "true" {
				return failure
			}
			nativeRunner++
		case entry.ID == "pmc-conversation":
			location, err := url.Parse(entry.Name)
			enabled := entry.Disabled.Kind == 0 || (entry.Disabled.Tag == "!!bool" && entry.Disabled.Value == "false")
			if err != nil || !enabled || location.Scheme != "file" || location.Host != "" || filepath.Clean(location.Path) != plugin {
				return failure
			}
			modelOnly++
		}
	}
	if modelOnly != 1 || nativeRunner != 1 {
		return failure
	}
	return nil
}
