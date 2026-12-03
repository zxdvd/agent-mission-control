package observer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestOldReviewCanBeRefreshedOnceWithoutReenteringWatch(t *testing.T) {
	old := time.Now().Add(-61 * 24 * time.Hour)
	created := old.Add(-14 * 24 * time.Hour)
	var detailCalls atomic.Int32
	var missingTime atomic.Bool
	var unknownCalls atomic.Int32
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/team/repo/merge_requests/2", "/api/v4/projects/8/merge_requests/2":
			detailCalls.Add(1)
			if missingTime.Load() {
				fmt.Fprint(w, `{"project_id":8,"iid":2,"state":"merged"}`)
			} else {
				fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"opened","created_at":%q,"updated_at":%q}`, timestamp(created), timestamp(old))
			}
		case "/api/v4/projects/team/repo/merge_requests/3":
			unknownCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/v4/projects/8/merge_requests/2/discussions":
			fmt.Fprint(w, `[{"id":"thread-old","notes":[{"id":51,"body":"Historical feedback","author":{"username":"reviewer"}}]}]`)
		case "/api/v4/projects/8/merge_requests/2/approvals":
			fmt.Fprint(w, "{}")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(scm.Close)
	t.Setenv("PMC_GITLAB_URL", scm.URL)
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GITLAB_USER", "")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_HISTORY", "1440h")
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "30ms")

	h, _, start := testObserverService(t)
	var a ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, scm.URL+"/team/repo/-/merge_requests/2"), http.StatusCreated, &a)
	request(t, h, http.MethodPatch, "/artifacts/"+a.ID, `{"management_mode":"managed","primary_followup_ref":"self"}`, http.StatusOK, nil)
	var imported struct {
		Items []struct {
			OK   bool
			Data ledger.Artifact
		}
	}
	request(t, h, http.MethodPost, "/artifacts/bulk", fmt.Sprintf(`[{"uri":%q}]`, scm.URL+"/team/repo/-/merge_requests/3"), http.StatusOK, &imported)
	if len(imported.Items) != 1 || !imported.Items[0].OK {
		t.Fatalf("failed to bulk register the unknown review: %+v", imported)
	}
	unknown := imported.Items[0].Data
	start()
	first := awaitArtifact(t, h, a.ID, "synced", "open")
	var firstSnapshot map[string]any
	if err := json.Unmarshal(first.Snapshot, &firstSnapshot); err != nil || first.ExternalUpdatedAt != timestamp(old) ||
		firstSnapshot["external_created_at"] != timestamp(created) || firstSnapshot["discovered_merge"] != nil {
		t.Fatalf("initial Watch did not record detail-only provider evidence: %+v", first)
	}
	var pending struct{ Items []json.RawMessage }
	request(t, h, http.MethodGet, "/pending?target="+a.ID, "", http.StatusOK, &pending)
	if len(pending.Items) != 0 {
		t.Fatalf("historical detailed feedback created a managed continuation: %v", pending.Items)
	}
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if calls := detailCalls.Load(); calls != 1 {
			t.Fatalf("61-day-old detail was fetched automatically again: %d reads", calls)
		}
		time.Sleep(25 * time.Millisecond)
	}

	path := "/artifacts/" + a.ID + "/refresh"
	request(t, h, http.MethodPost, path, "", http.StatusAccepted, nil)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && detailCalls.Load() != 2 {
		time.Sleep(25 * time.Millisecond)
	}
	if calls := detailCalls.Load(); calls != 2 {
		t.Fatalf("old review should accept one explicit refresh: %d reads", calls)
	}
	time.Sleep(1200 * time.Millisecond)
	if calls := detailCalls.Load(); calls != 2 {
		t.Fatalf("old review reentered Watch after explicit refresh: %d reads", calls)
	}
	missingTime.Store(true)
	request(t, h, http.MethodPost, path, "", http.StatusAccepted, nil)
	unconfirmed := awaitArtifact(t, h, a.ID, "error", "open")
	var snapshot map[string]any
	if err := json.Unmarshal(unconfirmed.Snapshot, &snapshot); err != nil || snapshot["scm_detail_activity_unconfirmed"] != true ||
		unconfirmed.ExternalUpdatedAt != first.ExternalUpdatedAt {
		t.Fatalf("invalid detail overwrote confirmed provider facts: %+v %s", unconfirmed, unconfirmed.Snapshot)
	}
	time.Sleep(1200 * time.Millisecond)
	if calls := detailCalls.Load(); calls != 3 {
		t.Fatalf("failed explicit old review repeatedly bypassed the window: %d reads", calls)
	}
	request(t, h, http.MethodGet, "/artifacts/"+unknown.ID, "", http.StatusOK, &unknown)
	if unknownCalls.Load() != 0 || unknown.ObservedAt != "" || unknown.CheckedAt != "" {
		t.Fatalf("unobserved imported review was probed automatically: %+v", unknown)
	}
}

func TestDiscoveryActivityRevivesWatchWithoutReplacingDetail(t *testing.T) {
	old := time.Now().Add(-61 * 24 * time.Hour)
	recent := time.Now().Add(-time.Minute)
	var updated atomic.Bool
	var detailBehind atomic.Bool
	var malformed atomic.Bool
	release := make(chan struct{})
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/merge_requests":
			if updated.Load() && r.URL.Query().Get("author_username") == "alice" && r.URL.Query().Get("state") == "opened" {
				fmt.Fprintf(w, `[{"project_id":8,"iid":2,"state":"opened","updated_at":%q}]`, timestamp(recent))
			} else {
				fmt.Fprint(w, "[]")
			}
		case "/api/v4/projects/team/repo/merge_requests/2", "/api/v4/projects/8/merge_requests/2":
			if malformed.Load() {
				fmt.Fprint(w, `{"project_id":8,"iid":2,"state":"merged","sha":"unconfirmed-head","updated_at":"invalid"}`)
			} else if updated.Load() {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if detailBehind.Load() {
					fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"closed","sha":"old-head","updated_at":%q}`, timestamp(old))
				} else {
					fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"opened","sha":"new-head","updated_at":%q}`, timestamp(recent))
				}
			} else {
				fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"closed","sha":"old-head","updated_at":%q}`, timestamp(old))
			}
		case "/api/v4/projects/8/merge_requests/2/discussions":
			fmt.Fprint(w, "[]")
		case "/api/v4/projects/8/merge_requests/2/approvals":
			fmt.Fprint(w, "{}")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(scm.Close)
	t.Setenv("PMC_GITLAB_URL", scm.URL)
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GITLAB_DISCOVERY", "true")
	t.Setenv("PMC_GITLAB_PROJECTS", "")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_HISTORY", "1440h")
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "50ms")
	t.Setenv("PMC_SCM_TERMINAL_INTERVAL", "1h")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")

	h, db, start := testObserverService(t)
	var a ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, scm.URL+"/team/repo/-/merge_requests/2"), http.StatusCreated, &a)
	start()
	first := awaitArtifact(t, h, a.ID, "synced", "closed")
	awaitDiscovery(t, h, "gitlab", "synced")

	detailBehind.Store(true)
	updated.Store(true)
	request(t, h, http.MethodPost, "/discovery/refresh?provider=gitlab", "", http.StatusAccepted, nil)
	awaitDiscovery(t, h, "gitlab", "synced")
	listOnly := awaitArtifact(t, h, a.ID, "synced", "closed")
	var snapshot map[string]any
	if err := json.Unmarshal(listOnly.Snapshot, &snapshot); err != nil || snapshot["discovered_updated_at"] != timestamp(recent) ||
		snapshot["revision"] != "old-head" || listOnly.ExternalUpdatedAt != first.ExternalUpdatedAt ||
		listOnly.ObservedAt != first.ObservedAt {
		t.Fatalf("Discovery must update provider list proof without replacing detail: %+v %s", listOnly, listOnly.Snapshot)
	}
	close(release)
	waiting := awaitArtifact(t, h, a.ID, "error", "closed")
	if waiting.ObservedAt != first.ObservedAt || waiting.LastError != "provider detail has not caught up with its listed lifecycle" {
		t.Fatalf("lagging detail did not preserve the prior confirmation and report its conflict: %+v", waiting)
	}
	var failures int
	var next string
	checked, err := time.Parse(time.RFC3339Nano, waiting.CheckedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT failures, next_attempt_at FROM observer_refresh WHERE artifact_id=?`, a.ID).Scan(&failures, &next); err != nil {
		t.Fatal(err)
	}
	if expected := timestamp(checked.Add(time.Second)); failures != 1 || next != expected {
		t.Fatalf("rejected detail should back off from its failed check: got %d failures and next %s, want 1 and %s", failures, next, expected)
	}
	detailBehind.Store(false)
	refreshed := awaitArtifact(t, h, a.ID, "synced", "open")
	if err := json.Unmarshal(refreshed.Snapshot, &snapshot); err != nil || snapshot["discovered_updated_at"] != timestamp(recent) ||
		snapshot["revision"] != "new-head" || refreshed.ExternalUpdatedAt != timestamp(recent) {
		t.Fatalf("eligible Discovery should revive detail Watch on the same record: %+v %s", refreshed, refreshed.Snapshot)
	}
	malformed.Store(true)
	request(t, h, http.MethodPost, "/artifacts/"+a.ID+"/refresh", "", http.StatusAccepted, nil)
	unconfirmed := awaitArtifact(t, h, a.ID, "error", "open")
	if err := json.Unmarshal(unconfirmed.Snapshot, &snapshot); err != nil || snapshot["scm_detail_activity_unconfirmed"] != true ||
		snapshot["revision"] != "new-head" || unconfirmed.ExternalUpdatedAt != refreshed.ExternalUpdatedAt ||
		unconfirmed.ObservedAt != refreshed.ObservedAt {
		t.Fatalf("malformed detailed time did not hold activity proof or retain history: %+v %s", unconfirmed, unconfirmed.Snapshot)
	}
	malformed.Store(false)
	request(t, h, http.MethodPost, "/artifacts/"+a.ID+"/refresh", "", http.StatusAccepted, nil)
	recovered := awaitArtifact(t, h, a.ID, "synced", "open")
	var confirmed map[string]any
	if err := json.Unmarshal(recovered.Snapshot, &confirmed); err != nil || confirmed["scm_detail_activity_unconfirmed"] == true ||
		recovered.ObservedAt <= refreshed.ObservedAt {
		t.Fatalf("valid detailed data did not restore activity confirmation: %+v %s", recovered, recovered.Snapshot)
	}
}

func TestExplicitGitLabWaitRetainsWatchCadenceBeyondActivityWindow(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	var reads atomic.Int32
	var merged atomic.Bool
	var mergedAt time.Time
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/team/repo/merge_requests/2", "/api/v4/projects/8/merge_requests/2":
			reads.Add(1)
			if merged.Load() {
				fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"merged","merged_at":%q,"updated_at":%q}`, timestamp(mergedAt), timestamp(mergedAt))
			} else {
				fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"opened","updated_at":%q}`, timestamp(old))
			}
		case "/api/v4/projects/8/merge_requests/2/discussions":
			fmt.Fprint(w, "[]")
		case "/api/v4/projects/8/merge_requests/2/approvals":
			fmt.Fprint(w, "{}")
		default:
			w.WriteHeader(404)
		}
	}))
	defer scm.Close()
	t.Setenv("PMC_GITLAB_URL", scm.URL)
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GITLAB_USER", "")
	t.Setenv("PMC_GERRIT_URL", "")
	h, db, _ := testObserverService(t)
	svc := loadService(db)
	var work struct{ ID string }
	var artifact ledger.Artifact
	request(t, h, "POST", "/work", `{"title":"Follow this merge"}`, 201, &work)
	request(t, h, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q}`, scm.URL+"/team/repo/-/merge_requests/2", work.ID), 201, &artifact)
	check := func(want int32) {
		t.Helper()
		if err := svc.runWatch(t.Context()); err != nil {
			t.Fatal(err)
		}
		if reads.Load() != want {
			t.Fatalf("expected %d Watch reads, got %d", want, reads.Load())
		}
	}
	due := func() {
		t.Helper()
		if _, err := db.Exec("UPDATE observer_refresh SET next_attempt_at='' WHERE artifact_id=?", artifact.ID); err != nil {
			t.Fatal(err)
		}
	}
	check(1)
	var schedule struct{ ID string }
	// A restart may retain fresh cached facts from a different configured instance.
	t.Setenv("PMC_GITLAB_URL", "https://other.example.test")
	request(t, h, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work.ID, artifact.ID), 409, nil)
	t.Setenv("PMC_GITLAB_URL", scm.URL)
	request(t, h, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work.ID, artifact.ID), 201, &schedule)
	svc.settings.history = time.Nanosecond
	check(1) // Retaining the watch must still honor next_attempt_at.
	due()
	check(2)
	request(t, h, "POST", "/schedules/"+schedule.ID+"/pause", "", 200, nil)
	due()
	check(2)
	request(t, h, "POST", "/schedules/"+schedule.ID+"/resume", "", 200, nil)
	mergedAt = time.Now()
	merged.Store(true)
	t.Setenv("PMC_SCM_HISTORY", "1ns")
	check(3)
	var after struct{ State string }
	request(t, h, "GET", "/schedules/"+schedule.ID, "", 200, &after)
	if after.State != "completed" {
		t.Fatalf("freshly read post-arm merge should survive overdue Watch, got %s", after.State)
	}
	due()
	check(4) // A Work may still be busy with an earlier input.
	request(t, h, "POST", "/schedules/"+schedule.ID+"/cancel", "", 200, nil)
	due()
	check(4)
}
