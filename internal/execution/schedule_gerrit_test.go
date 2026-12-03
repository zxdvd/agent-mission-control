package execution_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGerritWaitRejectsContradictoryMergeDates(t *testing.T) {
	const (
		uri   = "https://gerrit.example.test/c/team/repo/+/82"
		key   = "gerrit:https://gerrit.example.test/82"
		scope = "test-gerrit-watch"
	)
	path := filepath.Join(t.TempDir(), "pmc.db")
	open := func() (*sql.DB, http.Handler) {
		db, _ := openGitLabWaitFixture(t, path, execution.GerritMergeWaitMigration)
		router := chi.NewRouter()
		ledger.Register(router, db)
		execution.Register(router, db, execution.WatchMatchers{Gerrit: func(u, k, project, s string) bool {
			return u == uri && k == key && project == "team/repo" && s == scope
		}})
		return db, router
	}
	db, router := open()
	work := request(t, router, "POST", "/work", `{"title":"Read the merge receipt"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q}`, uri, work), "", 201)["id"].(string)
	head := "head82"
	watch := func(lifecycle, status, transport, watchScope string, observed, updated, merged time.Time) {
		t.Helper()
		fields := map[string]any{"provider": "gerrit", "transport": transport, "gerrit_project": "team/repo", "branch": "main",
			"change_id": "I82", "change_number": 82, "patchset": 1, "revision": head, "merge": lifecycle, "gerrit_status": status}
		if !merged.IsZero() {
			fields["gerrit_merged_at"] = merged.UTC().Format(time.RFC3339Nano)
			fields["gerrit_merge_source"] = "rest_submitted"
			if transport == "ssh" {
				fields["gerrit_merge_source"] = "ssh_submit_approval"
			}
		}
		snapshot, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, err = ledger.Observe(t.Context(), tx, artifact, ledger.Observation{
			CanonicalKey: key, URI: uri, Project: "team/repo", GerritWatchScope: watchScope, Snapshot: snapshot,
			ObservedAt: observed.UTC().Format(time.RFC3339Nano), CheckedAt: time.Now().UTC().Format(time.RFC3339Nano),
			ExternalUpdatedAt: updated.UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	baseline := time.Now().Add(-time.Minute)
	watch("open", "NEW", "http", scope, baseline, baseline, time.Time{})
	schedule := request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gerrit_merged":%q}`, work, artifact), "", 201)
	armed, err := time.Parse(time.RFC3339Nano, schedule["created_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	first := armed.Truncate(time.Second).Add(500 * time.Millisecond)
	second := first.Truncate(time.Second).Add(time.Second)
	time.Sleep(time.Until(second))
	now := time.Now()
	watch("merged", "MERGED", "http", scope, now, now, first)
	watch("open", "NEW", "http", "", baseline.Add(time.Second), baseline, time.Time{})
	got := request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "synced" {
		t.Fatalf("an older-started OPEN request displaced current Watch detail: %v", got)
	}
	watch("open", "NEW", "http", "", time.Now(), baseline, time.Time{})
	got = request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "error" || got["snapshot"].(map[string]any)["gerrit_merged_at"] == nil {
		t.Fatalf("a later unconfirmed response must block the old proof and preserve its history: %v", got)
	}
	watch("merged", "MERGED", "http", "", time.Now(), now, time.Time{})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, router = open()
	now = time.Now()
	head = "wrong-head82"
	watch("merged", "MERGED", "http", scope, now, now, second)
	got = request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "error" || got["last_error"] != "Gerrit Watch returned a conflicting current patch set" {
		t.Fatalf("a different head on the same patch set was accepted after an incomplete detail: %v", got)
	}
	now = time.Now()
	head = "head82"
	watch("merged", "MERGED", "http", scope, now, now, first)
	got = request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "synced" || got["snapshot"].(map[string]any)["gerrit_merged_at"] == nil {
		t.Fatalf("the original patch set could not recover after a conflicting detail: %v", got)
	}
	now = time.Now()
	watch("merged", "MERGED", "http", scope, now, now, second)
	got = request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "error" || got["last_error"] != "Gerrit Watch returned a conflicting merge time" {
		t.Fatalf("a different merge time was accepted after restart: %v", got)
	}
	now = time.Now()
	watch("merged", "MERGED", "ssh", "test-ssh-watch", now, now, second)
	got = request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "error" || got["last_error"] != "Gerrit Watch returned a conflicting merge time" {
		t.Fatalf("SSH and REST reported different merge seconds: %v", got)
	}
	now = time.Now()
	watch("merged", "MERGED", "ssh", "test-ssh-watch", now, now, first.Truncate(time.Second))
	got = request(t, router, "GET", "/artifacts/"+artifact, "", "", 200)
	if got["sync_status"] != "synced" {
		t.Fatalf("SSH and REST dates in the same UTC second should agree: %v", got)
	}
	got = request(t, router, "GET", "/schedules/"+schedule["id"].(string), "", "", 200)
	if got["state"] != "active" || got["merge_wait_outcome"] != nil || len(lookupPending(t, router, "/pending?target="+work)) != 0 {
		t.Fatalf("contradictory merge times settled the wait: %v", got)
	}
}
