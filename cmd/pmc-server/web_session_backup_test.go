package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// Exercise the same credentials at a fixed public origin across restarts and restores.
func TestWorkspaceBackupDoesNotRestoreBrowserLogin(t *testing.T) {
	dir := t.TempDir()
	source, backup := filepath.Join(dir, "source.db"), filepath.Join(dir, "backup.db")
	const origin = "https://pmc.example"
	const token = "backup-test-token"
	const proof = "a80cb9c58955d1d76d212a0747388c7b"
	var cookie *http.Cookie
	request := func(database, method, path string) *httptest.ResponseRecorder {
		t.Helper()
		db, err := platform.Open(database, webSessionMigration)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := serverHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), nil, token, db)
		req := httptest.NewRequest(method, origin+path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("X-PMC-Web", proof)
		if cookie != nil {
			req.AddCookie(cookie)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	login := request(source, http.MethodPost, "/api/v1/web-session")
	if login.Code != http.StatusNoContent || len(login.Result().Cookies()) != 1 {
		t.Fatalf("session login returned HTTP %d", login.Code)
	}
	cookie = login.Result().Cookies()[0]
	if err := platform.Backup(t.Context(), source, backup); err != nil {
		t.Fatal(err)
	}
	if got := request(source, http.MethodGet, "/api/v1/healthz").Code; got != http.StatusOK {
		t.Errorf("session on the restarted source returned %d", got)
	}
	if got := request(backup, http.MethodGet, "/api/v1/healthz").Code; got != http.StatusUnauthorized {
		t.Errorf("session on the restored backup returned %d", got)
	}
}
