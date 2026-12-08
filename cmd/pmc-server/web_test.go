package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestSupersededWorkerCannotSubmitWritesWithItsEarlierCredential(t *testing.T) {
	db, err := platform.Open(filepath.Join(t.TempDir(), "steering.db"), execution.Migration, managerchat.Migration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	token := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	for _, statement := range []string{
		"INSERT INTO runs(id,scope,role,status,context_hash,created_at,updated_at) VALUES('R_old','work:W_test','worker','running',?,'today','today')",
		"INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,'R_old',1)",
		"UPDATE runs SET context_hash='' WHERE context_hash=?",
		"UPDATE runs SET context_hash='another-attempt',attempt=2 WHERE id=(SELECT run_id FROM run_contexts WHERE hash=?)",
	} {
		if _, err := db.Exec(statement, hash); err != nil {
			t.Fatal(err)
		}
	}
	handler := attributeExecution(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	for _, route := range []string{"/api/v1/updates", "/api/v1/work/W_test/dependencies", "/api/v1/manager/chat/messages"} {
		request := httptest.NewRequest(http.MethodPost, route, nil)
		request.Header.Set(execution.Header, token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "stale_execution_context") {
			t.Fatalf("superseded credential %s: %d %s", route, response.Code, response.Body.String())
		}
		request.Header.Del(execution.Header)
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusAccepted {
			t.Fatalf("operator request rejected: %d", response.Code)
		}
	}
}

func TestWebShellAndAssetsKeepAPIAndHealthProtected(t *testing.T) {
	dir := t.TempDir()
	writeWebFile(t, dir, "index.html", "<!doctype html><title>PMC Web</title>")
	writeWebFile(t, dir, "assets/app-1234abcD.js", "export {}")
	databasePath := filepath.Join(t.TempDir(), "pmc.db")
	db, err := platform.Open(databasePath, ledger.Migration, mission.Migration, execution.Migration, execution.ProjectDispatchMigration,
		managerchat.Migration, managerchat.ProjectReceiptMigration, managerchat.DomainReceiptMigration, webSessionMigration, managerchat.DisplayReplyMigration, managerchat.ReplyRefsMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	site, err := openWeb(dir)
	if err != nil {
		t.Fatal(err)
	}
	preferences, err := loadIntegrationPreferences(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	handler := serverHandler(router(db, false, feishu.New(db, nil), preferences, managerchat.New(db, managerchat.Config{})), site, "test-token", db)

	for _, tc := range []struct {
		name, method, route, token string
		status                     int
		body, cache                string
	}{
		{"home", "GET", "/", "", 200, "PMC Web", "no-cache"},
		{"deep link", "GET", "/work/work_12", "", 200, "PMC Web", "no-cache"},
		{"hashed asset", "GET", "/assets/app-1234abcD.js", "", 200, "export {}", "immutable"},
		{"asset head", "HEAD", "/assets/app-1234abcD.js", "", 200, "", "immutable"},
		{"SCM settings test auth", "POST", "/api/v1/settings/scm/test", "", 401, "unauthorized", "no-store"},
		{"Feishu settings write auth", "PUT", "/api/v1/settings/feishu", "", 401, "unauthorized", "no-store"},
		{"Feishu settings", "GET", "/api/v1/settings/feishu", "test-token", 200, `"restart_required":false`, "no-store"},
		{"Feishu pairing auth", "POST", "/api/v1/feishu/pairing", "", 401, "unauthorized", "no-store"},
		{"Manager conversation read auth", "GET", "/api/v1/manager/chat", "", 401, "unauthorized", "no-store"},
		{"Manager conversation write auth", "POST", "/api/v1/manager/chat/messages", "", 401, "unauthorized", "no-store"},
		{"Manager conversation history", "GET", "/api/v1/manager/chat", "test-token", 200, `"items":[]`, "no-store"},
		{"api auth", "GET", "/api/v1/healthz", "", 401, "unauthorized", "no-store"},
		{"health auth", "GET", "/healthz", "", 401, "unauthorized", "no-store"},
		{"known api", "GET", "/api/v1/healthz", "test-token", 200, `"status":"ok"`, "no-store"},
		{"unknown api", "GET", "/api/future/path", "test-token", 404, `"code":"not_found"`, "no-store"},
		{"mutating browser route", "POST", "/work/work_12", "", 401, "unauthorized", "no-store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1:8080"+tc.route, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status || !strings.Contains(res.Header().Get("Cache-Control"), tc.cache) || !strings.Contains(res.Body.String(), tc.body) {
				t.Fatalf("%s %s returned %d, cache %q and body %s", tc.method, tc.route, res.Code, res.Header().Get("Cache-Control"), res.Body)
			}
			if tc.method == http.MethodHead && res.Body.Len() != 0 {
				t.Fatalf("HEAD returned a body: %s", res.Body)
			}
		})
	}
	for _, request := range []struct{ method, path, body string }{
		{"PUT", "/api/v1/settings/feishu", `{"enabled":false}`},
		{"POST", "/api/v1/manager/chat/messages", `{"request_id":"cross-origin","text":"Test"}`},
	} {
		req := httptest.NewRequest(request.method, "http://127.0.0.1"+request.path, strings.NewReader(request.body))
		req.Header.Set("Origin", "https://other.example.invalid")
		req.Header.Set("Authorization", "Bearer test-token")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "cross_origin") {
			t.Fatalf("cross-origin %s %s: status %d", request.method, request.path, res.Code)
		}
	}
	for _, path := range []string{"messages", "attentions/AT_test/advice"} {
		worker := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/manager/chat/"+path, strings.NewReader(`{"request_id":"worker","text":"Create a record"}`))
		worker.Header.Set("Authorization", "Bearer test-token")
		worker.Header.Set(execution.Header, "worker-execution-context")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, worker)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "operator_required") {
			t.Fatalf("execution-context client reached operator chat: %d %s", response.Code, response.Body.String())
		}
	}
}

