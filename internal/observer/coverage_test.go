package observer

import (
	"context"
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
				if _, err := db.Exec("INSERT INTO observer_discovery (source_key, last_success_at, last_error) VALUES (?, ?, ?)",
					"gitlab:"+url+":alice:", timestamp(tc.success), tc.lastError); err != nil {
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
