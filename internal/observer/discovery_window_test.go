package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const day = 24 * time.Hour

func TestDiscoveryBoundsEveryRoleStateAndPageByRecentUpdates(t *testing.T) {
	started := time.Now().Truncate(time.Second).Add(-time.Minute).Add(500 * time.Millisecond).UTC()
	window := 60 * day
	atWindow := started.Add(-window)
	for _, provider := range []string{"gitlab", "gerrit"} {
		for _, scenario := range []struct {
			name  string
			after time.Time
			want  time.Time
			count int
		}{
			{"initial", time.Time{}, atWindow, 3},
			{"offline", started.Add(-90 * day), atWindow, 3},
			{"incremental", started.Add(-2 * day), started.Add(-2 * day), 1},
		} {
			t.Run(provider+"/"+scenario.name, func(t *testing.T) {
				type appearance struct {
					role, state string
					page        int
				}
				requested := make(chan appearance, 16)
				scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						t.Errorf("Discovery made a non-read request: %s", r.Method)
						http.Error(w, "method", http.StatusMethodNotAllowed)
						return
					}
					query := r.URL.Query()
					var got appearance
					var lower time.Time
					if provider == "gitlab" {
						if r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo/merge_requests" || query.Get("per_page") != "100" {
							t.Errorf("invalid GitLab project/page scope: %s", r.URL)
						}
						got.role, got.state = "owner", query.Get("state")
						if query.Get("reviewer_username") == "alice" {
							got.role = "reviewer"
						} else if query.Get("author_username") != "alice" {
							t.Errorf("missing GitLab role scope: %s", r.URL)
						}
						got.page, _ = strconv.Atoi(query.Get("page"))
						lower, _ = time.Parse(time.RFC3339, query.Get("updated_after"))
					} else {
						raw := query.Get("q")
						if r.URL.Path != "/changes/" || !strings.Contains(raw, `(project:"team/repo")`) || query.Get("n") != "100" {
							t.Errorf("invalid Gerrit project/page scope: %s", r.URL)
						}
						got.role, got.state = "owner", "opened"
						if strings.HasPrefix(raw, `reviewer:"alice"`) {
							got.role = "reviewer"
						} else if !strings.HasPrefix(raw, `owner:"alice"`) {
							t.Errorf("missing Gerrit role scope: %s", raw)
						}
						if strings.Contains(raw, "status:merged") {
							got.state = "merged"
						}
						got.page, _ = strconv.Atoi(query.Get("S"))
						got.page++
						_, suffix, _ := strings.Cut(raw, `after:"`)
						date, _, _ := strings.Cut(suffix, `"`)
						lower, _ = time.Parse("2006-01-02 15:04:05 -0700", date)
						fmt.Fprintln(w, ")]}'")
					}
					if !lower.Equal(scenario.want.Truncate(time.Second)) {
						t.Errorf("cutoff for %+v: %s, want %s", got, lower, scenario.want.Truncate(time.Second))
						http.Error(w, "bad cutoff", http.StatusBadRequest)
						return
					}
					requested <- got

					// The first row models an update already outside the 60-day
					// window. Created and merged dates are old even for some
					// recent updates; only the update timestamp controls discovery.
					timestamps := map[int]time.Time{
						1: started.Add(-61 * day), 2: started.Add(-59 * day),
						3: atWindow, 4: atWindow.Add(-200 * time.Millisecond),
						5: started.Add(-time.Hour),
					}
					var records []map[string]any
					if got.role == "owner" {
						var numbers []int
						switch {
						case got.state == "merged":
							numbers = []int{5}
						case got.page == 1:
							numbers = []int{1, 2}
						default:
							numbers = []int{3, 4}
						}
						for _, id := range numbers {
							updated := timestamps[id]
							if updated.Before(lower) {
								continue
							}
							date := updated.Format(time.RFC3339Nano)
							if provider == "gitlab" {
								records = append(records, map[string]any{"project_id": 8, "iid": id, "state": got.state,
									"updated_at": date, "created_at": started.Add(-100 * day).Format(time.RFC3339),
									"merged_at": started.Add(-90 * day).Format(time.RFC3339)})
							} else {
								status := "NEW"
								if got.state == "merged" {
									status = "MERGED"
								}
								records = append(records, map[string]any{"_number": id, "project": "team/repo", "status": status,
									"updated": date, "created": started.Add(-100 * day).Format(time.RFC3339),
									"submitted": started.Add(-90 * day).Format(time.RFC3339)})
							}
						}
					}
					if got.state == "opened" && got.page == 1 && len(records) == 1 {
						if provider == "gitlab" {
							w.Header().Set("X-Next-Page", "2")
						} else {
							records[0]["_more_changes"] = true
						}
					}
					if records == nil {
						records = []map[string]any{}
					}
					json.NewEncoder(w).Encode(records)
				}))
				defer scm.Close()
				a, err := newAdapter(sourceConfig{provider: provider, rawURL: scm.URL, user: "alice", projects: []string{"team/repo"}})
				if err != nil {
					t.Fatal(err)
				}
				items, err := a.discover(context.Background(), scenario.after, started, window)
				if err != nil {
					t.Fatal(err)
				}
				if len(items) != scenario.count {
					t.Fatalf("eligible items=%+v, want count=%d", items, scenario.count)
				}
				wantIDs := map[int64]bool{5: true}
				if scenario.count == 3 {
					wantIDs[2], wantIDs[3] = true, true
				}
				for _, item := range items {
					if !wantIDs[item.number] || item.updatedAt.Before(scenario.want) || item.updatedAt.IsZero() {
						t.Fatalf("wrong result, evidence, or exact boundary: %+v", item)
					}
				}
				close(requested)
				seen := map[appearance]bool{}
				for got := range requested {
					seen[got] = true
				}
				for _, role := range []string{"owner", "reviewer"} {
					for _, state := range []string{"opened", "merged"} {
						if !seen[appearance{role, state, 1}] {
							t.Errorf("no request for %s %s", role, state)
						}
					}
				}
				if scenario.count == 3 && !seen[appearance{"owner", "opened", 2}] {
					t.Error("filtered pagination did not request the advertised page")
				}
			})
		}
	}
}

