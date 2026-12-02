package ledger_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestDeliverySummarySeparatesOwnershipAndScopeCoverage(t *testing.T) {
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "5m")
	t.Setenv("PMC_GITLAB_USER", "reviewer")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	coverage := "unconfigured"
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return coverage, nil }))

	initial := request(t, app, http.MethodGet, "/navigation/counts", "", http.StatusOK)
	if initial["delivery"] != nil || initial["delivery_coverage"] != "unconfigured" {
		t.Fatalf("unconfigured SCM appeared to confirm a count: %v", initial)
	}

	at := time.Now().UTC()
	mine := createMR(t, app, 1, "")
	observe(t, db, mine, ledger.Observation{
		ObservedAt: at.Format(time.RFC3339Nano), Snapshot: json.RawMessage(`{"revision":"one","merge":"open","mergeability":"eligible","review":"approved"}`),
	})
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var reviewerIDs [2]string
	for i := range reviewerIDs {
		uri := fmt.Sprintf("https://gitlab.example.org/review/peer/-/merge_requests/%d", i+10)
		record, err := ledger.RegisterArtifact(context.Background(), tx,
			ledger.ArtifactInput{URI: uri, DiscoveryReasons: []string{"review_requested"}})
		if err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		reviewerIDs[i] = record.ID
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for i, id := range reviewerIDs {
		observe(t, db, id, ledger.Observation{
			ObservedAt: at.Add(time.Duration(-i) * time.Hour).Format(time.RFC3339Nano),
			Snapshot:   json.RawMessage(`{"revision":"peer","merge":"open","mergeability":"eligible","review":"pending","review_assignment":"assigned","review_assignment_account":"reviewer"}`),
		})
	}
	coverage = "confirmed"
	result := request(t, app, http.MethodGet, "/delivery/summary", "", http.StatusOK)
	expect := func(scope, metric string, value float64, state string) {
		t.Helper()
		scoped := result[scope].(map[string]any)
		if scoped["counts"].(map[string]any)[metric] != value || scoped["coverage"].(map[string]any)["state"] != state {
			t.Fatalf("scope %s expected %s=%v with %s coverage, got %v", scope, metric, value, state, scoped)
		}
	}
	expect("mine", "ready", 1, "confirmed")
	expect("review", "ready", 0, "partial")
	expect("review", "open", 1, "partial")
	expect("all", "ready", 1, "partial")
	expect("all", "pending", 1, "partial")
	final := request(t, app, http.MethodGet, "/navigation/counts", "", http.StatusOK)
	if final["delivery"] != float64(1) || final["delivery_coverage"] != "confirmed" {
		t.Fatalf("reviewer work entered the sidebar ownership scope: %v", final)
	}
}

func TestOverviewDeskAndWorkFilterShareLiveOperationalFacts(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "true")
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), ledger.Migration, mission.Migration, execution.Migration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	ledger.Register(app, db)
	mission.Register(app, db)
	execution.Register(app, db)
	createWork := func(title, status string) string {
		t.Helper()
		return request(t, app, http.MethodPost, "/work", fmt.Sprintf(`{"title":%q,"status":%q}`, title, status),
			http.StatusCreated)["id"].(string)
	}
	waitingIDs := []string{createWork("Wait for reply", "open"), createWork("Wait for schedule", "open")}
	request(t, app, http.MethodPost, "/attentions", fmt.Sprintf(`{"question":"Proceed?","target_type":"work","target_id":%q}`, waitingIDs[0]), http.StatusCreated)
	request(t, app, http.MethodPost, "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"role":"worker","after":"48h","prompt":"Inspect after shipping"}`, waitingIDs[1]), http.StatusCreated)
	queued := createWork("Queue a worker", "open")
	request(t, app, http.MethodPost, "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"role":"worker","prompt":"Continue shipping"}`, queued), http.StatusAccepted)
	createWork("Unarranged", "open")
	createWork("Paused", "paused")

	now := time.Now().UTC()
	week := request(t, app, http.MethodPost, "/plans", fmt.Sprintf(`{"title":"Current week","scope":"week","period_start":%q,"period_end":%q,"status":"active"}`,
		now.AddDate(0, 0, -2).Format("2006-01-02"), now.AddDate(0, 0, 4).Format("2006-01-02")), http.StatusCreated)
	request(t, app, http.MethodPost, "/plans/"+week["id"].(string)+"/entries", fmt.Sprintf(
		`{"target_type":"work","target_id":%q,"title":"This week's focus","status":"committed","focus_order":1}`, queued), http.StatusCreated)

	desk := request(t, app, http.MethodGet, "/overview/desk?state=waiting&limit=1", "", http.StatusOK)
	counts := desk["counts"].(map[string]any)
	ops := desk["operations"].(map[string]any)
	if counts["all"] != float64(4) || counts["waiting"] != float64(2) || counts["queued"] != float64(1) ||
		ops["queued"] != float64(1) || desk["next_offset"] != float64(1) {
		t.Fatalf("work lifecycle or distinct pending count mismatch: %v", desk)
	}
	focus := desk["focus"].([]any)
	if len(focus) != 1 || focus[0].(map[string]any)["target_id"] != queued {
		t.Fatalf("missing linked weekly focus: %v", focus)
	}

	first := request(t, app, http.MethodGet, "/work?status=open&operational=waiting&limit=1", "", http.StatusOK)
	cursor := first["next_cursor"].(string)
	second := request(t, app, http.MethodGet, "/work?status=open&operational=waiting&limit=1&cursor="+url.QueryEscape(cursor), "", http.StatusOK)
	items := append(first["items"].([]any), second["items"].([]any)...)
	if len(items) != 2 || items[0].(map[string]any)["id"] == items[1].(map[string]any)["id"] {
		t.Fatalf("work cursor repeated or omitted a waiting row: %v", items)
	}
	for _, raw := range items {
		row := raw.(map[string]any)
		if row["operational"] != "waiting" || row["operational_reason"] == "" {
			t.Fatalf("work filter and badge disagree: %v", row)
		}
	}
}

func TestReadyCoverageIgnoresUnavailableExternalReviewStatus(t *testing.T) {
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) {
		return "confirmed", nil
	}))
	id := createMR(t, app, 99, "")
	observe(t, db, id, ledger.Observation{
		Snapshot: json.RawMessage(`{"revision":"head","merge":"open","mergeability":"blocked"}`),
	})
	queue := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)
	coverage := queue["coverage"].(map[string]any)
	if len(queue["items"].([]any)) != 0 || coverage["state"] != "confirmed" || coverage["confirmed_zero"] != true {
		t.Fatalf("explicit blocked status should confirm an empty ready queue: %v", queue)
	}
	summary := request(t, app, http.MethodGet, "/delivery/summary", "", http.StatusOK)
	for _, name := range []string{"mine", "all"} {
		scope := summary[name].(map[string]any)
		ready := scope["ready_coverage"].(map[string]any)
		if scope["counts"].(map[string]any)["ready"] != float64(0) ||
			ready["state"] != coverage["state"] || ready["confirmed_zero"] != coverage["confirmed_zero"] {
			t.Fatalf("ready coverage disagrees with the queue (%s): %v", name, scope)
		}
		if scope["coverage"].(map[string]any)["state"] != "partial" {
			t.Fatalf("generic coverage hid the unknown external review field (%s): %v", name, scope)
		}
	}
}

