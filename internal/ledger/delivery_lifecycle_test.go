package ledger_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestDeliveryUsesListLifecycleBeforeDetail(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	merged := createMR(t, app, 177, "")
	open := createMR(t, app, 178, "")
	updated := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	created := updated.Add(-3 * time.Hour)
	for state, id := range map[string]string{"merged": merged, "open": open} {
		// Seed the facts an authoritative Discovery read would store before Watch runs.
		snapshot := fmt.Sprintf(`{"discovered_merge":%q,"discovered_merge_updated_at":%q,"discovered_updated_at":%q,"external_created_at":%q}`, state,
			updated.Format(time.RFC3339Nano), updated.Format(time.RFC3339Nano), created.Format(time.RFC3339Nano))
		if _, err := db.Exec("UPDATE artifacts SET snapshot_json=? WHERE id=?", snapshot, id); err != nil {
			t.Fatal(err)
		}
	}
	assertOnly := func(path, id string) {
		t.Helper()
		rows := request(t, app, http.MethodGet, path, "", http.StatusOK)["items"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != id {
			t.Fatalf("%s should contain only %s: %v", path, id, rows)
		}
		if got := rows[0].(map[string]any)["snapshot"].(map[string]any)["external_created_at"]; got != created.Format(time.RFC3339Nano) {
			t.Fatalf("provider creation date absent from the row: %v", rows[0])
		}
	}
	assertOnly("/delivery?view=merged", merged)
	assertOnly("/delivery?view=open", open)
	if rows := request(t, app, http.MethodGet, "/delivery?view=unconfirmed", "", http.StatusOK)["items"].([]any); len(rows) != 0 {
		t.Fatalf("list-only lifecycle entered the detail-backed deployment queue: %v", rows)
	}
	if row := delivery(t, app, merged, "production"); row["merge"] != "merged" || row["merge_source"] != "discovery" ||
		row["review"] != "unknown" || row["mergeability"] != "unknown" || row["freshness"] != "initial" {
		t.Fatalf("merged list row should present known lifecycle with unknown detail: %v", row)
	}
	summary := request(t, app, http.MethodGet, "/delivery/summary", "", http.StatusOK)["mine"].(map[string]any)["counts"].(map[string]any)
	if summary["open"] != float64(1) || summary["merged"] != float64(1) || summary["ready"] != float64(0) || summary["unconfirmed"] != float64(0) {
		t.Fatalf("summary should count independent lifecycle and detailed readiness: %v", summary)
	}
	history := request(t, app, http.MethodGet, "/delivery?audience=all&view=all", "", http.StatusOK)["items"].([]any)
	if len(history) != 2 {
		t.Fatalf("explicit history should still include both records: %v", history)
	}

	observed := json.RawMessage(`{"merge":"open","revision":"old","mergeability":"eligible","review":"approved","ci":{"status":"success","revision":"old"}}`)
	for _, at := range []time.Time{updated.Add(-time.Second), updated} {
		observe(t, db, merged, ledger.Observation{ExternalUpdatedAt: at.Format(time.RFC3339Nano), Snapshot: observed})
		assertOnly("/delivery?view=merged", merged)
		assertOnly("/delivery?view=open", open)
	}
	if row := delivery(t, app, merged, "production"); row["merge"] != "merged" || row["review"] != "unknown" || row["mergeability"] != "unknown" {
		t.Fatalf("late or conflicting detail changed lifecycle or readiness: %v", row)
	}
}

func TestDeliveryKeepsTerminalLifecycleOnEqualTimeConflict(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	id := createMR(t, app, 179, "")
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	list := ledger.DiscoveryEvidence{Merge: "open", UpdatedAt: at, CreatedAt: at.Add(-time.Hour)}

	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: at.Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"unknown","review":"approved"}`)})
	recordDiscovery(t, db, id, list)
	if row := delivery(t, app, id, "production"); row["merge"] != "open" || row["merge_source"] != "discovery" ||
		row["review"] != "unknown" || row["freshness"] != "stale" {
		t.Fatalf("equal-time unknown detail should preserve listed open state without supplying review: %v", row)
	}

	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: at.Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"merged","review":"approved","revision":"head","ci":{"status":"success","revision":"head"}}`)})
	if row := delivery(t, app, id, "production"); row["merge"] != "merged" || row["merge_source"] != "detail" ||
		row["review"] != "unknown" || row["freshness"] != "stale" {
		t.Fatalf("same-time terminal detail should close active lifecycle and hold detailed evidence: %v", row)
	}
	if rows := request(t, app, http.MethodGet, "/delivery?view=open", "", http.StatusOK)["items"].([]any); len(rows) != 0 {
		t.Fatalf("contradictory list-open evidence put a confirmed terminal hint in the active queue: %v", rows)
	}
	merged := request(t, app, http.MethodGet, "/delivery?view=merged", "", http.StatusOK)["items"].([]any)
	if len(merged) != 1 || merged[0].(map[string]any)["snapshot"].(map[string]any)["ci"] != nil {
		t.Fatalf("equal-time terminal cached CI appeared as current evidence: %v", merged)
	}

	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: at.Add(time.Nanosecond).Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"open","review":"approved","mergeability":"eligible","revision":"new-head"}`)})
	if row := delivery(t, app, id, "production"); row["merge"] != "open" || row["merge_source"] != "detail" ||
		row["review"] != "approved" || row["freshness"] != "fresh" {
		t.Fatalf("genuinely newer provider evidence should recover an applicable detailed observation: %v", row)
	}
	list.UpdatedAt = at.Add(time.Nanosecond)
	recordDiscovery(t, db, id, list)
	if row := delivery(t, app, id, "production"); row["merge_source"] != "detail" {
		t.Fatalf("matching fresh detail should retain source priority: %v", row)
	}
	observe(t, db, id, ledger.Observation{Status: "error", Error: "fixture provider outage"})
	if row := delivery(t, app, id, "production"); row["review"] != "approved" || row["mergeability"] != "eligible" ||
		row["freshness"] != "stale" || row["merge_source"] != "discovery" {
		t.Fatalf("ordinary outage should leave the prior detailed attributes readable as history: %v", row)
	}
	if rows := request(t, app, http.MethodGet, "/delivery?view=ready", "", http.StatusOK)["items"].([]any); len(rows) != 0 {
		t.Fatalf("outdated cached eligibility entered ready view: %v", rows)
	}
}

func TestArtifactAliasMergeKeepsIndependentLifecycleAndCreation(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	canonical := createMR(t, app, 180, "")
	alias := createMR(t, app, 181, "")
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	created := at.Add(-time.Hour)
	key := "gitlab:https://gitlab.example.org/25!180"
	observe(t, db, canonical, ledger.Observation{CanonicalKey: key,
		ExternalUpdatedAt: at.Add(-time.Second).Format(time.RFC3339Nano),
		Snapshot:          json.RawMessage(fmt.Sprintf(`{"merge":"open","revision":"head","external_created_at":%q}`, at.Add(-30*time.Minute).Format(time.RFC3339Nano)))})
	recordDiscovery(t, db, alias, ledger.DiscoveryEvidence{Merge: "merged", UpdatedAt: at, CreatedAt: created})
	observe(t, db, alias, ledger.Observation{CanonicalKey: key,
		ExternalUpdatedAt: at.Format(time.RFC3339Nano), Snapshot: json.RawMessage(`{"merge":"open","revision":"delayed"}`)})
	detail := request(t, app, http.MethodGet, "/artifacts/"+alias, "", http.StatusOK)
	snapshot := detail["snapshot"].(map[string]any)
	if detail["id"] != canonical || detail["delivery"].(map[string]any)["merge"] != "merged" ||
		snapshot["external_created_at"] != created.Format("2006-01-02T15:04:05.000000000Z") || snapshot["revision"] != "head" {
		t.Fatalf("consolidation lost independent list facts or selected late detail: %v", detail)
	}
}

func recordDiscovery(t *testing.T, db *sql.DB, id string, evidence ledger.DiscoveryEvidence) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ledger.MergeDiscoveryEvidence(ctx, tx, id, evidence); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestDelayedDetailCanBackfillCreationWithoutChangingLifecycle(t *testing.T) {
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	id := createMR(t, app, 184, "")
	at := time.Now().UTC().Truncate(time.Second)
	creation := at.Add(-200 * 24 * time.Hour)
	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: at.Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"merged","revision":"current"}`)})
	observe(t, db, id, ledger.Observation{ExternalUpdatedAt: at.Add(-time.Minute).Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(fmt.Sprintf(`{"merge":"open","revision":"old","external_created_at":%q}`, creation.Format(time.RFC3339Nano)))})
	row := request(t, app, http.MethodGet, "/artifacts/"+id, "", http.StatusOK)
	snapshot := row["snapshot"].(map[string]any)
	got, err := time.Parse(time.RFC3339Nano, fmt.Sprint(snapshot["external_created_at"]))
	if err != nil || !got.Equal(creation) || snapshot["merge"] != "merged" || snapshot["revision"] != "current" || row["sync_status"] != "synced" {
		t.Fatalf("late detail should supply only the missing creation date: %v", row)
	}
}
