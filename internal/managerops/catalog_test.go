package managerops

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestPrepareRejectsUnregisteredOperationsAndUnboundArguments(t *testing.T) {
	for _, input := range []Input{
		{Name: "https://example.invalid"},
		{Name: "get_work", Path: map[string]string{"id": "../settings/feishu"}},
		{Name: "get_work", Path: map[string]string{"id": "W_valid%2F.."}},
		{Name: "get_work", Path: map[string]string{"id": "W_good", "other": "W_bad"}},
		{Name: "list_delivery", Query: map[string]string{"unexpected": "text"}},
		{Name: "list_delivery", Query: map[string]string{"q": "reference https://example.org?private_token=bad"}},
		{Name: "update_work", Path: map[string]string{"id": "W_good"}, Body: json.RawMessage(`{"status":"open","unknown":"sensitive literal"}`)},
		{Name: "list_plans", Body: json.RawMessage(`{"q":"term"}`)},
		{Name: "create_verification", Body: json.RawMessage(`{"kind":"test","verdict":"passed","summary":"report","details":{"token":"sensitive literal"}}`)},
		{Name: "create_artifact", Body: json.RawMessage(`{"uri":"https://user:secret@example.invalid?token=xyz"}`)},
	} {
		_, target, body, err := Prepare(input)
		if err == nil || target != "" || body != nil || strings.Contains(err.Error(), "sensitive literal") {
			t.Fatalf("unsafe input retained for %q: target=%q body=%q err=%v", input.Name, target, body, err)
		}
	}
}

func TestPrepareUsesRegisteredPathsAndSchemas(t *testing.T) {
	op, route, body, err := Prepare(Input{
		Name: "update_plan_entry", Path: map[string]string{"id": "P_first", "entryID": "PE_second"},
		Body: json.RawMessage(`{"status":"committed","expected_revision":1}`),
	})
	if err != nil || op.Method != "PATCH" || route != "/api/v1/plans/P_first/entries/PE_second" || string(body) != `{"expected_revision":1,"status":"committed"}` {
		t.Fatalf("unexpected plan entry request: %s %s %s %v", op.Method, route, body, err)
	}
	_, route, _, err = Prepare(Input{
		Name: "list_delivery", Query: map[string]string{"q": "hello & success", "view": "ready", "limit": "20"},
	})
	if err != nil || route != "/api/v1/delivery?limit=20&q=hello+%26+success&view=ready" {
		t.Fatalf("unexpected delivery query: %s %v", route, err)
	}
	for _, body := range []string{
		`[{"id":"A_test","expected_revision":2,"hidden":true}]`,
		`{"items":[{"id":"A_test","expected_revision":2,"hidden":true}]}`,
	} {
		_, _, _, err := Prepare(Input{Name: "batch_update_artifacts", Body: json.RawMessage(body)})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestSecureOperationsNeverPrepareSecretsOrNewDestinations(t *testing.T) {
	requests := []struct {
		name string
		body string
		form string
	}{
		{"save_feishu_settings", `{"enabled":true,"app_secret":"never save this"}`, SecureFeishuSettings},
		{"test_feishu_settings", `{"App_Secret":"never save this"}`, SecureFeishuSettings},
		{"create_feishu_pairing", `{"label":"Chat"}`, SecureFeishuPairing},
		{"test_scm_settings", `{"gitlab":{"enabled":true,"url":"https://arbitrary.example/"}}`, SecureSCMSettings},
		{"save_scm_settings", `{"gerrit":{"enabled":true,"ssh_alias":"some-host"}}`, SecureSCMSettings},
	}
	for _, request := range requests {
		op, route, body, err := Prepare(Input{Name: request.name, Body: json.RawMessage(request.body)})
		if !errors.Is(err, ErrSecureForm) || op.SecureForm != request.form || route != "" || body != nil {
			t.Errorf("secure form required for %s: %s %s %q %v", request.name, op.SecureForm, route, body, err)
		}
	}
	if _, route, _, err := Prepare(Input{Name: "test_feishu_settings", Body: json.RawMessage(`{"app_id":"existing-app"}`)}); err != nil || route != "/api/v1/settings/feishu/test" {
		t.Fatalf("could not use existing app credentials: %s %v", route, err)
	}
}

func TestSCMDraftKeepsConfiguredDestinations(t *testing.T) {
	settings := []byte(`{"active":{"gitlab":{"url":"https://active.example","enabled":true}},"saved":{"gitlab":{"url":"https://saved.example","enabled":true},"gerrit":{"enabled":true,"url":"https://another.example","ssh_alias":"configured"},"terminal_interval":"5m"},"secret":"omitted"}`)
	body, err := WithSCMDraft([]byte(`{"gitlab":{"projects":"group/repo"},"watch_interval":"10m"}`), settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"https://saved.example", "https://another.example", "group/repo", "configured", "5m", "10m"} {
		if !strings.Contains(string(body), value) {
			t.Errorf("SCM draft missing %q: %s", value, body)
		}
	}
	for _, value := range []string{"https://active.example", "omitted"} {
		if strings.Contains(string(body), value) {
			t.Errorf("SCM draft contains %q: %s", value, body)
		}
	}
	_, err = WithSCMDraft([]byte(`{"gerrit":{"enabled":true}}`), []byte(`{"active":{}}`))
	if !errors.Is(err, ErrSecureForm) {
		t.Fatalf("undefined destination did not require a secure form: %v", err)
	}
}

func TestRedactDropsPrivateOperationValues(t *testing.T) {
	op, _ := Lookup("create_feishu_pairing")
	data, err := Redact(op, []byte(`{"code":"single-use-code","command":"/pmc pair single-use-code","expires_at":"tomorrow","items":[{"app_secret":"private","has_secret":true,"uri":"https://user:private@example.org/path?token=leak&label=kept","attach":"local command","error":"private runtime output","last_error":"private observer output","summary":"visit https://example.org/refs#access_token=hidden for more"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"single-use-code", "private", "leak", "local command", "app_secret", "hidden"} {
		if strings.Contains(string(data), value) {
			t.Errorf("private value %q retained: %s", value, data)
		}
	}
	for _, value := range []string{"tomorrow", "has_secret", "https://example.org/path?label=kept"} {
		if !strings.Contains(string(data), value) {
			t.Errorf("public value %q lost: %s", value, data)
		}
	}
}

func TestRedactRetainsStructuredStatusInsteadOfDiagnostics(t *testing.T) {
	op, _ := Lookup("test_scm_settings")
	data, err := Redact(op, []byte(`{"sources":[{"provider":"gerrit","status":"error","message":"provider raw output"},{"provider":"gitlab","status":"ok","authenticated_user":"account"}],"items":[{"ok":false,"error":{"code":"conflict","message":"private batch output"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "raw output") || strings.Contains(string(data), "private batch output") {
		t.Fatalf("raw diagnostics escaped redaction: %s", data)
	}
	for _, value := range []string{"conflict", "status", "account", "gerrit"} {
		if !strings.Contains(string(data), value) {
			t.Errorf("safe diagnostic %q missing: %s", value, data)
		}
	}
}

func TestCreateScheduleAcceptsOneLinkedGitLabMerge(t *testing.T) {
	input := Input{Name: "create_schedule", Body: json.RawMessage(`{"target_kind":"work","target":"W_release","when_gitlab_merged":"A_review"}`)}
	op, route, _, err := Prepare(input)
	if err != nil || op.Method != "POST" || route != "/api/v1/schedules" {
		t.Fatalf("cannot schedule a merge follow-up: %s %s %v", op.Method, route, err)
	}
}
