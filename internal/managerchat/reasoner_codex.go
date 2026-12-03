package managerchat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type codexConversationConfig struct {
	Model         string                          `json:"model"`
	Effort        string                          `json:"model_reasoning_effort"`
	Provider      string                          `json:"model_provider"`
	OpenAIBaseURL string                          `json:"openai_base_url"`
	Providers     map[string]codexConversationAPI `json:"model_providers"`
}

type codexConversationAPI struct {
	BaseURL    string            `json:"base_url"`
	WireAPI    string            `json:"wire_api"`
	EnvKey     string            `json:"env_key"`
	OpenAIAuth bool              `json:"requires_openai_auth"`
	Query      map[string]string `json:"query_params"`
	Headers    map[string]string `json:"http_headers"`
	EnvHeaders map[string]string `json:"env_http_headers"`
	NativeAuth json.RawMessage   `json:"auth"`
	OAuth      json.RawMessage   `json:"gateway_oauth"`
	AWS        json.RawMessage   `json:"aws"`
	Bearer     string            `json:"experimental_bearer_token"`
}

const conversationJSONSchema = `{
  "type":"object", "additionalProperties":false,
  "properties":{
    "kind":{"type":"string","enum":["reply","clarify","hold","create_project","create_work","update_work","continue_work","domain_action"]},
    "reply":{"type":"string"},"work_id":{"type":"string"},"title":{"type":"string"},
    "outcome":{"type":"string"},"instruction":{"type":"string"},"resume":{"type":"boolean"},
    "require_prior_session":{"type":"boolean"},"change_model":{"type":"boolean"},"model_role":{"type":"string"},"model_preset":{"type":"string"},"model":{"type":"string"},
    "model_effort":{"type":"string"},"model_reason":{"type":"string"},
    "operation_name":{"type":"string"},"operation_args":{"type":"string"}
  },
  "required":["kind","reply","work_id","title","outcome","instruction","resume","require_prior_session","change_model","model_role","model_preset","model","model_effort","model_reason","operation_name","operation_args"]
}`

func decideWithCodex(ctx context.Context, message nativeRequest) (string, error) {
	config, err := readCodexConversationConfig(ctx, message.Model == "")
	if err != nil {
		return "", err
	}
	model, effort := message.Model, message.Effort
	if model == "" {
		model = config.Model
	}
	if model == "" {
		return "", unavailable("A native Codex conversation model could not be resolved. Select an available model or configure a Codex default.")
	}
	if effort == "" {
		effort = config.Effort
	}
	provider, token, err := codexConversationProvider(config)
	if err != nil {
		return "", err
	}
	endpoint, err := url.Parse(provider.BaseURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" || endpoint.RawQuery != "" ||
		(endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && localConversationHost(endpoint.Hostname()))) {
		return "", unavailable("The Codex conversation provider requires an HTTPS endpoint or an HTTP loopback endpoint.")
	}
	if token == "" && !localConversationHost(endpoint.Hostname()) {
		return "", unavailable("Tool-free Codex conversation requires API-key access to its configured Responses provider.")
	}
	endpoint = endpoint.JoinPath("responses")
	query := endpoint.Query()
	for name, value := range provider.Query {
		query.Set(name, value)
	}
	endpoint.RawQuery = query.Encode()
	data := map[string]any{
		"model": model, "instructions": message.System + " Set optional strings to empty and optional booleans to false when the response schema requires those keys.",
		"input": []any{map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": message.User}}}},
		"tools": []any{}, "tool_choice": "none", "store": false, "max_output_tokens": 4096,
		"text": map[string]any{"format": map[string]any{
			"type": "json_schema", "name": "pmc_manager_decision", "strict": true, "schema": json.RawMessage(conversationJSONSchema),
		}},
	}
	if effort != "" {
		data["reasoning"] = map[string]string{"effort": effort}
	}
	input, err := json.Marshal(data)
	if err != nil {
		return "", unavailable("Could not prepare the Codex conversation.")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(input))
	if err != nil {
		return "", unavailable("Could not prepare the Codex conversation provider request.")
	}
	for name, value := range provider.Headers {
		request.Header.Set(name, value)
	}
	for name, env := range provider.EnvHeaders {
		if value := os.Getenv(env); value != "" {
			request.Header.Set(name, value)
		}
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return "", unavailable("Could not reach the configured Codex conversation provider.")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", unavailable("The configured Codex provider rejected the tool-free conversation request.")
	}
	return readCodexDecision(response.Body)
}

func localConversationHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func codexConversationProvider(config codexConversationConfig) (codexConversationAPI, string, error) {
	if config.Provider != "" && config.Provider != "openai" {
		provider, found := config.Providers[config.Provider]
		if !found || provider.WireAPI != "responses" || provider.OpenAIAuth ||
			presentJSON(provider.NativeAuth) || presentJSON(provider.OAuth) || presentJSON(provider.AWS) {
			return codexConversationAPI{}, "", unavailable("This native Codex provider does not expose a supported Responses API credential configuration.")
		}
		token := provider.Bearer
		if provider.EnvKey != "" {
			token = os.Getenv(provider.EnvKey)
			if token == "" {
				return codexConversationAPI{}, "", unavailable("The configured Codex provider credential is unavailable to the PMC server.")
			}
		}
		return provider, token, nil
	}
	base := config.OpenAIBaseURL
	if value := os.Getenv("OPENAI_BASE_URL"); value != "" {
		base = value
	}
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	token := os.Getenv("OPENAI_API_KEY")
	if token == "" {
		token = nativeCodexAPIKey()
	}
	return codexConversationAPI{WireAPI: "responses", BaseURL: base}, token, nil
}

func presentJSON(data json.RawMessage) bool { return len(data) != 0 && string(data) != "null" }

// Codex stores a documented API-key login in auth.json when using file
// storage. ChatGPT account tokens are a different credential and are never
// read or replayed to a private endpoint here.
func nativeCodexAPIKey() string {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".codex")
	}
	file, err := os.Open(filepath.Join(dir, "auth.json"))
	if err != nil {
		return ""
	}
	defer file.Close()
	var config struct {
		Mode string `json:"auth_mode"`
		Key  string `json:"OPENAI_API_KEY"`
	}
	if err := json.NewDecoder(io.LimitReader(file, 256<<10)).Decode(&config); err != nil || (config.Mode != "" && config.Mode != "apikey") {
		return ""
	}
	return config.Key
}

