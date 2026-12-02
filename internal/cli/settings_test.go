package cli_test

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/localconfig"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/observer"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func settingsServer(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"PMC_SERVER", "PMC_EXECUTION_CONTEXT", "PMC_FEISHU_ENABLED", "PMC_FEISHU_APP_ID", "PMC_FEISHU_APP_SECRET", "PMC_GITLAB_URL", "PMC_GERRIT_URL"} {
		t.Setenv(key, "")
	}
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_MANAGER_SLOTS", "3")
	const auth = "local-settings-test-token"
	t.Setenv("PMC_API_TOKEN", auth)
	path := filepath.Join(t.TempDir(), "pmc.db")
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration, observer.Migration,
		execution.ConcurrencyMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := localconfig.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	scm, err := observer.NewPreferences(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := scm.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	chat, err := feishu.NewPreferences(store)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route("/api/v1", func(api chi.Router) {
		scm.Register(api)
		chat.Register(api)
		execution.Register(api, db)
	})
	srv := httptest.NewServer(platform.Protect(r, auth))
	t.Cleanup(srv.Close)
	return srv.URL
}

func settingsCall(t *testing.T, server, input string, expected int, args ...string) string {
	t.Helper()
	code, output, logs := invoke(t, input, append([]string{"--server", server, "--json"}, args...)...)
	if code != expected || logs != "" || !json.Valid([]byte(output)) {
		t.Fatalf("%v: exit=%d, expected=%d, stdout=%q, stderr=%q", args, code, expected, output, logs)
	}
	return output
}

func requireSettingsOutput(t *testing.T, output string, snippets ...string) {
	t.Helper()
	for _, snippet := range snippets {
		if !strings.Contains(output, snippet) {
			t.Fatalf("expected %q in CLI output %q", snippet, output)
		}
	}
}

func TestSCMSettingsCLIUsesServerPreferencesAndKeepsTransportChecks(t *testing.T) {
	server := settingsServer(t)
	call := func(input string, expected int, args ...string) string {
		t.Helper()
		return settingsCall(t, server, input, expected, append([]string{"settings", "scm"}, args...)...)
	}
	get := call("", 0, "get")
	requireSettingsOutput(t, get, `"saved":null`, `"restart_required":false`)
	request := `{"gitlab":{"enabled":true,"url":"https://gitlab.example.test","projects":"team/project"},"activity_window":"36h"}`
	requireSettingsOutput(t, call(request, 0, "set", "--input", "-"), `"saved_mode":"saved"`, `"restart_required":true`)
	requireSettingsOutput(t, call("", 2, "set"), "--input is required")
	requireSettingsOutput(t, call("", 0, "get"), `"projects":"team/project"`, `"activity_window":"36h"`)
	requireSettingsOutput(t, call(`{"gitlab":{"enabled":true,"url":"http://gitlab.example.test"}}`, 1, "set", "--input", "-"), "requires HTTPS outside loopback")
	requireSettingsOutput(t, call(`{}`, 0, "test", "--input", "-"), `"provider":"gitlab"`, `"provider":"gerrit"`, `"status":"disabled"`)
	requireSettingsOutput(t, call("", 0, "clear"), `"saved":null`, `"restart_required":false`)
}

func TestFeishuSettingsCLIPassesCredentialsByInputAndOmitsThemFromResponses(t *testing.T) {
	server := settingsServer(t)
	const secret = "synthetic-feishu-settings-secret"
	path := filepath.Join(t.TempDir(), "feishu.json")
	if err := os.WriteFile(path, []byte(`{"enabled":true,"app_id":"cli_test_fixture","app_secret":"`+secret+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(input string, expected int, args ...string) string {
		t.Helper()
		output := settingsCall(t, server, input, expected, append([]string{"settings", "feishu"}, args...)...)
		if strings.Contains(output, secret) || strings.Contains(output, `"app_secret":`) {
			t.Fatal("Feishu settings CLI wrote a credential field or credential value")
		}
		return output
	}
	requireSettingsOutput(t, call("", 0, "get"), `"restart_required":false`)
	requireSettingsOutput(t, call("", 0, "set", "--input", path), `"app_id":"cli_test_fixture"`, `"has_secret":true`, `"restart_required":true`)
	requireSettingsOutput(t, call("", 0, "get"), `"has_secret":true`)
	requireSettingsOutput(t, call(`{"enabled":true,"`+secret+`":true}`, 1, "set", "--input", "-"), `"code":"invalid_feishu_settings"`)
	requireSettingsOutput(t, call("", 2, "set", "--app-secret="+secret), "unknown option --app-secret")
	requireSettingsOutput(t, call("", 0, "clear"), `"has_secret":false`)
	requireSettingsOutput(t, call(`{"app_id":"cli_test_fixture"}`, 1, "test", "--input", "-"), `"code":"app_secret_required"`)
}

func TestRuntimeConcurrencyCLILeavesManagerSlotsAndRevisionRulesOnServer(t *testing.T) {
	server := settingsServer(t)
	call := func(input string, expected int, args ...string) string {
		t.Helper()
		return settingsCall(t, server, input, expected, append([]string{"runtime", "concurrency"}, args...)...)
	}
	requireSettingsOutput(t, call("", 0, "get"), `"manager":3`, `"revision":0`)
	requireSettingsOutput(t, call("", 0, "update", "--work", "7", "--urgent", "2", "--revision", "0"), `"work":7`, `"urgent":2`, `"manager":3`, `"revision":1`)
	requireSettingsOutput(t, call(`{"work":8,"urgent":2,"revision":0}`, 1, "update", "--input", "-"), `"code":"revision_conflict"`, `"current":{"work":7`)
	requireSettingsOutput(t, call(`{"work":8,"urgent":3,"revision":1,"manager":40}`, 1, "update", "--input", "-"), `"code":"invalid_json"`)
	requireSettingsOutput(t, call("", 0, "get"), `"work":7`, `"manager":3`, `"revision":1`)
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	requireSettingsOutput(t, call("", 1, "update", "--work", "8", "--urgent", "2", "--revision", "1"), `"code":"runtime_disabled"`)
}
