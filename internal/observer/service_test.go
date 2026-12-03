package observer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestGerritWatchScopeFollowsExactConfiguredChange(t *testing.T) {
	const uri = "https://gerrit.example.test/review/c/team/service/+/33"
	const key = "gerrit:https://gerrit.example.test/review/33"
	t.Setenv("PMC_GERRIT_URL", "https://gerrit.example.test/review")
	t.Setenv("PMC_GERRIT_USER", "tester")
	t.Setenv("PMC_GERRIT_TRANSPORT", "ssh")
	t.Setenv("PMC_GERRIT_SSH_ALIAS", "fixture-gerrit")
	t.Setenv("PMC_SSH_BIN", "true")
	t.Setenv("PMC_GERRIT_PROJECTS", "team/service,another/service")
	scope := loadSource("gerrit").gerritWatchScope()
	if !WatchesGerritChange(uri, key, "team/service", scope) {
		t.Fatal("the configured Watch should cover the exact change")
	}
	t.Setenv("PMC_GERRIT_PROJECTS", "another/service,new/service,team/service")
	if !WatchesGerritChange(uri, key, "team/service", scope) {
		t.Fatal("unrelated project edits should preserve the existing change scope")
	}
	t.Setenv("PMC_GERRIT_PROJECTS", "another/service")
	if WatchesGerritChange(uri, key, "team/service", scope) {
		t.Fatal("an excluded project should lose authorization for its saved detail")
	}
	t.Setenv("PMC_GERRIT_PROJECTS", "team/service")
	t.Setenv("PMC_GERRIT_SSH_ALIAS", "second-fixture-gerrit")
	if WatchesGerritChange(uri, key, "team/service", scope) {
		t.Fatal("another SSH route should require its own detail")
	}
}