func TestDiscoveryStopsBeforeNextPageOnUnreliableUpdateTime(t *testing.T) {
	started := time.Now().UTC()
	for _, provider := range []string{"gitlab", "gerrit"} {
		for _, faulty := range []struct{ name, timestamp string }{
			{"out of range", started.Add(-61 * day).Format(time.RFC3339)},
			{"future", started.Add(time.Hour).Format(time.RFC3339)},
			{"missing", ""},
			{"malformed", "not a timestamp"},
		} {
			t.Run(provider+"/"+faulty.name, func(t *testing.T) {
				var calls atomic.Int32
				scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					var record map[string]any
					field := "updated_at"
					if provider == "gitlab" {
						w.Header().Set("X-Next-Page", "2")
						record = map[string]any{"project_id": 8, "iid": 1, "state": "opened"}
					} else {
						fmt.Fprintln(w, ")]}'")
						field = "updated"
						record = map[string]any{"_number": 1, "project": "team", "status": "NEW", "_more_changes": true}
					}
					if faulty.timestamp != "" {
						record[field] = faulty.timestamp
					}
					json.NewEncoder(w).Encode([]map[string]any{record})
				}))
				defer scm.Close()
				a, err := newAdapter(sourceConfig{provider: provider, rawURL: scm.URL, user: "alice"})
				if err != nil {
					t.Fatal(err)
				}
				items, err := a.discover(context.Background(), time.Time{}, started, 60*day)
				if err == nil || len(items) != 0 || calls.Load() != 1 {
					t.Fatalf("bad first page should stop Discovery: items=%+v err=%v requests=%d", items, err, calls.Load())
				}
			})
		}
	}
}

func TestGerritSSHDiscoveryUsesTheReportedUpdateTimeAtTheCutoff(t *testing.T) {
	started := time.Now().Truncate(time.Second).Add(-time.Minute).Add(500 * time.Millisecond).UTC()
	cutoff := started.Add(-60 * day)
	for _, tc := range []struct {
		name    string
		updated int64
		present bool
		fails   bool
	}{
		{"first full second inside", cutoff.Unix() + 1, true, false},
		{"reported before exact cutoff", cutoff.Unix(), false, false},
		{"older than issued filter", cutoff.Unix() - 1, false, true},
		{"missing timestamp", 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := fmt.Sprintf(`{"number":17,"project":"team/repo","owner":{"username":"alice"},"status":"NEW","lastUpdated":%d}`, tc.updated)
			program := preferencesExecutable(t, fmt.Sprintf(`
for last; do :; done
case "$last" in
  *'after:"%s"'*) ;;
  *) exit 29 ;;
esac
case "$last" in
  *'owner:"alice" status:open'*) printf '%%s\n' '%s' '{"type":"stats","rowCount":1,"moreChanges":false}' ;;
  *) printf '%%s\n' '{"type":"stats","rowCount":0,"moreChanges":false}' ;;
esac
`, cutoff.Format("2006-01-02 15:04:05 -0700"), results))
			a, err := newAdapter(sourceConfig{provider: "gerrit", transport: "ssh", rawURL: "https://review.example.test", user: "alice",
				executable: program, sshAlias: "fake-scm", projects: []string{"team/repo"}})
			if err != nil {
				t.Fatal(err)
			}
			items, err := a.discover(context.Background(), time.Time{}, started, 60*day)
			if (err != nil) != tc.fails || (len(items) != 0) != tc.present {
				t.Fatalf("unexpected discovery result: items=%+v err=%v", items, err)
			}
			if tc.present && (len(items) != 1 || items[0].updatedAt.Unix() != tc.updated) {
				t.Fatalf("SSH changed the source timestamp: items=%+v", items)
			}
		})
	}
}
