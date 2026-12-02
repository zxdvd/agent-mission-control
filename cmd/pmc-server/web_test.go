package main

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestWebShellAndAssetsKeepAPIAndHealthProtected(t *testing.T) {
	dir := t.TempDir()
	writeWebFile(t, dir, "index.html", "<!doctype html><title>PMC Web</title>")
	writeWebFile(t, dir, "assets/app-1234abcD.js", "export {}")
	databasePath := filepath.Join(t.TempDir(), "pmc.db")
	db, err := platform.Open(databasePath)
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
	handler := serverHandler(router(db, false, feishu.New(db, nil), preferences), site, "test-token")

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
	req := httptest.NewRequest("PUT", "http://127.0.0.1/api/v1/settings/feishu", strings.NewReader(`{"enabled":false}`))
	req.Header.Set("Origin", "https://other.example.invalid")
	req.Header.Set("Authorization", "Bearer test-token")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "cross_origin") {
		t.Fatalf("cross-origin settings change: status %d", res.Code)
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
