package observer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGitLabDeliveryTracksReviewerRemovalAndReassignment(t *testing.T) {
	updated := time.Now().UTC().Format(time.RFC3339Nano)
	var phase atomic.Int32
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := phase.Load()
		uri := "http://" + r.Host + "/team/backend/-/merge_requests/17"
		switch r.URL.Path {
		case "/api/v4/projects/team/backend/merge_requests":
			q := r.URL.Query()
			if q.Get("reviewer_username") == "tester" && q.Get("state") == "opened" && (current == 0 || current == 4) {
				fmt.Fprintf(w, `[{"updated_at":%q,"project_id":9,"iid":17,"title":"Peer change","web_url":%q,"state":"opened"}]`, updated, uri)
			} else {
				fmt.Fprint(w, "[]")
			}
		case "/api/v4/projects/9/merge_requests/17":
			if current == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			var reviewers string
			switch current {
			case 0, 4:
				reviewers = `,"reviewers":[{"id":7,"username":"tester"}]`
			case 3:
				reviewers = `,"reviewers":[]`
			case 5:
				reviewers = `,"reviewers":[{"id":8,"username":"other"}]`
			}
			fmt.Fprintf(w, `{"updated_at":%q,"project_id":9,"iid":17,"title":"Peer change","web_url":%q,"state":"opened","sha":"abc"%s}`, updated, uri, reviewers)
		case "/api/v4/projects/9/merge_requests/17/discussions":
			fmt.Fprint(w, "[]")
		case "/api/v4/projects/9/merge_requests/17/approvals":
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer scm.Close()
	t.Setenv("PMC_GITLAB_URL", scm.URL)
	t.Setenv("PMC_GITLAB_USER", "tester")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GITLAB_PROJECTS", "team/backend")
	t.Setenv("PMC_GITLAB_DISCOVERY", "true")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "5m")

	h, _, start := testObserverService(t)
	start()
	awaitDiscovery(t, h, "gitlab", "synced")
	var catalog struct{ Items []ledger.Artifact }
	request(t, h, http.MethodGet, "/artifacts", "", http.StatusOK, &catalog)
	if len(catalog.Items) != 1 {
		t.Fatalf("expected one discovered artifact, got %+v", catalog)
	}
	id := catalog.Items[0].ID
	artifact := awaitArtifact(t, h, id, "synced", "open")

	assertQueue := func(all, open int, state string, zero bool) {
		t.Helper()
		type coverage struct {
			State string `json:"state"`
			Zero  bool   `json:"confirmed_zero"`
		}
		var review struct {
			Items    []ledger.Artifact
			Coverage coverage
		}
		request(t, h, http.MethodGet, "/delivery?audience=review", "", http.StatusOK, &review)
		var overview struct {
			Review struct {
				Counts   map[string]int
				Coverage coverage
			}
		}
		request(t, h, http.MethodGet, "/delivery/summary", "", http.StatusOK, &overview)
		if len(review.Items) != all || overview.Review.Counts["all"] != all || overview.Review.Counts["open"] != open ||
			review.Coverage.State != state || review.Coverage.Zero != zero ||
			overview.Review.Coverage.State != state || overview.Review.Coverage.Zero != zero {
			t.Fatalf("want %d cached, %d current, coverage=%s/%t; list %+v summary %+v", all, open, state, zero, review, overview.Review)
		}
	}

	assertQueue(1, 1, "confirmed", false)
	t.Setenv("PMC_GITLAB_USER", "another-account")
	assertQueue(0, 0, "initial", false)
	t.Setenv("PMC_GITLAB_USER", "tester")
	for _, next := range []struct {
		phase     int32
		status    string
		all, open int
		coverage  string
		zero      bool
	}{
		{1, "error", 1, 0, "partial", false},
		{2, "synced", 0, 0, "partial", false},
		{3, "synced", 0, 0, "confirmed", true},
		{4, "synced", 1, 1, "confirmed", false},
		{5, "synced", 0, 0, "confirmed", true},
	} {
		phase.Store(next.phase)
		path := "/artifacts/" + id
		request(t, h, http.MethodPost, path+"/refresh", "", http.StatusAccepted, nil)
		checked := artifact.CheckedAt
		for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
			request(t, h, http.MethodGet, path, "", http.StatusOK, &artifact)
			if artifact.CheckedAt > checked && artifact.SyncStatus == next.status {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if artifact.CheckedAt <= checked || artifact.SyncStatus != next.status {
			t.Fatalf("phase %d did not update observation: %+v", next.phase, artifact)
		}
		if next.phase == 2 && artifact.Delivery.Review != "unknown" {
			t.Fatalf("omitted reviewers reused a prior general review status: %+v", artifact.Delivery)
		}
		request(t, h, http.MethodPost, "/discovery/refresh?provider=gitlab", "", http.StatusAccepted, nil)
		awaitDiscovery(t, h, "gitlab", "synced")
		assertQueue(next.all, next.open, next.coverage, next.zero)
		if strings.Join(artifact.DiscoveryReasons, ",") != "review_requested" {
			t.Fatalf("reassignment changed discovery provenance: %v", artifact.DiscoveryReasons)
		}
	}
}

func TestGerritWatchMatchesReviewerAccountAndExcludesCC(t *testing.T) {
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, ")]}'")
		switch r.URL.Path {
		case "/changes/17/detail":
			fmt.Fprint(w, `{"_number":17,"project":"team","status":"NEW","reviewers":{
				"REVIEWER":[{"_account_id":7,"email":"reviewer@example.org","username":"test-reviewer"}],
				"CC":[{"_account_id":8,"email":"cc@example.org","username":"test-cc"}]
			}}`)
		case "/changes/18/detail":
			fmt.Fprint(w, `{"_number":18,"project":"team","status":"NEW","reviewers":{
				"REVIEWER":[{"_account_id":7,"name":"Visible Name"}]
			}}`)
		case "/changes/17/comments", "/changes/18/comments":
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer scm.Close()

	for _, tc := range []struct {
		number        int64
		account, want string
	}{
		{17, "7", "assigned"}, {17, "ReviewER@EXAMPLE.ORG", "assigned"}, {17, "test-reviewer", "assigned"},
		{17, "test-cc", "not_assigned"}, {17, "8", "not_assigned"},
		{18, "test-reviewer", "unknown"}, {18, "other@example.org", "unknown"}, {18, "8", "not_assigned"},
	} {
		a, err := newAdapter(sourceConfig{provider: "gerrit", rawURL: scm.URL, user: tc.account})
		if err != nil {
			t.Fatal(err)
		}
		got, err := a.fetch(context.Background(), reviewRef{number: tc.number})
		if err != nil || got.fields["review_assignment"] != tc.want {
			t.Errorf("account %s: membership=%v; error=%v; want %s", tc.account, got.fields["review_assignment"], err, tc.want)
		}
	}
}
