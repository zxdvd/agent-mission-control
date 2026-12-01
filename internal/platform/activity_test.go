package platform_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestActivityCursorResumesAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	for _, object := range []string{"work_first", "work_second"} {
		db, err := platform.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx := platform.WithActor(context.Background(), "manager")
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := platform.Activity(ctx, tx, "work.created", object, "Created work"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	db, err := platform.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	platform.Register(r, db)
	res := httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/activity?cursor=1&actor=manager", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("GET /activity returned %d: %s", res.Code, res.Body)
	}
	var data struct {
		Items []struct {
			ObjectID string `json:"object_id"`
		} `json:"items"`
		Next string `json:"next_cursor"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Items) != 1 || data.Items[0].ObjectID != "work_second" || data.Next != "2" {
		t.Fatalf("GET /activity returned unexpected page: %s", res.Body)
	}
}