func TestLegacyOwnershipUsesIdentifiedOwnerAndKeepsOpaqueRowsUncertain(t *testing.T) {
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GERRIT_USER", "alice")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) {
		return "confirmed", nil
	}))
	for _, tc := range []struct {
		uri, snapshot string
	}{
		{"https://gitlab.example.org/t/r/-/merge_requests/1", `{"revision":"head","merge":"open","mergeability":"eligible","author":{"username":"Alice"}}`},
		{"https://gerrit.example.org/c/t/r/+/2", `{"revision":"head","merge":"open","mergeability":"eligible","owner":{"username":"Alice"}}`},
		{"https://gerrit.example.org/c/t/r/+/3", `{"revision":"head","merge":"open","mergeability":"eligible","owner":{"name":"Unidentified Reviewer"}}`},
	} {
		row := request(t, app, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, tc.uri), http.StatusCreated)
		observe(t, db, row["id"].(string), ledger.Observation{
			Account: "alice", DiscoveryReasons: []string{"owned"}, Snapshot: json.RawMessage(tc.snapshot),
		})
	}
	items := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("recorded usernames should verify two legacy owners: %v", items)
	}
	t.Setenv("PMC_GITLAB_USER", "bob")
	t.Setenv("PMC_GERRIT_USER", "bob")
	queue := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)
	if len(queue["items"].([]any)) != 0 || queue["coverage"].(map[string]any)["state"] != "partial" ||
		queue["coverage"].(map[string]any)["confirmed_zero"] == true {
		t.Fatalf("historical actors leaked into the new account or opaque ownership confirmed zero: %v", queue)
	}
}

func TestOverviewOmitsListConfirmedTerminalChangesWhileWatchIsPending(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	merged := createMR(t, handler, 101, "")
	open := createMR(t, handler, 102, "")
	updated := time.Now().UTC().Format(time.RFC3339Nano)
	for id, state := range map[string]string{merged: "merged", open: "open"} {
		_, err := db.Exec(`UPDATE artifacts SET snapshot_json=json_object('discovered_merge',?,
			'discovered_merge_updated_at',?) WHERE id=?`, state, updated, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	platform.Register(r, db)
	ledger.Register(r, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return "confirmed", nil }))
	nav := request(t, r, http.MethodGet, "/navigation/counts", "", http.StatusOK)
	if nav["delivery"] != float64(1) || nav["delivery_coverage"] != "confirmed" {
		t.Fatalf("sidebar should count one listed open change while details are pending: %v", nav)
	}
	artifacts := request(t, r, http.MethodGet, "/overview", "", http.StatusOK)["artifacts"].([]any)
	if len(artifacts) != 1 || artifacts[0].(map[string]any)["id"] != open {
		t.Fatalf("unexpected active artifacts while detail is pending: %+v", artifacts)
	}
}
