package managerchat

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

//go:embed conversation.mjs
var conversationPlugin []byte

const dshMarker = "PMC_CONVERSATION "

const conversationOverlay = `[{"id":"headless-runner","disabled":true},{"insert":[{"id":"pmc-conversation","name":"./pmc-conversation.mjs"}]}]`

func decideWithDSH(ctx context.Context, request nativeRequest) (string, error) {
	binary, err := exec.LookPath(harnessPath("PMC_DSH_BIN", "dsh"))
	if err != nil {
		return "", unavailable("DSH Headless is unavailable on the server.")
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return "", unavailable("DSH Headless is unavailable on the server.")
	}
	dir, err := os.MkdirTemp("", "pmc-conversation-")
	if err != nil {
		return "", unavailable("Could not prepare the DSH conversation.")
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", unavailable("Could not prepare the DSH conversation.")
	}
	plugin, overlay := filepath.Join(dir, "pmc-conversation.mjs"), filepath.Join(dir, "conversation.json")
	if err := os.WriteFile(plugin, conversationPlugin, 0600); err != nil {
		return "", unavailable("Could not prepare the DSH conversation.")
	}
	if err := os.WriteFile(overlay, []byte(conversationOverlay), 0600); err != nil {
		return "", unavailable("Could not prepare the DSH conversation.")
	}
	if !verifyDSHConversation(ctx, binary, dir, plugin, overlay) {
		return "", unavailable("This DSH Headless profile cannot be verified for tool-free conversation.")
	}
	input, err := json.Marshal(request)
	if err != nil {
		return "", unavailable("Could not prepare the DSH conversation.")
	}
	command := exec.CommandContext(ctx, binary, "--profile", "headless", "--patch", overlay, "--json", "PMC conversation provider")
	command.Dir = dir
	command.Env = conversationEnvironment()
	command.WaitDelay = 2 * time.Second
	command.Stdin = bytes.NewReader(input)
	output, err := command.Output()
	if err != nil {
		return "", unavailable("DSH could not complete the conversation with its configured provider.")
	}
	var response string
	var found bool
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 16<<10), 8*maxConversationOutput)
	for scanner.Scan() {
		if raw, ok := strings.CutPrefix(scanner.Text(), dshMarker); ok {
			if found || json.Unmarshal([]byte(raw), &response) != nil {
				return "", unavailable("DSH returned an invalid conversation response.")
			}
			found = true
		}
	}
	if !found || scanner.Err() != nil {
		return "", unavailable("DSH returned no conversation decision.")
	}
	return response, nil
}

func verifyDSHConversation(ctx context.Context, binary, dir, plugin, overlay string) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "--profile", "headless", "--patch", overlay, "--dump-config")
	command.Dir = dir
	command.Env = conversationEnvironment()
	command.WaitDelay = 2 * time.Second
	output, err := command.Output()
	if err != nil {
		return false
	}
	var entries []struct {
		ID       string    `yaml:"id"`
		Name     string    `yaml:"name"`
		Disabled yaml.Node `yaml:"disabled"`
	}
	// The composition may contain credential fields. Parse only row identities
	// and enabled states; keep its output and diagnostics private.
	if err := yaml.Unmarshal(output, &entries); err != nil {
		return false
	}
	var modelOnly, nativeRunner int
	for _, entry := range entries {
		switch {
		case entry.ID == "headless-runner" || entry.Name == "@deepseek-ai/dsh-headless":
			if entry.Disabled.Tag != "!!bool" || entry.Disabled.Value != "true" {
				return false
			}
			nativeRunner++
		case entry.ID == "pmc-conversation":
			location, err := url.Parse(entry.Name)
			enabled := entry.Disabled.Kind == 0 || (entry.Disabled.Tag == "!!bool" && entry.Disabled.Value == "false")
			if err != nil || !enabled || location.Scheme != "file" || location.Host != "" || filepath.Clean(location.Path) != plugin {
				return false
			}
			modelOnly++
		}
	}
	return modelOnly == 1 && nativeRunner == 1
}
