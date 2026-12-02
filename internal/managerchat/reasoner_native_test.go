package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestInstalledConversationHarnessUsesOnlyTheLoopbackModel(t *testing.T) {
	for _, profile := range []string{"dsh", "codex"} {
		t.Run(profile, func(t *testing.T) {
			binary := os.Getenv("PMC_TEST_" + strings.ToUpper(profile))
			if binary == "" {
				t.Skip("set PMC_TEST_DSH and/or PMC_TEST_CODEX to an installed native executable")
			}
			const text = `{"kind":"reply","reply":"The loopback model received durable context."}`
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
				}
				if toolList := string(input["tools"]); toolList != "" && toolList != "[]" && toolList != "null" {
					t.Error("conversational inference advertised a tool")
				}
				if profile == "codex" {
					if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer synthetic-chat-key" {
						t.Error("Responses request did not use the native route and API key")
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": []any{map[string]any{
						"type": "message", "content": []any{map[string]string{"type": "output_text", "text": text}},
					}}})
					return
				}
				if r.Header.Get("x-api-key") != "synthetic-chat-key" || string(input["model"]) != `"deepseek-flash"` {
					t.Error("DSH request did not use the authenticated native route")
				}
				writeNativeDSHResult(w, text)
			}))
			defer provider.Close()
			dir := t.TempDir()
			switch profile {
			case "dsh":
				t.Setenv("PMC_DSH_BIN", binary)
				t.Setenv("DSH_HOME", dir)
				t.Setenv("DSH_TELEMETRY_DISABLED", "1")
				t.Setenv("DEEPSEEK_API_KEY", "synthetic-chat-key")
				t.Setenv("DEEPSEEK_BASE_URL", provider.URL)
			case "codex":
				t.Setenv("PMC_CODEX_BIN", binary)
				t.Setenv("CODEX_HOME", dir)
				t.Setenv("PMC_CONVERSATION_FIXTURE_API_KEY", "synthetic-chat-key")
				config := fmt.Sprintf(`model = "fixture"
model_provider = "pmc-fixture"
[analytics]
enabled = false
[model_providers.pmc-fixture]
name = "PMC local fixture"
base_url = %q
wire_api = "responses"
env_key = "PMC_CONVERSATION_FIXTURE_API_KEY"
`, provider.URL+"/v1")
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			reasoner := managerchat.NewNativeReasoner(nil)
			decision, err := reasoner.Decide(t.Context(), managerchat.ReasoningInput{
				Message: managerchat.Request{Profile: profile, Text: "What did we discuss?"},
				History: []managerchat.Turn{{Text: "Confirm the known rollout limits"}},
			})
			if err != nil || decision.Kind != managerchat.ReplyDecision || !strings.Contains(decision.Reply, "durable context") {
				t.Fatalf("native %s conversation decision %+v: %v", profile, decision, err)
			}
		})
	}
}

func writeNativeDSHResult(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []map[string]any{
		{"type": "message_start", "message": map[string]any{
			"type": "message", "role": "assistant", "id": "msg_pmc_fixture", "content": []any{}, "model": "deepseek-flash",
			"usage": map[string]int{"input_tokens": 3, "output_tokens": 0},
		}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]string{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": text}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]string{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}},
		{"type": "message_stop"},
	} {
		body, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], body)
	}
}
