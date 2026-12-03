package execution_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func approveTestLauncher(t *testing.T, entry string) {
	t.Helper()
	approved, err := json.Marshal(map[string]string{"lab": entry})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", string(approved))
}

func TestWorkerLauncherBoundAtAdmission(t *testing.T) {
	_, router, dir := projectCWDRouter(t)
	entry := filepath.Join(dir, "approved-wrapper")
	putLaunchFixture(t, entry, "#!/bin/sh\nexit 0\n")
	approveTestLauncher(t, entry)
	const preset = `{"id":"alternate","profile":"codex","model":"shared-model","launcher":"lab"}`
	const native = `{"id":"native","profile":"codex","model":"shared-model"}`
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[`+preset+","+native+`],"defaults":{"worker":"alternate","manager":"native"}}`, "", 200)
	run := request(t, router, "POST", "/runs", `{"prompt":"Use the Worker default"}`, "", 202)
	selection := run["model_selection"].(map[string]any)
	if selection["launcher"] != "lab" || selection["launcher_binding"] == nil {
		t.Fatalf("missing approved selection: %v", selection)
	}
	for _, body := range []string{`{"model":"shared-model","prompt":"Bare model"}`, `{"role":"manager","prompt":"Default Manager"}`} {
		n := request(t, router, "POST", "/runs", body, "", 202)["model_selection"].(map[string]any)
		if n["preset_id"] != "native" || n["launcher"] != nil {
			t.Fatalf("native selection used a Worker launcher: %v", n)
		}
	}
	request(t, router, "POST", "/runs", `{"role":"manager","model_preset":"alternate","prompt":"Manager"}`, "", 400)
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	got := request(t, router, "GET", "/runs/"+run["id"].(string), "", "", 200)
	if got["model_selection"].(map[string]any)["launcher_binding"] != selection["launcher_binding"] || !strings.Contains(got["waiting"].(map[string]any)["message"].(string), "launcher") {
		t.Fatalf("queued Run lost its binding or missing-launcher reason: %v", got)
	}
}

func TestActiveManagerScheduleKeepsAUsablePurpose(t *testing.T) {
	db, router, _ := projectCWDRouter(t)
	approveTestLauncher(t, os.Getenv("PMC_CODEX_BIN"))
	request(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"due-review","role":"manager","profile":"codex","model_role":"reviewer","prompt":"Scheduled review","at":"2001-01-01T00:00:00Z"}`, "", 201)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"review","profile":"codex","model":"shared","launcher":"lab"}],"defaults":{"reviewer":"review"}}`, "", 409)
	id := request(t, router, "POST", "/runs", `{"prompt":"Unrelated Worker"}`, "", 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		due := request(t, router, "GET", "/runs?target=due-review", "", "", 200)["items"].([]any)
		return len(due) > 0 && request(t, router, "GET", "/runs/"+id, "", "", 200)["status"] == "running"
	})
}

func TestWorkerLauncherRequiresHostApprovalAndStaysWorkerOnly(t *testing.T) {
	_, router, _ := projectCWDRouter(t)
	approveTestLauncher(t, os.Getenv("PMC_CODEX_BIN"))
	for _, alias := range []string{"/bin/true", "https://example.test/entry", "lab --flag", "unregistered"} {
		projectCWDRequest(t, router, "PATCH", "/settings/models", map[string]any{"revision": 0, "presets": []map[string]string{{"id": "p", "profile": "codex", "model": "m", "launcher": alias}}}, 400)
	}
	const catalog = `"presets":[{"id":"p","profile":"codex","model":"m","launcher":"lab"}]`
	request(t, router, "PATCH", "/settings/models", `{"revision":0,`+catalog+`,"defaults":{"manager":"p"}}`, "", 400)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,`+catalog+`}`, "", 200)
	request(t, router, "POST", "/runs", `{"model":"m","prompt":"Bare model requires a native entry"}`, "", 400)
	schedule := request(t, router, "POST", "/schedules", `{"role":"worker","model_preset":"p","prompt":"Check","after":"1h"}`, "", 201)
	projectCWDRequest(t, router, "PATCH", "/schedules/"+schedule["id"].(string), map[string]any{"revision": schedule["revision"], "role": "manager"}, 400)
}

func TestRetriedWorkerKeepsItsFrozenLauncher(t *testing.T) {
	db, router, dir := projectCWDRouter(t)
	entry := filepath.Join(dir, "worker-wrapper")
	putLaunchFixture(t, entry, `#!/bin/sh
printf '%s' "$PMC_EXECUTION_CONTEXT" > "$PMC_CWD_FIXTURE/$PMC_CWD_FIXTURE_RUN.context"
`)
	approveTestLauncher(t, entry)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"wrapped","profile":"codex","model":"same","launcher":"lab"}]}`, "", 200)
	work := request(t, router, "POST", "/work", `{"title":"Retry synthetic work"}`, "", 201)["id"].(string)
	run := projectCWDRequest(t, router, "POST", "/runs", map[string]any{"target_kind": "work", "target": work, "prompt": "Check", "model_preset": "wrapped"}, 202)
	id := run["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool { return request(t, router, "GET", "/runs/"+id, "", "", 200)["status"] == "running" })
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"presets":[{"id":"wrapped","profile":"codex","model":"same"}]}`, "", 200)
	request(t, router, "POST", "/runs/"+id+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", 200)
	waitFor(t, func() bool {
		for _, item := range request(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any) {
			retry := item.(map[string]any)
			if retry["id"] == id || retry["status"] != "running" {
				continue
			}
			selection := retry["model_selection"].(map[string]any)
			if selection["launcher"] != "lab" || selection["launcher_binding"] != run["model_selection"].(map[string]any)["launcher_binding"] {
				t.Fatalf("retry lost binding: %v", retry)
			}
			return true
		}
		return false
	})
}
