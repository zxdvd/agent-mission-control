package platform_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestBackupRestoresDurableActivity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	db, err := platform.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.Activity(ctx, tx, "work.created", "work_backup", "Created backed-up work"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.db")
	if err := platform.Backup(ctx, path, backup); err != nil {
		t.Fatal(err)
	}
	if err := platform.Backup(ctx, path, backup); err == nil {
		t.Fatal("backup should preserve an existing destination")
	}
	copy, err := platform.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	pending, err := platform.RestorePending(ctx, copy)
	if err != nil || !pending {
		t.Fatalf("restored backup should hold runtime after opening: pending=%v, err=%v", pending, err)
	}
	if err := platform.ConfirmRestore(ctx, copy); err != nil {
		t.Fatal(err)
	}
	pending, err = platform.RestorePending(ctx, copy)
	if err != nil || pending {
		t.Fatalf("confirmation should resume runtime: pending=%v, err=%v", pending, err)
	}
	r := chi.NewRouter()
	platform.Register(r, copy)
	res := httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/activity", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"object_id":"work_backup"`) {
		t.Fatalf("restored GET /activity returned %d: %s", res.Code, res.Body)
	}
}