func TestGerritWatchResolvesClassicLinkWithManualProject(t *testing.T) {
	updated := timestamp(time.Now().Add(-time.Minute))
	const project = "tools/review"
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/changes/31/detail":
			fmt.Fprintf(w, `{"_number":31,"project":%q,"branch":"main","change_id":"I123","status":"NEW","updated":%q,"current_revision":"abc","revisions":{"abc":{"_number":2}}}`, project, updated)
		case "/changes/31/comments":
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer scm.Close()
	t.Setenv("PMC_GERRIT_URL", scm.URL)
	t.Setenv("PMC_GERRIT_TRANSPORT", "http")
	t.Setenv("PMC_GERRIT_TOKEN", "")
	t.Setenv("PMC_GERRIT_PROJECTS", project)
	t.Setenv("PMC_GITLAB_URL", "")
	h, db, _ := testObserverService(t)
	var artifact ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q,"project":"manual grouping"}`, scm.URL+"/#/c/31/"), http.StatusCreated, &artifact)
	if err := loadService(db).runWatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	request(t, h, http.MethodGet, "/artifacts/"+artifact.ID, "", http.StatusOK, &artifact)
	if artifact.SyncStatus != "synced" || artifact.Project != project || artifact.CanonicalKey != "gerrit:"+scm.URL+"/31" ||
		!artifact.Delivery.GerritBaseline {
		t.Fatalf("Watch did not resolve the project from the classic link: %+v", artifact)
	}
}

func TestGerritWatchPinsOnlyConfirmedIdentity(t *testing.T) {
	var detail atomic.Value
	setDetail := func(branch, changeID, status, updated string, confirmed bool) {
		fields := map[string]any{"_number": 31, "project": "tools/review", "branch": branch, "change_id": changeID,
			"status": status, "updated": updated, "current_revision": "abc"}
		if confirmed {
			fields["revisions"] = map[string]any{"abc": map[string]any{"_number": 2}}
		}
		if status == "MERGED" {
			fields["submitted"] = updated
		}
		detail.Store(fields)
	}
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/changes/31/detail":
			if err := json.NewEncoder(w).Encode(detail.Load()); err != nil {
				t.Error(err)
			}
		case "/changes/31/comments":
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer scm.Close()
	t.Setenv("PMC_GERRIT_URL", scm.URL)
	t.Setenv("PMC_GERRIT_TRANSPORT", "http")
	t.Setenv("PMC_GERRIT_TOKEN", "")
	t.Setenv("PMC_GERRIT_PROJECTS", "tools/review")
	t.Setenv("PMC_GITLAB_URL", "")
	h, db, _ := testObserverService(t)
	var work struct{ ID string }
	request(t, h, http.MethodPost, "/work", `{"title":"Original work"}`, http.StatusCreated, &work)
	var artifact ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q}`, scm.URL+"/#/c/31/", work.ID), http.StatusCreated, &artifact)
	svc := loadService(db)
	refresh := func() ledger.Artifact {
		t.Helper()
		path := "/artifacts/" + artifact.ID
		request(t, h, http.MethodPost, path+"/refresh", "", http.StatusAccepted, nil)
		if err := svc.runWatch(t.Context()); err != nil {
			t.Fatal(err)
		}
		var got ledger.Artifact
		request(t, h, http.MethodGet, path, "", http.StatusOK, &got)
		return got
	}
	opened := timestamp(time.Now().Add(-time.Minute))
	setDetail("unconfirmed", "Iunconfirmed", "NEW", opened, false)
	if got := refresh(); got.SyncStatus != "synced" || got.Delivery.GerritBaseline {
		t.Fatalf("incomplete detail must remain ordinary Watch data: %+v", got)
	}
	setDetail("main", "Icorrect", "NEW", opened, true)
	if got := refresh(); got.SyncStatus != "synced" || !got.Delivery.GerritBaseline {
		t.Fatalf("unconfirmed identity blocked authoritative open detail: %+v", got)
	}
	var wait execution.Schedule
	request(t, h, http.MethodPost, "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gerrit_merged":%q}`, work.ID, artifact.ID), http.StatusCreated, &wait)
	path := "/schedules/" + wait.ID
	setDetail("main", "Icorrect", "NEW", opened, false)
	if got := refresh(); got.SyncStatus != "synced" || got.Delivery.GerritBaseline {
		t.Fatalf("incomplete detail must discard current attestation without changing the pinned identity: %+v", got)
	}
	merged := time.Now().Truncate(time.Second).Add(time.Second)
	time.Sleep(time.Until(merged))
	setDetail("main", "Iwrong", "MERGED", timestamp(merged), true)
	if got := refresh(); got.SyncStatus != "error" {
		t.Fatalf("Watch accepted the wrong Change-Id: %+v", got)
	}
	request(t, h, http.MethodGet, path, "", http.StatusOK, &wait)
	if wait.State != "active" || wait.LastDispatchAt != "" {
		t.Fatalf("wrong Change-Id changed the wait: %+v", wait)
	}
	setDetail("main", "Icorrect", "MERGED", timestamp(merged), true)
	if got := refresh(); got.SyncStatus != "synced" || got.Delivery.Merge != "merged" {
		t.Fatalf("Watch did not recover authoritative merge detail: %+v", got)
	}
	request(t, h, http.MethodGet, path, "", http.StatusOK, &wait)
	if wait.State != "completed" || wait.MergeFollowupState != "queued" || wait.Target != work.ID || wait.TimingSpec != artifact.ID {
		t.Fatalf("authoritative merge did not queue on the original Work: %+v", wait)
	}
}

func testObserverService(t *testing.T, extraMigrations ...string) (http.Handler, *sql.DB, func()) {
	t.Helper()
	migrations := []string{ledger.Migration, mission.Migration, execution.Migration, Migration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration}
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), append(migrations, extraMigrations...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := chi.NewRouter()
	ledger.Register(r, db, ledger.WithSCMCoverage(func(ctx context.Context, provider string) (string, error) {
		return Coverage(ctx, db, provider)
	}))
	Register(r, db)
	execution.Register(r, db, execution.WatchMatchers{GitLab: WatchesGitLabMR, Gerrit: WatchesGerritChange})
	return r, db, func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := Start(ctx, db)
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
}

func request(t *testing.T, handler http.Handler, method, path, body string, status int, out any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	if out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
		t.Fatalf("could not decode %s response: %s", path, w.Body.String())
	}
}

func awaitArtifact(t *testing.T, h http.Handler, id, status, merge string) ledger.Artifact {
	t.Helper()
	var a ledger.Artifact
	var fields map[string]any
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		request(t, h, http.MethodGet, "/artifacts/"+id, "", http.StatusOK, &a)
		if err := json.Unmarshal(a.Snapshot, &fields); err != nil {
			t.Fatal(err)
		}
		currentMerge, _ := fields["merge"].(string)
		if a.SyncStatus == status && currentMerge == merge {
			return a
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("want artifact status %s/%s, got %s (%s) with %s", status, merge, a.SyncStatus, a.LastError, a.Snapshot)
	return a
}

func TestWatchRetainsLastConfirmationThroughFailureAndSeesReopen(t *testing.T) {
	updated := time.Now().Add(-time.Hour)
	var phase atomic.Int32
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("observer sent a write: %s", r.Method)
		}
		current := phase.Load()
		switch {
		case r.URL.EscapedPath() == "/api/v4/projects/team%2Frepo/merge_requests/2",
			r.URL.EscapedPath() == "/api/v4/projects/8/merge_requests/2":
			state := "merged"
			providerAt := updated
			if current == 2 {
				providerAt = updated.Add(-time.Second)
			} else if current == 3 {
				state = "opened"
				providerAt = updated.Add(time.Second)
			}
			fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":%q,"title":"Review","sha":"c123","updated_at":%q}`, state, timestamp(providerAt))
		case r.URL.Path == "/api/v4/projects/8/merge_requests/2/discussions":
			if current == 1 {
				if r.URL.Query().Get("page") == "1" {
					w.Header().Set("X-Next-Page", "2")
				} else {
					http.Error(w, "temporary paging failure", http.StatusBadGateway)
					return
				}
			}
			fmt.Fprint(w, `[{"id":"thread-5","notes":[{"id":5,"body":"Please review","author":{"username":"reviewer"}}]}]`)
		case r.URL.Path == "/api/v4/projects/8/merge_requests/2/approvals":
			fmt.Fprint(w, "{}")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer scm.Close()

	t.Setenv("PMC_GITLAB_URL", scm.URL)
	t.Setenv("PMC_GITLAB_USER", "")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GERRIT_URL", "")
	h, db, _ := testObserverService(t)
	var artifact ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, scm.URL+"/team/repo/-/merge_requests/2"), http.StatusCreated, &artifact)
	if artifact.ID == "" {
		t.Fatal("register did not return the artifact ID")
	}
	path := "/artifacts/" + artifact.ID + "/refresh"
	svc := loadService(db)
	refresh := func() {
		t.Helper()
		var accepted map[string]any
		request(t, h, http.MethodPost, path, "", http.StatusAccepted, &accepted)
		if accepted["status"] != "accepted" {
			t.Fatalf("refresh must report accepted, got %v", accepted)
		}
		if err := svc.runWatch(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	retry := func() (int, string) {
		t.Helper()
		var failures int
		var next string
		if err := db.QueryRow(`SELECT failures, next_attempt_at FROM observer_refresh WHERE artifact_id=?`, artifact.ID).Scan(&failures, &next); err != nil {
			t.Fatal(err)
		}
		return failures, next
	}
	refresh()
	merged := awaitArtifact(t, h, artifact.ID, "synced", "merged")
	phase.Store(2)
	refresh()
	retained := awaitArtifact(t, h, artifact.ID, "synced", "merged")
	if failures, _ := retry(); failures != 0 || retained.CheckedAt != merged.CheckedAt || retained.ObservedAt != merged.ObservedAt || retained.LastError != "" {
		t.Fatalf("an older successful response changed the retained confirmation: %+v, %d failures", retained, failures)
	}
	phase.Store(1)
	refresh()
	stale := awaitArtifact(t, h, artifact.ID, "error", "merged")
	if stale.ObservedAt != merged.ObservedAt || stale.CheckedAt <= merged.CheckedAt || string(stale.Snapshot) != string(merged.Snapshot) {
		t.Fatalf("failed pagination changed last confirmation: original=%+v stale=%+v", merged, stale)
	}
	failures, next := retry()
	phase.Store(2)
	refresh()
	retained = awaitArtifact(t, h, artifact.ID, "error", "merged")
	if retained.CheckedAt != stale.CheckedAt || retained.LastError != stale.LastError || retained.ObservedAt != stale.ObservedAt {
		t.Fatalf("an older successful response changed the retained failure or confirmation: %+v", retained)
	}
	if count, deadline := retry(); count != failures || deadline != next {
		t.Fatalf("ignored detail changed the existing retry: (%d, %s) instead of (%d, %s)", count, deadline, failures, next)
	}
	if _, err := db.Exec(`UPDATE observer_refresh SET next_attempt_at=? WHERE artifact_id=?`, timestamp(time.Now().Add(-time.Second)), artifact.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.runWatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count, deadline := retry(); count != failures || deadline <= timestamp(time.Now()) {
		t.Fatalf("ignored detail left an expired retry or changed its failure count: (%d, %s)", count, deadline)
	}
	phase.Store(3)
	refresh()
	reopened := awaitArtifact(t, h, artifact.ID, "synced", "open")
	if reopened.ObservedAt <= merged.ObservedAt || reopened.CanonicalKey != "gitlab:"+scm.URL+"/8!2" {
		t.Fatalf("reopen should refresh the same stable record: %+v", reopened)
	}
}

// TestPublicReadOnlyRefresh runs only when public SCM smoke verification is requested.
func TestPublicReadOnlyRefresh(t *testing.T) {
	if testing.Short() || os.Getenv("PMC_TEST_PUBLIC_SCM") != "1" {
		t.Skip("set PMC_TEST_PUBLIC_SCM=1 to read public SCM records")
	}
	t.Setenv("PMC_GITLAB_URL", "https://gitlab.com")
	t.Setenv("PMC_GITLAB_USER", "")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GERRIT_URL", "https://gerrit-review.googlesource.com")
	t.Setenv("PMC_GERRIT_USER", "")
	t.Setenv("PMC_GERRIT_TOKEN", "")
	h, _, start := testObserverService(t)

	for _, uri := range []string{
		"https://gitlab.com/gitlab-org/gitlab/-/merge_requests/1",
		"https://gerrit-review.googlesource.com/c/gerrit/+/473661",
	} {
		var artifact ledger.Artifact
		request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, uri), http.StatusCreated, &artifact)
		request(t, h, http.MethodPost, "/artifacts/"+artifact.ID+"/refresh", "", http.StatusAccepted, nil)
	}
	start()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/artifacts", nil))
	var list struct{ Items []ledger.Artifact }
	if err := json.NewDecoder(w.Body).Decode(&list); err != nil || len(list.Items) != 2 {
		body, _ := io.ReadAll(w.Body)
		t.Fatalf("expected two registered public reviews: %v %s", err, body)
	}
	for _, artifact := range list.Items {
		merged := awaitArtifact(t, h, artifact.ID, "synced", "merged")
		var snapshot struct {
			Revision           string
			DiscussionCoverage string `json:"discussion_coverage"`
		}
		if err := json.Unmarshal(merged.Snapshot, &snapshot); err != nil || snapshot.Revision == "" {
			t.Fatalf("expected a confirmed revision for %s: %s", merged.URI, merged.Snapshot)
		}
		t.Logf("%s confirmed %s at revision %s; discussion coverage=%s", merged.Kind, merged.CanonicalKey, snapshot.Revision, snapshot.DiscussionCoverage)
	}
}

