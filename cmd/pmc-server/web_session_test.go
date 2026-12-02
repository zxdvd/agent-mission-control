package main

import (
	"database/sql"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const (
	browserToken = "service-token"
	browserProof = "6045650b81664d2aaa0e4f1443b49e5b"
	otherProof   = "03bf5b18b15c4181b8386476b68338bd"
)

func TestBrowserSessionAuthenticatesWithoutRetainingTheBearer(t *testing.T) {
	db := openWebSessionTestDatabase(t, filepath.Join(t.TempDir(), "pmc.db"))
	t.Cleanup(func() { db.Close() })
	server := httptest.NewTLSServer(newWebSessionTestHandler(db))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)

	login := sendWebRequest(t, client, http.MethodPost, server.URL+"/api/v1/web-session", server.URL, browserProof, browserToken)
	cookies := login.Cookies()
	if login.StatusCode != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("session exchange returned %d with %d cookies", login.StatusCode, len(cookies))
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.Domain != "" || cookie.SameSite != http.SameSiteStrictMode ||
		cookie.Value == "" || cookie.Value == browserToken || !cookie.Expires.IsZero() || cookie.MaxAge != 0 {
		t.Fatalf("incorrect browser session cookie attributes: HttpOnly=%t Secure=%t Domain=%q SameSite=%d", cookie.HttpOnly, cookie.Secure, cookie.Domain, cookie.SameSite)
	}

	api := sendWebRequest(t, client, http.MethodGet, server.URL+"/api/v1/healthz", "", browserProof, "")
	if api.StatusCode != http.StatusOK || api.Header.Get("X-PMC-Web-Session") != "active" {
		t.Fatalf("session API request returned %d with session header %q", api.StatusCode, api.Header.Get("X-PMC-Web-Session"))
	}
}

func TestBrowserSessionWorksThroughAnHTTPUpstreamOfAnHTTPSProxy(t *testing.T) {
	db := openWebSessionTestDatabase(t, filepath.Join(t.TempDir(), "pmc.db"))
	t.Cleanup(func() { db.Close() })
	handler := newWebSessionTestHandler(db)
	const upstream = "http://pmc.example.test:8443"
	const origin = "https://pmc.example.test:8443"
	login := httptest.NewRequest(http.MethodPost, upstream+"/api/v1/web-session", nil)
	login.RemoteAddr = "10.2.0.15:54321"
	login.Header.Set("Origin", origin)
	login.Header.Set("X-PMC-Web-Origin", origin)
	login.Header.Set("Authorization", "Bearer "+browserToken)
	login.Header.Set("X-PMC-Web", browserProof)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, login)
	cookies := response.Result().Cookies()
	if response.Code != http.StatusNoContent || len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("HTTPS proxy login returned %d with %d cookies", response.Code, len(cookies))
	}

	read := httptest.NewRequest(http.MethodGet, upstream+"/api/v1/healthz", nil)
	read.RemoteAddr = login.RemoteAddr
	read.Header.Set("X-PMC-Web-Origin", origin)
	read.Header.Set("X-PMC-Web", browserProof)
	read.AddCookie(cookies[0])
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, read)
	if response.Code != http.StatusOK || response.Header().Get("X-PMC-Web-Session") != "active" {
		t.Fatalf("HTTPS proxy session read returned %d, session header %q", response.Code, response.Header().Get("X-PMC-Web-Session"))
	}

	read.Header.Set("X-PMC-Web-Origin", "https://pmc.example.test:9443")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, read)
	if response.Code != http.StatusForbidden {
		t.Fatalf("unrelated HTTPS origin returned %d", response.Code)
	}
}

