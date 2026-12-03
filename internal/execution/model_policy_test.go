package execution_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestModelPolicyGuidancePersistsWithoutConfiguringModels(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "policy.db")
	db, router := modelPolicyFixture(t, path)
	empty := request(t, router, "GET", "/settings/models", "", "", 200)
	if empty["revision"] != float64(0) || empty["guidance"] != "" ||
		len(empty["presets"].([]any)) != 0 || len(empty["defaults"].(map[string]any)) != 0 {
		t.Fatalf("a fresh workspace should have empty model policy: %v", empty)
	}
	saved := request(t, router, "PATCH", "/settings/models", `{"revision":0,"guidance":"Prefer a lower cost model for basic work.\nThe string gpt-synthetic is an example."}`, "", 200)
	if saved["revision"] != float64(1) || len(saved["presets"].([]any)) != 0 || len(saved["defaults"].(map[string]any)) != 0 {
		t.Fatalf("saving prose should not create any model presets or defaults: %v", saved)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, router = modelPolicyFixture(t, path)
	reloaded := request(t, router, "GET", "/settings/models", "", "", 200)
	if reloaded["guidance"] != saved["guidance"] || reloaded["revision"] != saved["revision"] {
		t.Fatalf("model guidance was not durable: saved %v reloaded %v", saved, reloaded)
	}
}

func TestModelPolicyPartialUpdatesAndRevisionConflict(t *testing.T) {
	_, router := modelPolicyFixture(t, filepath.Join(t.TempDir(), "policy.db"))
	const endpoint = "/settings/models"
	saved := request(t, router, "PATCH", endpoint, `{
		"revision":0,
		"presets":[{"id":"worker-high","profile":"codex","model":"gpt-example","effort":"high"},
			{"id":"manager-low","profile":"dsh","model":"deepseek-official:example","effort":"low"}],
		"defaults":{"worker":"worker-high","manager":"manager-low"}
	}`, "", 200)
	if saved["revision"] != float64(1) || len(saved["presets"].([]any)) != 2 {
		t.Fatalf("policy update lost the preset catalog: %v", saved)
	}
	update := request(t, router, "PATCH", endpoint, `{"revision":1,"guidance":"Select an approved preset when appropriate."}`, "", 200)
	if update["revision"] != float64(2) || update["defaults"].(map[string]any)["worker"] != "worker-high" ||
		len(update["presets"].([]any)) != 2 {
		t.Fatalf("guidance-only patch changed structured policy: %v", update)
	}
	stale := request(t, router, "PATCH", endpoint, `{"revision":1,"presets":[],"defaults":{}}`, "", 409)
	if stale["error"].(map[string]any)["code"] != "revision_conflict" || stale["current"].(map[string]any)["revision"] != float64(2) {
		t.Fatalf("stale update omitted the latest policy: %v", stale)
	}
	request(t, router, "PATCH", endpoint, `{"revision":2,"presets":[]}`, "", 400)
	cleared := request(t, router, "PATCH", endpoint, `{"revision":2,"guidance":"","presets":[],"defaults":{}}`, "", 200)
	if cleared["revision"] != float64(3) || cleared["guidance"] != "" || len(cleared["defaults"].(map[string]any)) != 0 ||
		len(cleared["presets"].([]any)) != 0 {
		t.Fatalf("clearing policy did not restore runtime-native defaults: %v", cleared)
	}
}

func TestModelPolicyConflictingEditorsCommitOnlyOneUpdate(t *testing.T) {
	_, router := modelPolicyFixture(t, filepath.Join(t.TempDir(), "policy.db"))
	begin := make(chan struct{})
	responses := make(chan int, 2)
	for _, guidance := range []string{"Prefer inexpensive models for routine work.", "Prefer thorough review of important changes."} {
		go func() {
			<-begin
			body, _ := json.Marshal(map[string]any{"revision": 0, "guidance": guidance})
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest("PATCH", "/settings/models", strings.NewReader(string(body))))
			responses <- recorder.Code
		}()
	}
	close(begin)
	codes := map[int]int{}
	for range 2 {
		codes[<-responses]++
	}
	if codes[http.StatusOK] != 1 || codes[http.StatusConflict] != 1 {
		t.Fatalf("exactly one concurrent writer should commit: %v", codes)
	}
	if current := request(t, router, "GET", "/settings/models", "", "", 200); current["revision"] != float64(1) {
		t.Fatalf("policy should have advanced only one revision: %v", current)
	}
}