func TestDiscoveryKeepsCursorAndDoesNotRegisterPartialPages(t *testing.T) {
	updated := time.Now().UTC().Format(time.RFC3339Nano)
	var broken atomic.Bool
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("observer sent a write: %s", r.Method)
		}
		switch r.URL.Path {
		case "/changes/":
			query := r.URL.Query().Get("q")
			start := r.URL.Query().Get("S")
			fmt.Fprintln(w, ")]}'")
			switch {
			case strings.Contains(query, `owner:"alice" status:open`) && broken.Load() && start == "0":
				fmt.Fprintf(w, `[{"updated":%q,"_number":99,"project":"review","subject":"Partial discovery","status":"NEW","_more_changes":true}]`, updated)
			case strings.Contains(query, `owner:"alice" status:open`) && broken.Load() && start == "1":
				// A server can advertise another page and then return a successful empty response.
				fmt.Fprint(w, "[]")
			case strings.Contains(query, `owner:"alice" status:open`):
				fmt.Fprintf(w, `[{"updated":%q,"_number":3,"project":"review","subject":"My change","status":"NEW"}]`, updated)
			case strings.Contains(query, `reviewer:"alice" status:open`):
				fmt.Fprintf(w, `[{"updated":%q,"_number":4,"project":"review","subject":"Review assigned to me","status":"NEW"}]`, updated)
			default:
				fmt.Fprint(w, "[]")
			}
		case "/changes/3/detail", "/changes/4/detail":
			number := strings.Split(r.URL.Path, "/")[2]
			fmt.Fprintln(w, ")]}'")
			fmt.Fprintf(w, `{"updated":%q,"_number":%s,"project":"review","subject":"Change %s","status":"NEW"}`, updated, number, number)
		case "/changes/3/comments", "/changes/4/comments":
			fmt.Fprintln(w, ")]}'")
			fmt.Fprint(w, "{}")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer scm.Close()

	t.Setenv("PMC_GITLAB_URL", "")
	t.Setenv("PMC_GERRIT_URL", scm.URL)
	t.Setenv("PMC_GERRIT_USER", "alice")
	t.Setenv("PMC_GERRIT_TOKEN", "")
	t.Setenv("PMC_GERRIT_DISCOVERY", "true")
	t.Setenv("PMC_GERRIT_PROJECTS", "review")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")
	h, _, start := testObserverService(t)
	start()

	initial := awaitDiscovery(t, h, "gerrit", "synced")
	if initial.Cursor == "" || initial.LastSuccessAt == "" {
		t.Fatalf("successful discovery should persist confirmation: %+v", initial)
	}
	var list struct{ Items []ledger.Artifact }
	request(t, h, http.MethodGet, "/artifacts", "", http.StatusOK, &list)
	reasons := make(map[string]string)
	for _, a := range list.Items {
		if a.ManagementMode != "tracked" || len(a.DiscoveryReasons) != 1 {
			t.Fatalf("unexpected discovery record: %+v", a)
		}
		reasons[a.CanonicalKey] = a.DiscoveryReasons[0]
	}
	if len(reasons) != 2 || reasons["gerrit:"+scm.URL+"/3"] != "owned" || reasons["gerrit:"+scm.URL+"/4"] != "review_requested" {
		t.Fatalf("unexpected discovery roles: %v", reasons)
	}

	broken.Store(true)
	request(t, h, http.MethodPost, "/discovery/refresh?provider=gerrit", "", http.StatusAccepted, nil)
	failed := awaitDiscovery(t, h, "gerrit", "error")
	if failed.Cursor != initial.Cursor || failed.LastSuccessAt != initial.LastSuccessAt || failed.NextAttemptAt == "" {
		t.Fatalf("failure changed cursor or did not schedule a retry: initial=%+v failed=%+v", initial, failed)
	}
	request(t, h, http.MethodGet, "/artifacts", "", http.StatusOK, &list)
	if len(list.Items) != 2 {
		t.Fatalf("pagination failure changed the discovered set: %+v", list.Items)
	}
}