func TestBrowserSessionKeepsPortOriginAndBearerBoundaries(t *testing.T) {
	db := openWebSessionTestDatabase(t, filepath.Join(t.TempDir(), "pmc.db"))
	t.Cleanup(func() { db.Close() })
	handler := newWebSessionTestHandler(db)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	otherServer := httptest.NewServer(handler)
	t.Cleanup(otherServer.Close)
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	login := sendWebRequest(t, client, http.MethodPost, server.URL+"/api/v1/web-session", server.URL, browserProof, browserToken)
	if login.StatusCode != http.StatusNoContent {
		t.Fatalf("session exchange returned %d", login.StatusCode)
	}
	for _, tc := range []struct {
		name, method, target, origin, proof, token string
		status                                     int
	}{
		{"cookie alone", "GET", server.URL, "", "", "", http.StatusUnauthorized},
		{"different browser proof", "GET", server.URL, "", otherProof, "", http.StatusUnauthorized},
		{"invalid bearer with session", "GET", server.URL, "", browserProof, "invalid", http.StatusUnauthorized},
		{"CLI bearer", "GET", server.URL, "", "", browserToken, http.StatusOK},
		{"cross-port replay", "GET", otherServer.URL, "", browserProof, "", http.StatusUnauthorized},
		{"foreign mutation", "POST", server.URL, otherServer.URL, browserProof, "", http.StatusForbidden},
		{"foreign preflight", "OPTIONS", server.URL, otherServer.URL, "", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := sendWebRequest(t, client, tc.method, tc.target+"/api/v1/healthz", tc.origin, tc.proof, tc.token)
			if resp.StatusCode != tc.status || resp.Header.Get("X-PMC-Web-Session") != "" || resp.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("request returned %d, session header %q, CORS origin %q", resp.StatusCode, resp.Header.Get("X-PMC-Web-Session"), resp.Header.Get("Access-Control-Allow-Origin"))
			}
		})
	}
	// A browser can be logged in to both ports at once despite cookies sharing a host.
	secondLogin := sendWebRequest(t, client, http.MethodPost, otherServer.URL+"/api/v1/web-session", otherServer.URL, otherProof, browserToken)
	if secondLogin.StatusCode != http.StatusNoContent {
		t.Fatalf("second session exchange returned %d", secondLogin.StatusCode)
	}
	for url, proof := range map[string]string{server.URL: browserProof, otherServer.URL: otherProof} {
		resp := sendWebRequest(t, client, http.MethodGet, url+"/api/v1/healthz", "", proof, "")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-PMC-Web-Session") != "active" {
			t.Fatalf("independent session returned %d at %s", resp.StatusCode, url)
		}
	}
}

func TestBrowserSessionSurvivesRestartAndSignOutRevokesItsCookie(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "pmc.db")
	db := openWebSessionTestDatabase(t, databasePath)
	const origin = "https://pmc.example.test"
	login := httptest.NewRequest(http.MethodPost, origin+"/api/v1/web-session", nil)
	login.Header.Set("Origin", origin)
	login.Header.Set("Authorization", "Bearer "+browserToken)
	login.Header.Set("X-PMC-Web", browserProof)
	response := httptest.NewRecorder()
	newWebSessionTestHandler(db).ServeHTTP(response, login)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cookies := response.Result().Cookies()
	if response.Code != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("login returned %d with %d cookies", response.Code, len(cookies))
	}

	db = openWebSessionTestDatabase(t, databasePath)
	t.Cleanup(func() { db.Close() })
	restarted := newWebSessionTestHandler(db)
	for _, tc := range []struct {
		method, path, proof string
		status              int
	}{
		{http.MethodGet, "/api/v1/healthz", browserProof, http.StatusOK},
		{http.MethodDelete, "/api/v1/web-session", otherProof, http.StatusUnauthorized},
		{http.MethodDelete, "/api/v1/web-session", browserProof, http.StatusNoContent},
		{http.MethodGet, "/api/v1/healthz", browserProof, http.StatusUnauthorized},
	} {
		request := httptest.NewRequest(tc.method, origin+tc.path, nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("X-PMC-Web", tc.proof)
		request.AddCookie(cookies[0])
		response := httptest.NewRecorder()
		restarted.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("%s %s returned %d, want %d", tc.method, tc.path, response.Code, tc.status)
		}
		if tc.status == http.StatusNoContent {
			cleared := response.Result().Cookies()
			if len(cleared) != 1 || cleared[0].Name != cookies[0].Name || cleared[0].MaxAge >= 0 {
				t.Fatal("sign out did not expire the browser session cookie")
			}
		}
	}
}

func openWebSessionTestDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := platform.Open(path, webSessionMigration)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func newWebSessionTestHandler(db *sql.DB) http.Handler {
	return serverHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), nil, browserToken, db)
}

func sendWebRequest(t *testing.T, client *http.Client, method, address, origin, proof, token string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if proof != "" {
		request.Header.Set("X-PMC-Web", proof)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	return response
}
