package observer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGitLabDiscoveryPersistsOnlyExplicitDatedLifecycleWithoutDetail(t *testing.T) {
	created := time.Now().Add(-80 * 24 * time.Hour).Truncate(time.Millisecond)
	merged := time.Now().Add(-3 * time.Minute).Truncate(time.Millisecond)
	unknown := merged.Add(time.Minute)
	laterUnknown := unknown.Add(30 * time.Second)
	var blockedReads atomic.Int32
	var refreshing atomic.Bool
	instance := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/merge_requests" {
			blockedReads.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		query := r.URL.Query()
		if refreshing.Load() {
			if query.Get("author_username") == "alice" && query.Get("state") == "opened" {
				fmt.Fprintf(w, `[{"project_id":8,"iid":2,"state":"reopened","updated_at":%q}]`, timestamp(merged.Add(-time.Second)))
			} else if query.Get("author_username") == "alice" && query.Get("state") == "merged" {
				fmt.Fprintf(w, `[{"project_id":8,"iid":2,"updated_at":%q}]`, timestamp(laterUnknown))
			} else {
				fmt.Fprint(w, "[]")
			}
			return
		}
		switch {
		case query.Get("author_username") == "alice" && query.Get("state") == "opened":
			fmt.Fprintf(w, `[{"project_id":8,"iid":2,"updated_at":%q},
				{"project_id":8,"iid":3,"state":"locked","updated_at":%q,"created_at":%q},
				{"project_id":8,"iid":4,"state":"closed","updated_at":%q,"created_at":1234},
				{"project_id":8,"iid":5,"state":"opened","updated_at":%q,"created_at":%q}]`,
				timestamp(unknown), timestamp(unknown), timestamp(created), timestamp(unknown),
				timestamp(unknown), timestamp(unknown.Add(time.Hour)))
		case query.Get("author_username") == "alice" && query.Get("state") == "merged":
			fmt.Fprintf(w, `[{"project_id":8,"iid":2,"state":"merged","updated_at":%q,"created_at":%q},
				{"project_id":8,"iid":5,"state":"merged","updated_at":%q}]`,
				timestamp(merged), timestamp(created), timestamp(unknown))
		default:
			fmt.Fprint(w, "[]")
		}
	}))
	t.Cleanup(instance.Close)
	t.Setenv("PMC_GITLAB_URL", instance.URL)
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GITLAB_PROJECTS", "")
	t.Setenv("PMC_GITLAB_DISCOVERY", "true")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")
	t.Setenv("PMC_SCM_OVERLAP", "10m")
	t.Setenv("PMC_SCM_HISTORY", "1440h")

	handler, _, start := testObserverService(t)
	start()
	initial := awaitDiscovery(t, handler, "gitlab", "synced")
	var list struct{ Items []ledger.Artifact }
	request(t, handler, http.MethodGet, "/artifacts", "", http.StatusOK, &list)
	if len(list.Items) != 4 {
		t.Fatalf("want 4 discovered items, got %+v", list.Items)
	}
	var mergedID string
	for _, item := range list.Items {
		item = awaitArtifact(t, handler, item.ID, "error", "")
		var snapshot map[string]any
		if err := json.Unmarshal(item.Snapshot, &snapshot); err != nil {
			t.Fatal(err)
		}
		if item.ObservedAt != "" || item.ExternalUpdatedAt != "" || snapshot["merge"] != nil ||
			snapshot["discovered_updated_at"] != timestamp(unknown) {
			t.Fatalf("Discovery must not manufacture detailed evidence for %s: %+v", item.CanonicalKey, snapshot)
		}
		switch item.CanonicalKey {
		case "gitlab:" + instance.URL + "/8!2":
			mergedID = item.ID
			if snapshot["discovered_merge"] != "merged" || snapshot["discovered_merge_updated_at"] != timestamp(merged) ||
				snapshot["external_created_at"] != timestamp(created) {
				t.Fatalf("missing explicit lifecycle and creation evidence: %+v", snapshot)
			}
		case "gitlab:" + instance.URL + "/8!3":
			if snapshot["discovered_merge"] != nil || snapshot["discovered_merge_updated_at"] != nil || snapshot["external_created_at"] != timestamp(created) {
				t.Fatalf("independent creation evidence was lost or lifecycle was inferred: %+v", snapshot)
			}
		case "gitlab:" + instance.URL + "/8!4":
			if snapshot["discovered_merge"] != "closed" || snapshot["discovered_merge_updated_at"] != timestamp(unknown) || snapshot["external_created_at"] != nil {
				t.Fatalf("malformed optional creation time disrupted explicit closed lifecycle: %+v", snapshot)
			}
		case "gitlab:" + instance.URL + "/8!5":
			if snapshot["discovered_merge"] != "merged" || snapshot["discovered_merge_updated_at"] != timestamp(unknown) || snapshot["external_created_at"] != nil {
				t.Fatalf("same-time terminal evidence lost precedence or future creation was retained: %+v", snapshot)
			}
		default:
			t.Fatalf("unexpected discovery item: %s", item.CanonicalKey)
		}
	}
	if blockedReads.Load() < 4 {
		t.Fatal("fixture did not block all Watch details")
	}
	var status struct {
		Items []struct {
			Provider          string `json:"provider"`
			DiscoveryCoverage string `json:"discovery_coverage"`
			LastSuccessAt     string `json:"last_success_at"`
		}
	}
	request(t, handler, http.MethodGet, "/discovery", "", http.StatusOK, &status)
	var coverage, checked string
	for _, source := range status.Items {
		if source.Provider == "gitlab" {
			coverage, checked = source.DiscoveryCoverage, source.LastSuccessAt
		}
	}
	if coverage != "confirmed" || checked != initial.LastSuccessAt {
		t.Fatalf("want confirmed GitLab list coverage at %s after detail failures, got %q at %q", initial.LastSuccessAt, coverage, checked)
	}

	refreshing.Store(true)
	request(t, handler, http.MethodPost, "/discovery/refresh?provider=gitlab", "", http.StatusAccepted, nil)
	if later := awaitDiscovery(t, handler, "gitlab", "synced"); later.LastSuccessAt == initial.LastSuccessAt {
		t.Fatalf("fixture did not complete the second Discovery query: %+v", later)
	}
	var item ledger.Artifact
	request(t, handler, http.MethodGet, "/artifacts/"+mergedID, "", http.StatusOK, &item)
	var snapshot map[string]any
	if err := json.Unmarshal(item.Snapshot, &snapshot); err != nil || snapshot["discovered_updated_at"] != timestamp(laterUnknown) ||
		snapshot["discovered_merge"] != "merged" || snapshot["discovered_merge_updated_at"] != timestamp(merged) {
		t.Fatalf("older explicit state or newer unknown state overwrote prior dated evidence: %+v", snapshot)
	}
}