func TestWebFileLookupCannotExposeOutsideOrNonBuildFiles(t *testing.T) {
	dir := t.TempDir()
	writeWebFile(t, dir, "index.html", "PMC Web")
	writeWebFile(t, dir, "secret.db", "private")
	writeWebFile(t, dir, "assets/.secret.js", "private")
	writeWebFile(t, dir, "assets/source.js.map", "private")
	outside := t.TempDir()
	writeWebFile(t, outside, "external.js", "private")
	if err := os.Symlink(filepath.Join(outside, "external.js"), filepath.Join(dir, "assets", "external.js")); err != nil {
		t.Fatal(err)
	}
	site, err := openWeb(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/assets", "/assets/", "/assets/missing.js", "/assets/source.js.map", "/secret.db", "/assets/%2e%2e/secret.db", "/assets/.secret.js", "/assets/external.js"} {
		res := httptest.NewRecorder()
		site.ServeHTTP(res, httptest.NewRequest(http.MethodGet, route, nil))
		if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), "private") {
			t.Fatalf("GET %s returned %d: %s", route, res.Code, res.Body)
		}
	}
}

func TestWebDirectoryDetectionAndExplicitMissing(t *testing.T) {
	t.Chdir(t.TempDir())
	if site, err := openWeb(""); err != nil || site != nil {
		t.Fatalf("expected optional UI to be disabled: site %v, error %v", site, err)
	}
	if err := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--db", "pmc.db", "--web-dir", "missing"}); err == nil || !strings.Contains(err.Error(), "web directory") {
		t.Fatalf("expected explicit missing directory error, got %v", err)
	}
	if _, err := os.Stat("pmc.db"); !os.IsNotExist(err) {
		t.Fatalf("startup with invalid web path touched the database: %v", err)
	}
	writeWebFile(t, "web/dist", "index.html", "first build")
	site, err := openWeb("")
	if err != nil || site == nil {
		t.Fatalf("expected automatic web directory: site %v, error %v", site, err)
	}
	if err := os.Rename("web/dist", "web/prior"); err != nil {
		t.Fatal(err)
	}
	writeWebFile(t, "web/dist", "index.html", "second build")
	res := httptest.NewRecorder()
	site.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/", nil))
	if res.Code != http.StatusOK || res.Body.String() != "second build" {
		t.Fatalf("updated build returned %d: %s", res.Code, res.Body)
	}
}

func writeWebFile(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), fs.FileMode(0600)); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerMilestoneUsesOriginalExecutionIdentity(t *testing.T) {
	db, err := platform.Open(filepath.Join(t.TempDir(), "reports.db"), ledger.Migration, mission.Migration, execution.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration, managerchat.Migration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	token := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	if _, err = db.Exec(`INSERT INTO work_items(id,title,status,created_at,updated_at) VALUES('W_sample','Sample','open','','')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,status,context_hash,created_at,updated_at) VALUES('R_sample','work','W_sample','work:W_sample','worker','running',?,'','')`, hash); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,'R_sample',1)`, hash); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Use(attributeExecution(db))
	mission.Register(r, db)
	for _, tc := range []struct {
		body, credential string
		status           int
	}{
		{`{"kind":"execution_progress","summary":"Checked the sample","actor":"external label"}`, token, 201},
		{`{"kind":"execution_progress","summary":"Another sample","target_type":"work","target_id":"W_other"}`, token, 400},
		{`{"kind":"execution_progress","summary":"Sample","actor":"external label","target_type":"work","target_id":"W_sample"}`, "expired", 400},
	} {
		req := httptest.NewRequest("POST", "/updates", strings.NewReader(tc.body))
		req.Header.Set(execution.Header, tc.credential)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		if tc.status == 201 {
			var got struct {
				Actor  string
				Run    string `json:"run_id"`
				Target string `json:"target_id"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Actor != "R_sample" || got.Run != "R_sample" || got.Target != "W_sample" {
				t.Fatal(got, err)
			}
		}
	}
}