func awaitDiscovery(t *testing.T, h http.Handler, provider, status string) SourceStatus {
	t.Helper()
	var current SourceStatus
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var response struct{ Items []SourceStatus }
		request(t, h, http.MethodGet, "/discovery", "", http.StatusOK, &response)
		for _, item := range response.Items {
			if item.Provider == provider {
				current = item
			}
		}
		if current.Status == status {
			return current
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("want %s discovery status %s, got %+v", provider, status, current)
	return current
}

func TestDiscoveryPreservesQueuedRefreshAcrossIdentityMerge(t *testing.T) {
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/8/merge_requests/2":
			fmt.Fprintf(w, `{"project_id":8,"iid":2,"state":"merged","sha":"c123","updated_at":%q}`, timestamp(time.Now().Add(-time.Minute)))
		case "/api/v4/projects/8/merge_requests/2/discussions":
			fmt.Fprint(w, "[]")
		case "/api/v4/projects/8/merge_requests/2/approvals":
			fmt.Fprint(w, "{}")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer scm.Close()

	t.Setenv("PMC_GITLAB_URL", scm.URL)
	t.Setenv("PMC_GITLAB_USER", "")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GERRIT_URL", "")
	h, db, start := testObserverService(t)
	s := loadService(db)
	src := s.sources[0]
	ctx := context.Background()
	key := "gitlab:" + scm.URL + "/8!2"
	original := scm.URL + "/old/repo/-/merge_requests/2"
	renamed := scm.URL + "/new/repo/-/merge_requests/2"
	if err := s.registerDiscovered(ctx, src, reviewRef{uri: original, key: key}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var list struct{ Items []ledger.Artifact }
	request(t, h, http.MethodGet, "/artifacts", "", http.StatusOK, &list)
	if len(list.Items) != 1 {
		t.Fatalf("expected one authoritative record, got %+v", list.Items)
	}
	survivor := list.Items[0]
	if _, err := db.Exec(`INSERT INTO observer_refresh (artifact_id, next_attempt_at) VALUES (?, ?)`, survivor.ID, timestamp(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	var alias ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, renamed), http.StatusCreated, &alias)
	request(t, h, http.MethodPost, "/artifacts/"+alias.ID+"/refresh", "", http.StatusAccepted, nil)
	if err := s.registerDiscovered(ctx, src, reviewRef{uri: renamed, key: key}, time.Now()); err != nil {
		t.Fatal(err)
	}
	start()
	confirmed := awaitArtifact(t, h, alias.ID, "synced", "merged")
	if confirmed.ID != survivor.ID {
		t.Fatalf("queued refresh used %s instead of %s", confirmed.ID, survivor.ID)
	}
}
