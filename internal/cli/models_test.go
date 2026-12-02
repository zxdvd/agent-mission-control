package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

type modelCommand struct {
	name, method, path, input, body string
	args                            []string
}

func checkModelCommands(t *testing.T, cases []modelCommand) {
	t.Helper()
	t.Setenv("PMC_SERVER", "")
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != tc.path {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if tc.body == "" {
					if len(body) != 0 {
						t.Errorf("unexpected request body %s", body)
					}
				} else {
					var got, want any
					if json.Unmarshal(body, &got) != nil || json.Unmarshal([]byte(tc.body), &want) != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("request body %s, want %s", body, tc.body)
					}
				}
				io.WriteString(w, `{"revision":3}`)
			}))
			defer server.Close()
			code, stdout, stderr := invoke(t, tc.input, append([]string{"--server", server.URL, "--json"}, tc.args...)...)
			if code != 0 || stdout != "{\"revision\":3}\n" || stderr != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}

func TestModelSettingsCLIReadsAndPatchesGuidanceAndCatalog(t *testing.T) {
	const catalog = `{"revision":2,"presets":[{"id":"review","profile":"codex","model":"fixture-review","effort":"high"}],"defaults":{"reviewer":"review"}}`
	checkModelCommands(t, []modelCommand{
		{name: "read settings", method: "GET", path: "/api/v1/settings/models", args: []string{"settings", "models", "get"}},
		{name: "write guidance only", method: "PATCH", path: "/api/v1/settings/models", body: `{"revision":2,"guidance":"常规任务用轻量模型"}`,
			args: []string{"settings", "models", "update", "--revision", "2", "--guidance", "常规任务用轻量模型"}},
		{name: "clear guidance only", method: "PATCH", path: "/api/v1/settings/models", body: `{"revision":2,"guidance":""}`,
			args: []string{"settings", "models", "update", "--revision", "2", "--guidance="}},
		{name: "catalog and role defaults", method: "PATCH", path: "/api/v1/settings/models", input: catalog, body: catalog,
			args: []string{"settings", "models", "update", "--input", "-"}},
	})
}

func TestModelSettingsCLIPartialUpdatesAndStaleRevisionsOnServer(t *testing.T) {
	server := settingsServer(t)
	call := func(input string, status int, args ...string) string {
		t.Helper()
		return settingsCall(t, server, input, status, append([]string{"settings", "models"}, args...)...)
	}
	requireSettingsOutput(t, call("", 0, "get"), `"revision":0`, `"presets":[]`)
	const guidance = "常规任务用轻量模型，独立审查用推理模型。"
	requireSettingsOutput(t, call("", 0, "update", "--revision", "0", "--guidance", guidance), `"revision":1`, guidance)
	const update = `{"revision":1,"presets":[{"id":"review","profile":"codex","model":"fixture-model","effort":"high"}],"defaults":{"reviewer":"review"}}`
	requireSettingsOutput(t, call(update, 0, "update", "--input", "-"), `"revision":2`, guidance, `"reviewer":"review"`)
	requireSettingsOutput(t, call("", 1, "update", "--revision", "1", "--guidance="), `"code":"revision_conflict"`)
	requireSettingsOutput(t, call("", 0, "get"), `"revision":2`, guidance)
	requireSettingsOutput(t, call("", 0, "update", "--revision", "2", "--guidance="), `"revision":3`, `"guidance":""`, `"reviewer":"review"`)
}

func TestExecutionCommandsSendModelSelectionAndScheduleClears(t *testing.T) {
	checkModelCommands(t, []modelCommand{
		{name: "review preset dispatch", method: "POST", path: "/api/v1/runs",
			body: `{"target":"W_local","target_kind":"work","model_preset":"review","model_reason":"Review a release","model_locked":true,"model_role":"reviewer"}`,
			args: []string{"run", "dispatch", "--work", "W_local", "--model-preset", "review", "--model-reason", "Review a release", "--model-locked", "--model-role", "reviewer"}},
		{name: "schedule a native model", method: "POST", path: "/api/v1/schedules",
			body: `{"target":"W_local","target_kind":"work","after":"30m","model":"fixture-review","model_effort":"high"}`,
			args: []string{"schedule", "add", "--work", "W_local", "--after", "30m", "--model", "fixture-review", "--model-effort", "high"}},
		{name: "clear schedule model fields", method: "PATCH", path: "/api/v1/schedules/S_local",
			body: `{"model":"","model_effort":"","model_preset":"","model_reason":"","model_locked":false,"model_role":""}`,
			args: []string{"schedule", "update", "S_local", "--model=", "--model-effort=", "--model-preset=", "--model-reason=", "--model-locked=false", "--model-role="}},
	})
}