func readCodexConversationConfig(ctx context.Context, resolveDefault bool) (codexConversationConfig, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	binary, err := exec.LookPath(harnessPath("PMC_CODEX_BIN", "codex"))
	if err != nil {
		return codexConversationConfig{}, unavailable("Codex is unavailable on the server.")
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return codexConversationConfig{}, unavailable("Codex is unavailable on the server.")
	}
	command := exec.CommandContext(ctx, binary, "app-server", "--listen", "stdio://")
	// Native config resolution runs from an isolated empty directory. This
	// subprocess reads configuration only and never starts a native thread.
	dir, err := os.MkdirTemp("", "pmc-codex-conversation-")
	if err != nil {
		return codexConversationConfig{}, unavailable("Could not prepare Codex configuration lookup.")
	}
	defer os.RemoveAll(dir)
	command.Dir = dir
	command.Env = conversationEnvironment()
	command.WaitDelay = 2 * time.Second
	var config codexConversationConfig
	problem := unavailable("Could not read the effective Codex configuration for tool-free conversation.")
	stdin, err := command.StdinPipe()
	if err != nil {
		return config, problem
	}
	stdout, err := command.StdoutPipe()
	if err != nil || command.Start() != nil {
		_ = stdin.Close()
		return config, problem
	}
	defer func() {
		_ = stdin.Close()
		cancel()
		_ = command.Wait()
	}()
	encoder := json.NewEncoder(stdin)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 16<<10), 4<<20)
	if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"clientInfo": map[string]string{"name": "pmc_manager_conversation", "version": "1"},
	}}); err != nil || !readRPC(scanner, 1, nil) {
		return config, problem
	}
	if err := encoder.Encode(map[string]string{"jsonrpc": "2.0", "method": "initialized"}); err != nil {
		return config, problem
	}
	var result struct {
		Config codexConversationConfig `json:"config"`
	}
	if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "config/read", "params": map[string]bool{"includeLayers": false}}); err != nil || !readRPC(scanner, 2, &result) {
		return config, problem
	}
	config = result.Config
	if resolveDefault && config.Model == "" {
		var listing struct {
			Data []struct {
				Model   string `json:"model"`
				Default bool   `json:"isDefault"`
			} `json:"data"`
		}
		if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "model/list", "params": map[string]any{}}); err != nil || !readRPC(scanner, 3, &listing) {
			return config, problem
		}
		for _, model := range listing.Data {
			if model.Default {
				config.Model = model.Model
				break
			}
		}
	}
	return config, nil
}

func readRPC(scanner *bufio.Scanner, id int, result any) bool {
	for scanner.Scan() {
		var message struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil || message.ID != id {
			continue
		}
		return presentJSON(message.Result) && (result == nil || json.Unmarshal(message.Result, result) == nil)
	}
	return false
}

func readCodexDecision(body io.Reader) (string, error) {
	var response struct {
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	problem := unavailable("The Codex provider did not complete a tool-free conversation response.")
	decoder := json.NewDecoder(io.LimitReader(body, 1<<20))
	if err := decoder.Decode(&response); err != nil || response.Status != "completed" {
		return "", problem
	}
	var text strings.Builder
	for _, item := range response.Output {
		if item.Type == "reasoning" {
			continue
		}
		if item.Type != "message" {
			return "", problem
		}
		for _, part := range item.Content {
			if part.Type != "output_text" {
				return "", problem
			}
			text.WriteString(part.Text)
		}
	}
	return text.String(), nil
}
