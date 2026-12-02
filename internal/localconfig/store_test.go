package localconfig_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/localconfig"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestSettingsPreserveIndependentSectionsAcrossReopenAndRemoval(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pmc.db")
	store := reopen(t, dbPath)
	if got, err := store.ReadSCM(); err != nil || got != nil {
		t.Fatalf("a fresh database should use environment fallback, error=%v", err)
	}
	scm := &localconfig.SCM{GitLab: localconfig.Source{Enabled: true, URL: "https://gitlab.example.invalid"}, WatchInterval: "1m"}
	if err := store.SaveSCM(scm); err != nil {
		t.Fatal(err)
	}
	feishu := &localconfig.Feishu{Enabled: true, AppID: "cli_fixture", AppSecret: "synthetic-secret"}
	if err := store.SaveFeishu(feishu); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dbPath + ".integrations.json")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("settings file permissions are %o, want 0600", info.Mode().Perm())
	}

	store = reopen(t, dbPath)
	gotSCM, err := store.ReadSCM()
	if err != nil || gotSCM == nil || *gotSCM != *scm {
		t.Fatalf("SCM settings did not survive saving Feishu and reopening, error=%v", err)
	}
	gotSCM.GitLab.Enabled = false
	gotSCM, err = store.ReadSCM()
	if err != nil || gotSCM == nil || !gotSCM.GitLab.Enabled {
		t.Fatalf("changes to the returned SCM value escaped into storage, error=%v", err)
	}
	if err := store.SaveSCM(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadSCM(); err != nil || got != nil {
		t.Fatalf("removing SCM settings should restore environment fallback, error=%v", err)
	}
	if got, err := store.ReadFeishu(); err != nil || got == nil || *got != *feishu {
		t.Fatalf("removing SCM settings disturbed Feishu, error=%v", err)
	}
	if err := store.SaveFeishu(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadFeishu(); err != nil || got != nil {
		t.Fatalf("removing Feishu settings should restore environment fallback, error=%v", err)
	}
}

func TestConcurrentSettingsSavesAcrossHandlesKeepBothSections(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pmc.db")
	scm, feishu := reopen(t, dbPath), reopen(t, dbPath)
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		results <- scm.SaveSCM(&localconfig.SCM{TerminalInterval: "30m"})
	}()
	go func() {
		<-start
		results <- feishu.SaveFeishu(&localconfig.Feishu{AppID: "cli_fixture"})
	}()
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got, err := scm.ReadSCM(); err != nil || got == nil || got.TerminalInterval != "30m" {
		t.Fatalf("concurrent Feishu save lost SCM, error=%v", err)
	}
	if got, err := feishu.ReadFeishu(); err != nil || got == nil || got.AppID != "cli_fixture" {
		t.Fatalf("concurrent SCM save lost Feishu, error=%v", err)
	}
}

func TestSQLiteBackupOmitsLocalSettings(t *testing.T) {
	dir := t.TempDir()
	dbPath, backup := filepath.Join(dir, "pmc.db"), filepath.Join(dir, "backup.db")
	db, err := platform.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := reopen(t, dbPath)
	const secret = "synthetic-feishu-backup-check"
	if err := store.SaveFeishu(&localconfig.Feishu{Enabled: true, AppID: "cli_fixture", AppSecret: secret}); err != nil {
		t.Fatal(err)
	}
	if err := platform.Backup(context.Background(), dbPath, backup); err != nil {
		t.Fatal(err)
	}
	if got, err := reopen(t, backup).ReadFeishu(); err != nil || got != nil {
		t.Fatalf("restored database unexpectedly acquired local settings, error=%v", err)
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatal("SQLite backup contains the local Feishu secret")
	}
}

func TestInvalidLocalConfigDoesNotEchoContents(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pmc.db")
	const secret = "synthetic-feishu-invalid-check"
	fixture := []byte(`{"feishu":{"app_secret":"` + secret + `","enabled":true},"scm":12}`)
	if err := os.WriteFile(dbPath+".integrations.json", fixture, 0600); err != nil {
		t.Fatal(err)
	}
	store := reopen(t, dbPath)
	if got, err := store.ReadSCM(); got != nil || err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("an invalid SCM section should return a safe error, got %v", err)
	}
	if got, err := store.ReadFeishu(); err != nil || got == nil || got.AppSecret != secret {
		t.Fatalf("invalid SCM settings blocked Feishu, error=%v", err)
	}
	if err := store.SaveFeishu(&localconfig.Feishu{AppSecret: "replacement"}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadSCM(); got != nil || err == nil {
		t.Fatalf("saving Feishu should preserve the existing SCM section, error=%v", err)
	}
}

func reopen(t *testing.T, path string) *localconfig.Store {
	t.Helper()
	store, err := localconfig.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return store
}
