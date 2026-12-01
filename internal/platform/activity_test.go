package platform_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

func TestActivityCategoriesPageBackwardPastUnrelatedChanges(t *testing.T) {
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	entries := [][2]string{
		{"update.highlight", "old-highlight"}, {"artifact.ci", "old-check"},
		{"verification.recorded", "verified"}, {"update.decision", "manager-decision"},
		{"update.highlight", "recent-highlight"},
	}
	for _, entry := range entries {
		if err := platform.Activity(ctx, tx, entry[0], entry[1], entry[1]); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 110; i++ {
		if err := platform.Activity(ctx, tx, "work.updated", "background-work", "Unrelated edit"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	platform.Register(r, db)
	get := func(path string) ([]string, string) {
		t.Helper()
		res := httptest.NewRecorder()
		r.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", path, res.Code, res.Body)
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
		var ids []string
		for _, item := range data.Items {
			ids = append(ids, item.ObjectID)
		}
		return ids, data.Next
	}
	items, next := get("/activity?order=desc&category=results&limit=2")
	if len(items) != 2 || items[0] != "recent-highlight" || items[1] != "verified" || next == "" {
		t.Fatalf("unexpected results page: %v, next %q", items, next)
	}
	items, next = get("/activity?order=desc&category=results&limit=2&cursor=" + next)
	if len(items) != 1 || items[0] != "old-highlight" || next != "" {
		t.Fatalf("older highlight missing: %v, next %q", items, next)
	}
	for _, tc := range []struct{ category, want string }{{"external", "old-check"}, {"operations", "manager-decision"}} {
		items, _ = get("/activity?order=desc&category=" + tc.category)
		if !slices.Contains(items, tc.want) {
			t.Fatalf("%s missing %s: %v", tc.category, tc.want, items)
		}
	}
}
