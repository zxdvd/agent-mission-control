package observer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/localconfig"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func preferencesFixture(t *testing.T) (*localconfig.Store, *sql.DB) {
	t.Helper()
	for _, provider := range []string{"GITLAB", "GERRIT"} {
		for _, suffix := range []string{"URL", "USER", "PROJECTS", "SSH_ALIAS", "TRANSPORT", "TOKEN", "DISCOVERY"} {
			t.Setenv("PMC_"+provider+"_"+suffix, "")
		}
	}
	for _, name := range []string{"PMC_GLAB_BIN", "PMC_GITLAB_EXPLICIT_ENDPOINT", "PMC_SSH_BIN", "PMC_SCM_DISCOVERY_INTERVAL", "PMC_SCM_WATCH_INTERVAL", "PMC_SCM_TERMINAL_INTERVAL", "PMC_SCM_HISTORY"} {
		t.Setenv(name, "")
	}
	path := filepath.Join(t.TempDir(), "pmc.db")
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration, Migration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := localconfig.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return store, db
}

func preferencesRoutes(t *testing.T, store *localconfig.Store, db *sql.DB) http.Handler {
	t.Helper()
	p, err := NewPreferences(store)
	if err == nil {
		err = p.Apply(context.Background(), db)
	}
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	ledger.Register(router, db)
	p.Register(router)
	return router
}

func TestSCMPreferencesSaveAndDeleteRequireRestart(t *testing.T) {
	store, db := preferencesFixture(t)
	if err := store.SaveFeishu(&localconfig.Feishu{Enabled: true, AppID: "test-app", AppSecret: "test-only"}); err != nil {
		t.Fatal(err)
	}
	baseline := func() {
		t.Setenv("PMC_GITLAB_URL", "http://old.example.test")
		t.Setenv("PMC_GITLAB_USER", "env-user")
		t.Setenv("PMC_GITLAB_TOKEN", "http-token-fixture")
		t.Setenv("PMC_GITLAB_TRANSPORT", "http")
		t.Setenv("PMC_GITLAB_EXPLICIT_ENDPOINT", "")
		t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "19m")
	}
	baseline()
	t.Setenv("PMC_GLAB_BIN", preferencesExecutable(t, "exit 1"))
	h := preferencesRoutes(t, store, db)
	var value preferencesResponse
	request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &value)
	if value.Saved != nil || value.ActiveMode != "environment" || value.RestartRequired ||
		value.Active.GitLab.URL != "http://old.example.test" || value.Sources[0].Transport != "http" {
		t.Fatalf("the original HTTP environment was not preserved: %+v", value)
	}
	body := `{"gitlab":{"enabled":true,"url":" https://NEW.example.test/ ","user":"new-user","projects":"one, two"},"watch_interval":"2m","terminal_interval":"32m"}`
	request(t, h, http.MethodPut, "/settings/scm", body, http.StatusOK, &value)
	if value.Saved == nil || !value.RestartRequired || value.ActiveMode != "environment" || value.SavedMode != "saved" ||
		value.Active.GitLab.User != "env-user" || value.Saved.GitLab.Projects != "one,two" ||
		os.Getenv("PMC_GITLAB_TRANSPORT") != "http" {
		t.Fatalf("saving did not stage the draft without replacing the running source: %+v", value)
	}
	request(t, h, http.MethodPut, "/settings/scm", `{"watch_interval":"0s"}`, http.StatusBadRequest, nil)
	request(t, h, http.MethodPut, "/settings/scm", `{"gitlab":{"enabled":true,"url":"http://another.example.test"}}`, http.StatusBadRequest, nil)
	request(t, h, http.MethodPut, "/settings/scm", `{"gitlab":{"url":"https://u:SENSITIVE@example.test"}}`, http.StatusBadRequest, nil)
	request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &value)
	if value.Saved == nil || value.Saved.GitLab.URL != "https://new.example.test" {
		t.Fatalf("invalid input replaced the valid staged configuration: %+v", value)
	}

	h = preferencesRoutes(t, store, db)
	request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &value)
	if value.ActiveMode != "saved" || value.RestartRequired || value.Active.GitLab.User != "new-user" ||
		value.Active.DiscoveryInterval != "19m" || value.Active.WatchInterval != "2m" || value.Active.TerminalInterval != "32m" ||
		value.Sources[0].Transport != "glab" || value.Sources[1].Status != "disabled" ||
		!loadSource("gitlab").adapter.glabExplicitEndpoint {
		t.Fatalf("restart did not activate the draft with its original environment fallbacks: %+v", value)
	}

	request(t, h, http.MethodDelete, "/settings/scm", "", http.StatusOK, &value)
	if value.Saved != nil || value.ActiveMode != "saved" || value.SavedMode != "environment" || !value.RestartRequired ||
		os.Getenv("PMC_GITLAB_USER") != "new-user" {
		t.Fatalf("delete unexpectedly changed the running source: %+v", value)
	}
	feishu, err := store.ReadFeishu()
	if err != nil || feishu == nil || feishu.AppID != "test-app" || feishu.AppSecret != "test-only" {
		t.Fatal("SCM restart settings changed an unrelated integration")
	}

	baseline() // A fresh process inherits the original environment from the launcher.
	h = preferencesRoutes(t, store, db)
	request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &value)
	if value.ActiveMode != "environment" || value.RestartRequired || value.Active.GitLab.User != "env-user" ||
		value.Sources[0].Transport != "http" || os.Getenv("PMC_GITLAB_TOKEN") != "http-token-fixture" {
		t.Fatalf("clearing the override did not restore legacy settings after restart: %+v", value)
	}
}

