package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/localconfig"
)

func preferenceStore(t *testing.T) *localconfig.Store {
	t.Helper()
	store, err := localconfig.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func preferenceRouter(t *testing.T, store *localconfig.Store) (*Preferences, http.Handler) {
	t.Helper()
	prefs, err := NewPreferences(store)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	prefs.Register(r)
	return prefs, r
}

func preferenceCall(t *testing.T, r http.Handler, method, suffix, body string, status int) preferencesView {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/settings/feishu"+suffix, strings.NewReader(body)))
	if w.Code != status {
		t.Fatalf("%s %s returned %d, want %d", method, suffix, w.Code, status)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("settings response must not be cached")
	}
	if strings.Contains(w.Body.String(), "fixture-secret") || strings.Contains(w.Body.String(), "app_secret") && status == 200 {
		t.Fatal("response exposed a credential")
	}
	var result preferencesView
	if status == 200 && suffix == "" {
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
	}
	return result
}

func TestFeishuPreferencesRetainOnlyASavedSecretForTheSameApp(t *testing.T) {
	t.Setenv("PMC_FEISHU_ENABLED", "1")
	t.Setenv("PMC_FEISHU_APP_ID", "cli_env")
	t.Setenv("PMC_FEISHU_APP_SECRET", "fixture-secret-env")
	store := preferenceStore(t)
	prefs, r := preferenceRouter(t, store)
	envWire, err := prefs.Transport()
	if err != nil || envWire == nil {
		t.Fatalf("the existing environment should enable its transport: %v", err)
	}
	t.Setenv("PMC_FEISHU_APP_SECRET", "")
	envView := preferenceCall(t, r, "GET", "", "", 200)
	if envView.Source != "environment" || envView.SecretSaved || !envView.HasSecret || envView.Active.AppID != "cli_env" || envView.RestartRequired {
		t.Fatalf("incorrect existing environment state: %+v", envView)
	}
	preferenceCall(t, r, "PUT", "", `{"enabled":true,"app_id":"cli_env"}`, 400)
	if value, err := store.ReadFeishu(); err != nil || value != nil {
		t.Fatal("omission persisted an inherited secret")
	}
	disabled := preferenceCall(t, r, "PUT", "", `{"enabled":false}`, 200)
	if disabled.Enabled || disabled.HasSecret || !disabled.Active.Enabled || !disabled.RestartRequired {
		t.Fatalf("disable should be stored without copying env or restarting live wire: %+v", disabled)
	}
	saved := preferenceCall(t, r, "PUT", "", `{"enabled":true,"app_id":"cli_local","app_secret":"fixture-secret-local"}`, 200)
	if saved.Source != "local" || !saved.HasSecret || !saved.SecretSaved || saved.Active.AppID != "cli_env" {
		t.Fatalf("saved app replaced the live app before restart: %+v", saved)
	}
	preferenceCall(t, r, "PUT", "", `{"enabled":true,"app_id":"cli_different"}`, 400)
	preferenceCall(t, r, "PUT", "", `{"enabled":false,"app_id":"cli_local","app_secret":""}`, 200)
	if entry, err := store.ReadFeishu(); err != nil || entry == nil || entry.Enabled || entry.AppSecret != "fixture-secret-local" {
		t.Fatal("disabling the same saved app lost its saved credential")
	}
	cleared := preferenceCall(t, r, "DELETE", "", "", 200)
	if cleared.Source != "environment" || cleared.SecretSaved || cleared.Active.AppID != "cli_env" || cleared.RestartRequired {
		t.Fatalf("clear did not restore the launch configuration: %+v", cleared)
	}
	if after, err := prefs.Transport(); err != nil || after != envWire {
		t.Fatal("an edit created a duplicate transport")
	}
}

func TestFeishuPreferencesSerializeSecretRotationAgainstBlankEdit(t *testing.T) {
	t.Setenv("PMC_FEISHU_ENABLED", "")
	t.Setenv("PMC_FEISHU_APP_ID", "")
	t.Setenv("PMC_FEISHU_APP_SECRET", "")
	store := preferenceStore(t)
	_, r := preferenceRouter(t, store)
	preferenceCall(t, r, "PUT", "", `{"enabled":true,"app_id":"cli_original","app_secret":"fixture-secret-old"}`, 200)

	start := make(chan struct{})
	results := make(chan int, 2)
	var workers sync.WaitGroup
	for _, payload := range []string{
		`{"enabled":true,"app_id":"cli_original"}`,
		`{"enabled":true,"app_id":"cli_rotated","app_secret":"fixture-secret-new"}`,
	} {
		workers.Add(1)
		go func(body string) {
			defer workers.Done()
			<-start
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("PUT", "/settings/feishu", strings.NewReader(body)))
			results <- w.Code
		}(payload)
	}
	close(start)
	workers.Wait()
	close(results)
	for status := range results {
		if status != 200 && status != 400 {
			t.Fatalf("unexpected competing settings-edit status %d", status)
		}
	}
	entry, err := store.ReadFeishu()
	if err != nil || entry == nil || entry.AppID != "cli_rotated" || entry.AppSecret != "fixture-secret-new" {
		t.Fatal("a blank edit revived an older app's secret after rotation")
	}
}

