package ledger_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestDeliveryWindowPreservesHistoryAndConfirmsAnEmptyCurrentQueue(t *testing.T) {
	t.Setenv("PMC_SCM_HISTORY", "24h")
	t.Setenv("PMC_GITLAB_USER", "alice")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	coverage := "confirmed"
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return coverage, nil }))
	now := time.Now().UTC()
	oldActivity := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	owned := createMR(t, app, 101, "")
	snapshot := `{"revision":"old-head","merge":"open","mergeability":"eligible","review":"approved","owner_assignment":"owned","owner_assignment_account":"alice"}`
	observe(t, db, owned, ledger.Observation{
		ExternalUpdatedAt: oldActivity, DiscoveryReasons: []string{"owned"}, Snapshot: json.RawMessage(snapshot),
	})
	stale := createMR(t, app, 102, "")
	observe(t, db, stale, ledger.Observation{
		ObservedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), ExternalUpdatedAt: oldActivity,
		DiscoveryReasons: []string{"owned"}, Snapshot: json.RawMessage(snapshot),
	})
	review := createMR(t, app, 103, "")
	observe(t, db, review, ledger.Observation{
		ObservedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), ExternalUpdatedAt: oldActivity,
		DiscoveryReasons: []string{"review_requested"}, Snapshot: json.RawMessage(`{"revision":"old-review","merge":"open","review":"pending","owner_assignment":"not_owned","owner_assignment_account":"alice","review_assignment":"assigned","review_assignment_account":"alice"}`),
	})
	note := request(t, app, http.MethodPost, "/artifacts", `{"uri":"https://example.invalid/delivery-note","title":"Local delivery note"}`, http.StatusCreated)["id"].(string)
	get := func(path string) map[string]any { return request(t, app, http.MethodGet, path, "", http.StatusOK) }
	if row := get("/artifacts/" + owned); row["id"] != owned {
		t.Fatalf("an expired artifact lost its detail: %v", row)
	}
	if all := get("/delivery?audience=all&view=all")["items"].([]any); len(all) != 4 {
		t.Fatalf("expired data or the manual artifact disappeared from history: %v", all)
	}
	if explicit := get("/artifacts?merge=open")["items"].([]any); len(explicit) != 3 {
		t.Fatalf("explicit open-artifact query lost historical rows: %v", explicit)
	}
	for _, path := range []string{"/delivery?view=ready", "/delivery?audience=review&view=all", "/delivery?audience=all&view=ready"} {
		result := get(path)
		status := result["coverage"].(map[string]any)
		if len(result["items"].([]any)) != 0 || status["state"] != "confirmed" || status["confirmed_zero"] != true {
			t.Fatalf("expired facts contaminated the current queue %s: %v", path, result)
		}
	}
	if mine := get("/delivery?audience=mine&view=all")["items"].([]any); len(mine) != 1 || mine[0].(map[string]any)["id"] != note {
		t.Fatalf("Mine should keep the manual local artifact and omit aged SCM work: %v", mine)
	}
	rollup := get("/delivery/summary")
	all := rollup["all"].(map[string]any)
	if counts := all["counts"].(map[string]any); counts["all"] != float64(4) || counts["ready"] != float64(0) || counts["sync"] != float64(0) {
		t.Fatalf("summary should count retained history separately from current work: %v", all)
	}
	if nav := get("/navigation/counts"); nav["delivery"] != float64(0) || nav["delivery_coverage"] != "confirmed" {
		t.Fatalf("expired rows corrupted the sidebar count: %v", nav)
	}

	coverage = "error"
	failed := get("/delivery?view=ready")["coverage"].(map[string]any)
	if failed["state"] != "error" || failed["confirmed_zero"] != false {
		t.Fatalf("failed source was mistaken for an empty current queue: %v", failed)
	}
	if nav := get("/navigation/counts"); nav["delivery"] != nil || nav["delivery_coverage"] != "error" {
		t.Fatalf("failed source was mistaken for a zero sidebar count: %v", nav)
	}
	coverage = "confirmed"
	missing := createMR(t, app, 105, "")
	// An upgraded database can contain a locally successful detail with no
	// provider timestamp. The cached fields remain readable but cannot prove readiness.
	if _, err := db.Exec(`UPDATE artifacts SET observed_at=?,sync_status='synced',snapshot_json=? WHERE id=?`,
		now.Format(time.RFC3339Nano), snapshot, missing); err != nil {
		t.Fatal(err)
	}
	if ready := get("/delivery?view=ready")["items"].([]any); len(ready) != 0 {
		t.Fatalf("a timestamp-less historical snapshot was reported ready: %v", ready)
	}
	unknown := get("/delivery?view=ready")["coverage"].(map[string]any)
	if unknown["state"] != "partial" || unknown["confirmed_zero"] != false {
		t.Fatalf("a missing provider timestamp was mistaken for proof of archival: %v", unknown)
	}
}

func TestFreshDiscoveryDoesNotMakeSupersededDetailReady(t *testing.T) {
	t.Setenv("PMC_SCM_HISTORY", "24h")
	t.Setenv("PMC_GITLAB_USER", "alice")
	_, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	ledger.Register(app, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return "confirmed", nil }))
	id := createMR(t, app, 104, "")
	now := time.Now().UTC()
	discoveredActivity := now.Add(-time.Minute).Format(time.RFC3339Nano)
	state := json.RawMessage(fmt.Sprintf(`{"revision":"old-head","merge":"open","mergeability":"eligible","review":"approved","discovered_updated_at":%q}`, discoveredActivity))
	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), Snapshot: state})
	list := request(t, app, http.MethodGet, "/delivery?audience=mine&view=all", "", http.StatusOK)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["delivery"].(map[string]any)["freshness"] != "stale" {
		t.Fatalf("discovery should recover current visibility but leave superseded detail stale: %v", list)
	}
	result := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)
	status := result["coverage"].(map[string]any)
	if len(result["items"].([]any)) != 0 || status["state"] != "partial" || status["confirmed_zero"] != false {
		t.Fatalf("new list evidence should leave readiness unknown until detail catches up: %v", result)
	}
	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: discoveredActivity, Snapshot: state})
	confirmed := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)
	if items := confirmed["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Fatalf("matching fresh detail should recover readiness: %v", confirmed)
	}
}