func TestSCMActivityWindowInheritsEnvironmentAndAppliesOnRestart(t *testing.T) {
	store, db := preferencesFixture(t)
	h := preferencesRoutes(t, store, db)
	var result preferencesResponse
	read := func() {
		t.Helper()
		result = preferencesResponse{}
		request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &result)
	}
	read()
	if window, err := time.ParseDuration(result.Active.ActivityWindow); err != nil || window != 60*24*time.Hour ||
		loadService(db).settings.history != window {
		t.Fatalf("active preferences and Discovery should default to 60 days: %+v", result)
	}

	// Existing saved sections do not have an activity_window; retain their environment fallback.
	t.Setenv("PMC_SCM_HISTORY", "90m")
	if err := store.SaveSCM(&localconfig.SCM{WatchInterval: "2m"}); err != nil {
		t.Fatal(err)
	}
	h = preferencesRoutes(t, store, db)
	read()
	if result.Saved == nil || result.Saved.ActivityWindow != "" || result.Active.ActivityWindow != "90m" ||
		result.EnvironmentActivityWindow != "90m" || loadService(db).settings.history != 90*time.Minute {
		t.Fatalf("legacy settings lost the sub-day fallback: %+v", result)
	}

	request(t, h, http.MethodPut, "/settings/scm", `{"activity_window":"36h"}`, http.StatusOK, nil)
	request(t, h, http.MethodPut, "/settings/scm", `{"activity_window":"0h"}`, http.StatusBadRequest, nil)
	request(t, h, http.MethodPut, "/settings/scm", `{"activity_window":"-1h"}`, http.StatusBadRequest, nil)
	read()
	if result.Saved == nil || result.Saved.ActivityWindow != "36h" || !result.RestartRequired ||
		result.Active.ActivityWindow != "90m" || loadService(db).settings.history != 90*time.Minute {
		t.Fatalf("saved window must take effect only after restart: %+v", result)
	}

	h = preferencesRoutes(t, store, db)
	read()
	if result.RestartRequired || result.Active.ActivityWindow != "36h" || result.EnvironmentActivityWindow != "90m" ||
		loadService(db).settings.history != 36*time.Hour || platform.SCMActivityWindow() != 36*time.Hour {
		t.Fatalf("configured window did not take effect across consumers after restart: %+v", result)
	}
	request(t, h, http.MethodDelete, "/settings/scm", "", http.StatusOK, nil)
	read()
	if !result.RestartRequired || result.Saved != nil || result.EnvironmentActivityWindow != "90m" ||
		loadService(db).settings.history != 36*time.Hour {
		t.Fatalf("clearing the override mutated the current process window: %+v", result)
	}
	t.Setenv("PMC_SCM_HISTORY", "90m") // Restore the launching environment, as a fresh process would.
	h = preferencesRoutes(t, store, db)
	read()
	if result.RestartRequired || result.Active.ActivityWindow != "90m" || loadService(db).settings.history != 90*time.Minute {
		t.Fatalf("environment window did not take effect after restart: %+v", result)
	}
}

