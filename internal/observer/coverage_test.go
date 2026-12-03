package observer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestDiscoveryCoverageSeparatesUnavailableFromConfirmed(t *testing.T) {
	const url = "https://reviews.example"
	now := time.Now()
	for _, tc := range []struct {
		name                                         string
		gitlabURL, gitlabUser, gerritURL, gerritUser string
		selected                                     string
		success                                      time.Time
		lastError                                    string
		want                                         string
	}{
		{name: "unconfigured", want: "unconfigured"},
		{name: "invalid connection", gitlabURL: "secret-invalid-url", want: "error"},
		{name: "watch-only", gitlabURL: url, want: "partial"},
		{name: "initial", gitlabURL: url, gitlabUser: "alice", want: "initial"},
		{name: "confirmed", gitlabURL: url, gitlabUser: "alice", success: now.Add(-time.Minute), want: "confirmed"},
		{name: "overdue", gitlabURL: url, gitlabUser: "alice", success: now.Add(-30 * time.Minute), want: "partial"},
		{name: "failed after success", gitlabURL: url, gitlabUser: "alice", success: now.Add(-time.Minute), lastError: "source error", want: "error"},
		{name: "mixed scope", gitlabURL: url, gitlabUser: "alice", gerritURL: url, success: now.Add(-time.Minute), want: "partial"},
		{name: "selected scope", gitlabURL: url, gitlabUser: "alice", gerritURL: url, selected: "gitlab", success: now.Add(-time.Minute), want: "confirmed"},
		{name: "unsupported scope", gitlabURL: url, gitlabUser: "alice", selected: "other", success: now.Add(-time.Minute), want: "unconfigured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PMC_GITLAB_URL", tc.gitlabURL)
			t.Setenv("PMC_GITLAB_USER", tc.gitlabUser)
			t.Setenv("PMC_GITLAB_PROJECTS", "")
			t.Setenv("PMC_GITLAB_DISCOVERY", "")
			t.Setenv("PMC_GERRIT_URL", tc.gerritURL)
			t.Setenv("PMC_GERRIT_USER", tc.gerritUser)
			t.Setenv("PMC_GERRIT_TOKEN", "")
			t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "15m")
			db, err := platform.Open(":memory:", ledger.Migration, Migration)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if !tc.success.IsZero() {
				svc := loadService(db)
				if _, err := db.Exec("INSERT INTO observer_discovery (source_key, last_success_at, last_error) VALUES (?, ?, ?)",
					svc.sources[0].key(svc.settings.history), timestamp(tc.success), tc.lastError); err != nil {
					t.Fatal(err)
				}
			}
			got, err := Coverage(context.Background(), db, tc.selected)
			if err != nil || got != tc.want {
				t.Fatalf("Coverage = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestDiscoveryWindowDoesNotReuseUnboundedOrDifferentScope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()
	t.Setenv("PMC_GITLAB_URL", server.URL)
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GITLAB_PROJECTS", "")
	t.Setenv("PMC_GITLAB_DISCOVERY", "true")
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_HISTORY", "96h")
	_, db, _ := testObserverService(t)
	s := loadService(db)
	checked := timestamp(time.Now())
	_, err := db.Exec(`INSERT INTO observer_discovery(source_key,cursor,checked_at,last_success_at) VALUES (?,?,?,?)`,
		"gitlab:"+server.URL+":alice:", checked, checked, checked)
	if err != nil {
		t.Fatal(err)
	}
	verify := func(want string) {
		t.Helper()
		got, err := Coverage(t.Context(), db, "gitlab")
		if err != nil || got != want {
			t.Fatalf("coverage: %q error %v, want %q", got, err, want)
		}
	}
	verify("initial")
	if err := s.runDiscovery(t.Context()); err != nil {
		t.Fatal(err)
	}
	verify("confirmed")
	t.Setenv("PMC_SCM_HISTORY", "1440h")
	verify("initial")
	status, err := Status(t.Context(), db)
	if err != nil || status[0].Cursor != "" || status[0].LastSuccessAt != "" {
		t.Fatalf("wider scope reused old cursor: %+v, %v", status, err)
	}
	s = loadService(db)
	if err := s.runDiscovery(t.Context()); err != nil {
		t.Fatal(err)
	}
	verify("confirmed")
	// Switching back must scan the whole configured window, even if a provider
	// made an older change visible while a narrower scope was running.
	if err := reconcileIntervals(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_SCM_HISTORY", "96h")
	s = loadService(db)
	if err := reconcileIntervals(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	verify("initial")
	if err := s.runDiscovery(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_SCM_HISTORY", "1440h")
	s = loadService(db)
	if err := reconcileIntervals(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	verify("initial")
	if err := s.runDiscovery(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := reconcileIntervals(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	verify("confirmed")
}

func TestWatchOnlyStatusRetainsLastSuccessfulListCheck(t *testing.T) {
	t.Setenv("PMC_GITLAB_URL", "https://gitlab.example.test")
	t.Setenv("PMC_GITLAB_USER", "reviewer")
	t.Setenv("PMC_GITLAB_DISCOVERY", "false")
	handler, db, _ := testObserverService(t)
	service := loadService(db)
	checked := timestamp(time.Now())
	if _, err := db.Exec("INSERT INTO observer_discovery(source_key,checked_at,last_success_at) VALUES (?,?,?)",
		service.sources[0].key(service.settings.history), checked, checked); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Items []SourceStatus
	}
	request(t, handler, http.MethodGet, "/discovery", "", http.StatusOK, &response)
	source := response.Items[0]
	if source.DiscoveryEnabled || source.Status != "disabled" || source.LastSuccessAt != checked || source.DiscoveryCoverage != "partial" {
		t.Fatalf("watch-only source with a previous success: %+v", source)
	}
}