func TestMalformedLaunchEnvironmentStillNeedsRestartAfterLocalRepair(t *testing.T) {
	t.Setenv("PMC_FEISHU_ENABLED", "invalid")
	t.Setenv("PMC_FEISHU_APP_ID", "")
	t.Setenv("PMC_FEISHU_APP_SECRET", "")
	store := preferenceStore(t)
	prefs, r := preferenceRouter(t, store)
	if transport, err := prefs.Transport(); transport != nil || err == nil {
		t.Fatal("malformed legacy env should not create a transport")
	}
	fixed := preferenceCall(t, r, "PUT", "", `{"enabled":false,"app_id":""}`, 200)
	if !fixed.RestartRequired || fixed.Active.Enabled || fixed.Source != "local" {
		t.Fatalf("the saved repair was not shown as pending restart: %+v", fixed)
	}
	prefs, r = preferenceRouter(t, store)
	if transport, err := prefs.Transport(); transport != nil || err != nil {
		t.Fatalf("disabled saved settings should supersede malformed env: %v", err)
	}
	reverted := preferenceCall(t, r, "DELETE", "", "", 200)
	if !reverted.RestartRequired || reverted.Source != "environment" {
		t.Fatalf("clearing the local override did not reflect the upcoming restart: %+v", reverted)
	}
}

func TestFeishuCredentialRequestsDoNotEchoMalformedInput(t *testing.T) {
	t.Setenv("PMC_FEISHU_ENABLED", "")
	t.Setenv("PMC_FEISHU_APP_ID", "")
	t.Setenv("PMC_FEISHU_APP_SECRET", "")
	_, r := preferenceRouter(t, preferenceStore(t))
	for _, input := range []struct{ method, path, body string }{
		{"PUT", "", `{"enabled":true,"fixture-secret-unknown-key":"abc"}`},
		{"PUT", "", `{"enabled":"fixture-secret-malformed","app_id":"cli_fixture"}`},
		{"POST", "/test", `{"app_id":"cli_fixture","app_secret":{"bad_field":"fixture-secret-bad-type"}}`},
		{"POST", "/test", `{"app_id":"cli_fixture"}`},
	} {
		preferenceCall(t, r, input.method, input.path, input.body, 400)
	}
}

func TestOfficialCredentialCheckUsesOnlyTheTenantTokenRequest(t *testing.T) {
	requests := make(chan string, 5)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		var data map[string]string
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data["app_id"] != "cli_fixture" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch data["app_secret"] {
		case "fixture-secret-success":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"fixture-secret-token"}`))
		case "fixture-secret-missing":
			_, _ = w.Write([]byte(`{"code":0}`))
		case "fixture-secret-rejected":
			_, _ = w.Write([]byte(`{"code":987,"msg":"fixture-secret-upstream-description"}`))
		case "fixture-secret-rate":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer fixture.Close()

	for _, item := range []struct {
		secret string
		want   error
	}{
		{"fixture-secret-success", nil}, {"fixture-secret-missing", errCredentialCheck},
		{"fixture-secret-rejected", errCredentialRejected}, {"fixture-secret-rate", errCredentialCheck},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		got := validateCredentials(ctx, fixture.URL, fixture.Client(), localconfig.Feishu{AppID: "cli_fixture", AppSecret: item.secret})
		cancel()
		if !errors.Is(got, item.want) || (got != nil && bytes.Contains([]byte(got.Error()), []byte("fixture-secret"))) {
			t.Fatalf("credential check misclassified provider outcome: %v", got)
		}
		if path := <-requests; path != "POST "+credentialPath {
			t.Fatalf("validation attempted a non-credential operation: %s", path)
		}
	}
}

func TestCredentialCheckDoesNotFollowARedirectWithTheSecret(t *testing.T) {
	hits := make(chan struct{}, 1)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := validateCredentials(ctx, origin.URL, feishuHTTPClient(), localconfig.Feishu{
		AppID: "cli_fixture", AppSecret: "fixture-secret",
	})
	if !errors.Is(err, errCredentialCheck) {
		t.Fatalf("redirect should leave credentials unverified: %v", err)
	}
	select {
	case <-hits:
		t.Fatal("credential request followed a redirect")
	default:
	}
}