func TestSCMPreferencesProtectsLegacyURLAndTestsEachSourceIndependently(t *testing.T) {
	store, db := preferencesFixture(t)
	t.Setenv("PMC_GITLAB_URL", "https://legacy:secret-from-url@legacy.example.test/?token=secret-query")
	t.Setenv("PMC_GITLAB_TOKEN", "secret-from-http-env")
	t.Setenv("PMC_GERRIT_TOKEN", "secret-from-gerrit-env")
	t.Setenv("PMC_GLAB_BIN", preferencesExecutable(t, `
case "$*" in
  'api --hostname new.example.test --method GET --include -- https://new.example.test/api/v4/user' |   'api --hostname 127.0.0.1 --method GET --include -- http://127.0.0.1:8105/api/v4/user') ;;
  *) exit 17 ;;
esac
[ -z "${PMC_GITLAB_TOKEN:-}${GITLAB_TOKEN:-}" ] || exit 18
printf 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{"id":4,"username":"logged-in"}'
`))
	t.Setenv("PMC_SSH_BIN", preferencesExecutable(t, `
[ -z "${PMC_GERRIT_TOKEN:-}" ] || exit 19
case "$*" in
  *' -- working-alias gerrit query --format=JSON --start 0 --all-reviewers '*)
    printf '%s\n' '{"type":"stats","rowCount":0,"moreChanges":false}' ;;
  *) printf '%s\n' 'sensitive local diagnostic' >&2; exit 21 ;;
esac
`))
	h := preferencesRoutes(t, store, db)
	var raw map[string]any
	request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &raw)
	body, _ := json.Marshal(raw)
	if strings.Contains(string(body), "secret-") {
		t.Fatalf("legacy environment secrets appeared in settings: %s", body)
	}
	if raw["sources"].([]any)[0].(map[string]any)["status"] != "misconfigured" ||
		raw["active"].(map[string]any)["gitlab"].(map[string]any)["url"] != "" {
		t.Fatalf("legacy invalid URL should be withheld with a diagnostic: %s", body)
	}

	var report struct{ Sources []connectionTestResult }
	request(t, h, http.MethodPost, "/settings/scm/test", `{
		"gitlab":{"enabled":true,"url":"https://new.example.test","user":"different-account"},
		"gerrit":{"enabled":true,"url":"https://review.example.test","ssh_alias":"failing-alias"}}`, http.StatusOK, &report)
	if len(report.Sources) != 2 || report.Sources[0].Status != "ok" || !report.Sources[0].AccountMismatch ||
		report.Sources[0].AuthenticatedUser != "logged-in" || report.Sources[1].Status != "error" ||
		strings.Contains(report.Sources[1].Message, "sensitive") {
		t.Fatalf("independent test results did not describe login mismatch and SSH failure safely: %+v", report)
	}
	report.Sources = nil
	request(t, h, http.MethodPost, "/settings/scm/test", `{
		"gitlab":{"enabled":true,"url":"https://u:secret-from-draft@example.test"},
		"gerrit":{"enabled":true,"url":"https://review.example.test","ssh_alias":"working-alias","user":"scoped","projects":"team/repo"}}`, http.StatusOK, &report)
	if report.Sources[0].Status != "error" || strings.Contains(report.Sources[0].Message, "secret-from-draft") ||
		report.Sources[0].Instance != "" || report.Sources[1].Status != "ok" || report.Sources[1].Message == "" {
		t.Fatalf("an invalid candidate interfered with the independent successful query: %+v", report)
	}
	report.Sources = nil
	request(t, h, http.MethodPost, "/settings/scm/test", `{"gitlab":{"enabled":true,"url":"http://plain.example.test"}}`, http.StatusOK, &report)
	if report.Sources[0].Status != "error" || !strings.Contains(report.Sources[0].Message, "HTTPS") || report.Sources[1].Status != "disabled" {
		t.Fatalf("test accepted plaintext transport outside loopback: %+v", report)
	}
	report.Sources = nil
	request(t, h, http.MethodPost, "/settings/scm/test", `{
		"gitlab":{"enabled":true,"url":"http://127.0.0.1:8105","user":"LOGGED-IN"}}`, http.StatusOK, &report)
	if report.Sources[0].Status != "ok" || report.Sources[0].AccountMismatch ||
		report.Sources[0].AuthenticatedUser != "logged-in" {
		t.Fatalf("local fixture or normalized account did not work: %+v", report)
	}
	if saved, err := store.ReadSCM(); err != nil || saved != nil || !strings.Contains(os.Getenv("PMC_GITLAB_URL"), "legacy.example.test") {
		t.Fatal("connection testing changed saved or active settings")
	}
	for _, table := range []string{"observer_refresh", "observer_discovery", "artifacts"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("connection testing changed %s: %d %v", table, count, err)
		}
	}
}