func TestGerritRESTPersistsDiscoveryAndWatchEvidenceIndependently(t *testing.T) {
	created := time.Now().Add(-72 * 24 * time.Hour).UTC().Truncate(time.Millisecond)
	updated := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	const wireTime = "2006-01-02 15:04:05.000"
	instance := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/changes/4/detail" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprintln(w, ")]}'")
		switch r.URL.Path {
		case "/changes/":
			if !strings.HasPrefix(r.URL.Query().Get("q"), `owner:"alice" status:open `) {
				fmt.Fprint(w, "[]")
				return
			}
			fmt.Fprintf(w, `[{"_number":4,"project":"review","status":"ABANDONED","created":%q,"updated":%q},
				{"_number":5,"project":"review","status":"NEW","updated":%q}]`,
				created.Format(wireTime), updated.Format(wireTime), updated.Format(wireTime))
		case "/changes/5/detail":
			fmt.Fprintf(w, `{"_number":5,"project":"review","status":"MERGED","created":%q,"updated":%q}`,
				created.Format(wireTime), updated.Add(time.Second).Format(wireTime))
		case "/changes/5/comments":
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected Gerrit path %s", r.URL.Path)
		}
	}))
	t.Cleanup(instance.Close)
	t.Setenv("PMC_GERRIT_URL", instance.URL)
	t.Setenv("PMC_GERRIT_TRANSPORT", "http")
	t.Setenv("PMC_GERRIT_TOKEN", "")
	t.Setenv("PMC_GERRIT_USER", "alice")
	t.Setenv("PMC_GERRIT_PROJECTS", "")
	t.Setenv("PMC_GERRIT_DISCOVERY", "true")
	t.Setenv("PMC_GITLAB_URL", "")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")
	t.Setenv("PMC_SCM_HISTORY", "1440h")

	handler, _, start := testObserverService(t)
	start()
	awaitDiscovery(t, handler, "gerrit", "synced")
	var list struct{ Items []ledger.Artifact }
	request(t, handler, http.MethodGet, "/artifacts", "", http.StatusOK, &list)
	if len(list.Items) != 2 {
		t.Fatalf("want 2 Gerrit changes, got %+v", list.Items)
	}
	for _, item := range list.Items {
		var detail string
		state := "error"
		discovered := "abandoned"
		if item.CanonicalKey == "gerrit:"+instance.URL+"/5" {
			state, detail, discovered = "synced", "merged", "open"
		}
		item = awaitArtifact(t, handler, item.ID, state, detail)
		var snapshot map[string]any
		if err := json.Unmarshal(item.Snapshot, &snapshot); err != nil {
			t.Fatal(err)
		}
		if snapshot["discovered_merge"] != discovered || snapshot["discovered_merge_updated_at"] != timestamp(updated) ||
			snapshot["external_created_at"] != timestamp(created) {
			t.Fatalf("Gerrit evidence is missing or was conflated: %+v", snapshot)
		}
	}
}