func TestModelPolicyRejectsInvalidSelectorsAndOversizedGuidance(t *testing.T) {
	_, router := modelPolicyFixture(t, filepath.Join(t.TempDir(), "policy.db"))
	for _, body := range []string{
		`{"guidance":"revision required"}`,
		`{"revision":0,"presets":[{"id":"spaces in id","profile":"codex","model":"gpt-example"}]}`,
		`{"revision":0,"presets":[{"id":"repeated","profile":"codex","model":"gpt-a"},{"id":"repeated","profile":"codex","model":"gpt-b"}]}`,
		`{"revision":0,"presets":[{"id":"other","profile":"other","model":"gpt-example"}]}`,
		`{"revision":0,"presets":[{"id":"option","profile":"codex","model":"--config"}]}`,
		`{"revision":0,"presets":[{"id":"multi-line","profile":"codex","model":"gpt-example\nconfig"}]}`,
		`{"revision":0,"presets":[{"id":"effort","profile":"dsh","model":"deepseek-v4-pro","effort":"xhigh"}]}`,
		`{"revision":0,"defaults":{"reviewer":"missing"}}`,
		`{"revision":0,"guidance":"a\u0000b"}`,
	} {
		request(t, router, "PATCH", "/settings/models", body, "", 400)
	}
	body, err := json.Marshal(map[string]any{"revision": 0, "guidance": strings.Repeat("🧭", 4001)})
	if err != nil {
		t.Fatal(err)
	}
	request(t, router, "PATCH", "/settings/models", string(body), "", 400)
	body, err = json.Marshal(map[string]any{"revision": 0, "guidance": strings.Repeat("🧭", 4000)})
	if err != nil {
		t.Fatal(err)
	}
	request(t, router, "PATCH", "/settings/models", string(body), "", 200)
}

func TestModelPolicyMigrationKeepsLegacyQueuedRun(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "policy.db")
	before, err := platform.Open(path, execution.Migration, execution.ProjectDispatchMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = before.Close() })
	if _, err := before.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,prompt,status,created_at,updated_at)
		VALUES ('R_legacy','manager','default','manager:default','manager','Existing instruction','queued','','')`); err != nil {
		t.Fatal(err)
	}
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}
	_, router := modelPolicyFixture(t, path)
	row := request(t, router, "GET", "/runs/R_legacy", "", "", 200)
	if row["status"] != "queued" || row["prompt"] != "Existing instruction" || row["model_selection"] != nil || row["model_role"] != nil || row["model_preset"] != nil || row["model"] != nil {
		t.Fatalf("upgrading changed the pre-policy Run: %v", row)
	}
}

func modelPolicyFixture(t *testing.T, path string) (*sql.DB, http.Handler) {
	t.Helper()
	db, err := platform.Open(path, execution.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	router := chi.NewRouter()
	execution.Register(router, db)
	return db, router
}

func TestLegacyModelSettingsEditPreservesCustomPurposes(t *testing.T) {
	_, router := modelPolicyFixture(t, filepath.Join(t.TempDir(), "policy.db"))
	request(t, router, "PATCH", "/settings/models", `{"revision":0,
		"presets":[{"id":"small","profile":"codex","model":"fixture-small"}],
		"roles":[{"id":"copy-desk","preset_id":"small"},{"id":"night-reader","preset_id":"small"}]}`, "", 200)
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"defaults":{"reviewer":"small"}}`, "", 200)
	current := request(t, router, "GET", "/settings/models", "", "", 200)
	roles := current["roles"].([]any)
	if len(roles) != 2 || roles[1].(map[string]any)["id"] != "night-reader" {
		t.Fatal(current)
	}
	request(t, router, "PATCH", "/settings/models", `{"revision":2,"presets":[],"defaults":{}}`, "", 400)
}