func TestSCMIntervalChangesRescheduleSuccessfulChecksAndPreserveRetry(t *testing.T) {
	store, db := preferencesFixture(t)
	t.Setenv("PMC_GITLAB_URL", "https://example.test")
	t.Setenv("PMC_GITLAB_USER", "scope")
	t.Setenv("PMC_GLAB_BIN", preferencesExecutable(t, "exit 1"))
	stamp := time.Now().UTC().Add(-15 * time.Minute)
	oldNext := timestamp(stamp.Add(time.Hour))
	checked := timestamp(stamp)
	nexts := map[string]string{}
	t.Setenv("PMC_GITLAB_TRANSPORT", "glab")
	svc := loadService(db)
	discoveryKey := svc.sources[0].key(svc.settings.history)
	if _, err := db.Exec(`INSERT INTO observer_discovery (source_key,cursor,checked_at,last_success_at,next_attempt_at) VALUES (?,?,?,?,?)`,
		discoveryKey, "cursor-kept", checked, checked, oldNext); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, merge, listed, syncStatus string
		delay                           time.Duration
		queued                          bool
		failures                        int
	}{
		{"open", "open", "", "synced", 2 * time.Minute, false, 0},
		{"terminal", "merged", "", "synced", 32 * time.Minute, false, 0},
		{"reopened", "closed", "open", "synced", 2 * time.Minute, false, 0},
		{"legacy_conflict", "closed", "open", "error", 2 * time.Minute, false, 0},
		{"manual", "open", "", "synced", time.Hour, true, 0},
		{"failed", "open", "", "error", time.Hour, false, 1},
	} {
		blob := fmt.Sprintf(`{"merge":%q}`, tc.merge)
		if tc.listed != "" {
			blob = fmt.Sprintf(`{"merge":%q,"discovered_merge":%q,"discovered_merge_updated_at":%q}`, tc.merge, tc.listed, checked)
		}
		detailAt := timestamp(stamp.Add(-time.Minute))
		if _, err := db.Exec(`INSERT INTO artifacts (id,kind,canonical_key,uri,title,sync_status,snapshot_json,external_updated_at,checked_at,created_at,updated_at)
			VALUES (?,'gitlab_mr',?,?,?,?,?,?,?,?,?)`, tc.name, tc.name, "https://example.test", tc.name, tc.syncStatus, blob, detailAt, checked, checked, checked); err != nil {
			t.Fatal(err)
		}
		queued := ""
		if tc.queued {
			queued = checked
		}
		if _, err := db.Exec(`INSERT INTO observer_refresh (artifact_id,queued_at,failures,next_attempt_at) VALUES (?,?,?,?)`,
			tc.name, queued, tc.failures, oldNext); err != nil {
			t.Fatal(err)
		}
		nexts[tc.name] = timestamp(stamp.Add(tc.delay))
	}
	draft := &localconfig.SCM{
		GitLab:            localconfig.Source{Enabled: true, URL: "https://example.test", User: "scope"},
		DiscoveryInterval: "6m", WatchInterval: "2m", TerminalInterval: "32m",
	}
	if err := store.SaveSCM(draft); err != nil {
		t.Fatal(err)
	}
	for boot := 0; boot < 2; boot++ {
		h := preferencesRoutes(t, store, db)
		var status preferencesResponse
		request(t, h, http.MethodGet, "/settings/scm", "", http.StatusOK, &status)
		if source := status.Sources[0]; source.Cursor != "cursor-kept" || source.CheckedAt != checked ||
			source.LastSuccessAt != checked || source.NextAttemptAt != timestamp(stamp.Add(6*time.Minute)) {
			t.Fatalf("boot %d discarded Discovery checkpoint or reset it from wall time: %+v", boot, source)
		}
		for id, wanted := range nexts {
			var actual string
			if err := db.QueryRow(`SELECT next_attempt_at FROM observer_refresh WHERE artifact_id=?`, id).Scan(&actual); err != nil || actual != wanted {
				t.Fatalf("boot %d watch next attempt for %s: got %s (%v), want %s", boot, id, actual, err, wanted)
			}
		}
	}
}

func preferencesExecutable(t *testing.T, program string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+program), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
