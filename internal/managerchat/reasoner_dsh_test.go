package managerchat_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestDSHConversationFailureCategoriesReachChatHistoryAndLogs(t *testing.T) {
	control := installFailingDSHConversationFixture(t)
	logs := captureDSHLogs(t)
	path := filepath.Join(t.TempDir(), "pmc.db")
	config := managerchat.Config{Reasoner: managerchat.NewNativeReasoner(nil)}
	db, chat, router := openChat(t, path, config)
	stop := runningChat(t, chat)
	first := sendTurn(t, router, "answer", "Remember the deployment date.")
	prior := waitTurn(t, router, first.ID, "answered")

	const prompt = "Synthetic question for the model."
	cases := []struct {
		mode, code, message, detail, id string
	}{
		{mode: "exit", code: "dsh_process_exit", message: "process exited with code 70", detail: `"exit_code":70`},
		{mode: "signal", code: "dsh_process_signal", message: "process was terminated by signal 15", detail: `"signal":15`},
		{mode: "provider", code: "dsh_provider_error", message: "reported an error on the model request", detail: `"exit_code":70`},
	}
	for i, test := range cases {
		if err := os.WriteFile(control, []byte(test.mode), 0600); err != nil {
			t.Fatal(err)
		}
		var receipt managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", `{"request_id":"`+test.mode+`","text":"`+prompt+`","profile":"dsh"}`, 202, &receipt)
		cases[i].id = receipt.ID
		result := waitTurn(t, router, receipt.ID, "failed")
		if result.Error == nil || result.Error.Code != test.code || !strings.Contains(result.Error.Message, test.message) {
			t.Errorf("%s persisted failure = %+v, want %s / %q", test.mode, result.Error, test.code, test.message)
		}
		if result.WorkID != "" || result.RunID != "" {
			t.Fatalf("%s failure created an execution receipt", test.mode)
		}
	}
	stop()
	for _, test := range cases {
		var line string
		for _, candidate := range strings.Split(logs.String(), "\n") {
			if strings.Contains(candidate, `"turn_id":"`+test.id+`"`) {
				line = candidate
				break
			}
		}
		if !strings.Contains(line, `"code":"`+test.code+`"`) || !strings.Contains(line, `"attempt":1`) ||
			!strings.Contains(line, `"phase":"conversation"`) || !strings.Contains(line, `"call":"decision"`) || !strings.Contains(line, test.detail) {
			t.Errorf("missing safe %s diagnostic for %s", test.mode, test.id)
		}
	}
	for _, secret := range []string{prompt, "private-provider-body", "private-provider-key", prior.Text} {
		if strings.Contains(logs.String(), secret) {
			t.Error("the diagnostic logged private conversation or provider data")
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, router = openChat(t, path, config)
	var history page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	if len(history.Items) != 4 || history.Items[0].ID != prior.ID || history.Items[0].Reply != prior.Reply {
		t.Fatal("failure handling changed prior conversation history")
	}
	if history.Items[3].Error == nil || history.Items[3].Error.Code != "dsh_provider_error" || strings.Contains(history.Items[3].Error.Message, "private-provider") {
		t.Errorf("reopening lost the safe provider failure: %+v", history.Items[3].Error)
	}
	for _, endpoint := range []string{"/work", "/runs"} {
		var list struct{ Items []any }
		chatRequest(t, router, "GET", endpoint, "", 200, &list)
		if len(list.Items) != 0 {
			t.Fatalf("failure handling wrote %s", endpoint)
		}
	}
}

func TestDSHConversationLogsSummaryFailureAndKeepsReadReceipt(t *testing.T) {
	control := installFailingDSHConversationFixture(t)
	if err := os.WriteFile(control, []byte("summary_failure"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_TEST_MANAGER_DECISION", quotedDecision(t, map[string]any{
		"kind": "domain_action", "reply": "Check saved artifacts.", "operation_name": "list_artifacts", "operation_args": `{}`,
	}))
	logs := captureDSHLogs(t)
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: managerchat.NewNativeReasoner(nil), ApplyAction: managerchat.ApplyAction,
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	stop := runningChat(t, chat)
	request := sendTurn(t, router, "summary-failure", "Which tracked artifacts remain open?")
	turn := waitTurn(t, router, request.ID, "answered")
	stop()
	if turn.Action == nil || turn.Action.Name != "list_artifacts" || turn.Action.Status != "completed" ||
		!strings.Contains(turn.Reply, "remain unverified") || turn.Error != nil || turn.WorkID != "" || turn.RunID != "" {
		t.Fatalf("summary failure changed the read receipt or fallback: %+v", turn)
	}
	log := logs.String()
	if !strings.Contains(log, `"call":"summary"`) || !strings.Contains(log, `"code":"dsh_provider_error"`) ||
		!strings.Contains(log, `"turn_id":"`+request.ID+`"`) || strings.Contains(log, "private-provider-key") {
		t.Error("missing safe read summary diagnostic")
	}
}

func captureDSHLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	logs := new(bytes.Buffer)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

func TestDSHConversationClassifiesLocalFailures(t *testing.T) {
	for _, test := range []struct {
		mode, code, message string
	}{
		{"start", "dsh_start_failed", "could not start"},
		{"profile", "dsh_profile_unverified", "cannot be verified for tool-free conversation"},
		{"profile_exit", "dsh_process_exit", "exited with code 70"},
		{"timeout", "dsh_timeout", "did not finish in time"},
		{"wait_delay", "dsh_timeout", "did not close its output in time"},
		{"malformed", "dsh_process_exit", "exited with code 70"},
		{"untrusted", "dsh_process_exit", "exited with code 70"},
		{"conflicting", "dsh_process_exit", "exited with code 70"},
		{"different_exit", "dsh_process_exit", "exited with code 1"},
		{"missing", "dsh_invalid_response", "no valid conversation decision"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			control := installFailingDSHConversationFixture(t)
			if err := os.WriteFile(control, []byte(test.mode), 0600); err != nil {
				t.Fatal(err)
			}
			if test.mode == "start" {
				if err := os.WriteFile(os.Getenv("PMC_DSH_BIN"), []byte("#!/a-nonexistent-fixture-interpreter\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			if test.mode == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 300*time.Millisecond)
				defer cancel()
			}
			input := managerchat.ReasoningInput{Message: managerchat.Request{Profile: "dsh", Text: "Synthetic question."}}
			_, err := managerchat.NewNativeReasoner(nil).Decide(ctx, input)
			var failure *managerchat.Failure
			if !errors.As(err, &failure) || failure.Code != test.code || !strings.Contains(failure.Message, test.message) {
				t.Errorf("failure = %v (%+v), want %s / %q", err, failure, test.code, test.message)
			}
		})
	}
}

func installFailingDSHConversationFixture(t *testing.T) string {
	t.Helper()
	installDSHConversationFixture(t)
	installed, err := os.ReadFile(os.Getenv("PMC_DSH_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "dsh")
	success := binary + ".success"
	if err := os.WriteFile(success, installed, 0700); err != nil {
		t.Fatal(err)
	}
	control := binary + ".mode"
	t.Setenv("PMC_DSH_BIN", binary)
	t.Setenv("FIXTURE_DSH_FAILURE", control)
	t.Setenv("FIXTURE_DSH_SUCCESS", success)
	const fixture = `#!/bin/sh
mode=$(cat "$FIXTURE_DSH_FAILURE" 2>/dev/null)
case "$*" in
  *--dump-config*)
    case "$mode" in
      profile) printf 'private-provider-key\n'; exit 0 ;;
      profile_exit) printf 'PMC_CONVERSATION_ERROR "provider_error"\n'; exit 70 ;;
    esac
    exec "$FIXTURE_DSH_SUCCESS" "$@"
    ;;
esac
case "$mode" in
  '') exec "$FIXTURE_DSH_SUCCESS" "$@" ;;
  exit)
    printf 'PMC_CONVERSATION_ERROR "provider_error"\n' >&2
    printf 'private-provider-body\n'
    exit 70
    ;;
  signal) kill -TERM "$$" ;;
  provider)
    printf 'PMC_CONVERSATION_ERROR "provider_error"\n'
    printf 'private-provider-key\n' >&2
    exit 70
    ;;
  timeout) exec sleep 3 ;;
  wait_delay) sleep 3 & exit 0 ;;
  malformed) printf 'PMC_CONVERSATION_ERROR {"code":"provider_error"}\n'; exit 70 ;;
  untrusted) printf 'PMC_CONVERSATION_ERROR "private-provider-key"\n'; exit 70 ;;
  conflicting) printf 'PMC_CONVERSATION_ERROR "provider_error"\nPMC_CONVERSATION "response"\n'; exit 70 ;;
  different_exit) printf 'PMC_CONVERSATION_ERROR "provider_error"\n'; exit 1 ;;
  missing) printf 'private-provider-body\n'; exit 0 ;;
  summary_failure)
    input="$FIXTURE_DSH_FAILURE.input"
    cat > "$input"
    if grep -q 'operation_result' "$input"; then
      printf 'PMC_CONVERSATION_ERROR "provider_error"\n'
      printf 'private-provider-key\n' >&2
      exit 70
    fi
    exec "$FIXTURE_DSH_SUCCESS" "$@" < "$input"
    ;;
esac
`
	if err := os.WriteFile(binary, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	return control
}
