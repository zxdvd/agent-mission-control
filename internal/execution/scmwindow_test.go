package execution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func scmWindowRouter(t *testing.T) (*sql.DB, http.Handler) {
	t.Helper()
	db, err := platform.Open(filepath.Join(t.TempDir(), "app.db"), ledger.Migration, mission.Migration, execution.Migration, execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	router := chi.NewRouter()
	ledger.Register(router, db)
	execution.Register(router, db)
	return db, router
}

func setSCMDetail(t *testing.T, db *sql.DB, artifact string, when time.Time, facts string) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var external string
	if !when.IsZero() {
		external = when.UTC().Format(time.RFC3339Nano)
	}
	_, err = ledger.Observe(ctx, tx, artifact, ledger.Observation{
		Status: "synced", ExternalUpdatedAt: external, Snapshot: json.RawMessage(facts),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func lookupPending(t *testing.T, r http.Handler, path string) []any {
	t.Helper()
	return request(t, r, http.MethodGet, path, "", "", 200)["items"].([]any)
}

func TestAgedSCMObservationsRemainHistoryAndDoNotRequeueOnRevival(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	t.Setenv("PMC_SCM_HISTORY", "2h")
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"In-window work"}`, "", 201)["id"].(string)
	id := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/project/repo/-/merge_requests/5"}`, "", 201)["id"].(string)
	binding := `{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":"` + work + `"}`
	request(t, router, "PATCH", "/artifacts/"+id, binding, "", 200)
	now := time.Now()
	setSCMDetail(t, db, id, now.Add(-time.Hour), `{"merge":"open","revision":"head","feedback":[{"key":"old","message":"old feedback"}]}`)
	active := lookupPending(t, router, "/pending?target="+work)
	if len(active) != 1 {
		t.Fatalf("expected one work-bound pending observation before it aged out: %v", active)
	}
	previous := active[0].(map[string]any)
	t.Setenv("PMC_SCM_HISTORY", "30m")
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool { return len(lookupPending(t, router, "/pending?target="+work)) == 0 })
	archived := lookupPending(t, router, "/pending?target="+work+"&state=expired")
	if len(archived) != 1 || archived[0].(map[string]any)["id"] != previous["id"] {
		t.Fatalf("aged source input did not keep its history: %v", archived)
	}

	setSCMDetail(t, db, id, now, `{"merge":"open","revision":"head","feedback":[{"key":"old","message":"old feedback"},{"key":"new","message":"new feedback"}]}`)
	// A rebind is another opportunity to accidentally revive historical facts.
	request(t, router, "PATCH", "/artifacts/"+id, `{"management_mode":"tracked"}`, "", 200)
	request(t, router, "PATCH", "/artifacts/"+id, binding, "", 200)
	active = lookupPending(t, router, "/pending?target="+work)
	if len(active) != 1 || active[0].(map[string]any)["event_id"] == previous["event_id"] {
		t.Fatalf("new detail should produce only its new activity: %v", active)
	}
}

func TestOldArtifactTimerDefersAndManualRunAndWorkTimerRemainAvailable(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	t.Setenv("PMC_SCM_HISTORY", "30m")
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Independent work schedule"}`, "", 201)["id"].(string)
	id := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/project/repo/-/merge_requests/7","work_id":"`+work+`"}`, "", 201)["id"].(string)
	now := time.Now()
	setSCMDetail(t, db, id, now.Add(-time.Hour), `{"merge":"open","revision":"head"}`)
	artifactTimer := request(t, router, "POST", "/schedules", `{"target_kind":"artifact","target":"`+id+`","prompt":"Scheduled review check","at":"2020-01-01T00:00:00Z"}`, "", 201)
	workTimer := request(t, router, "POST", "/schedules", `{"target_kind":"work","target":"`+work+`","prompt":"Scheduled work check","at":"2020-01-01T00:00:00Z"}`, "", 201)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool { return len(lookupPending(t, router, "/pending?target="+work)) == 1 })
	workPending := lookupPending(t, router, "/pending?target="+work)[0].(map[string]any)
	if workPending["schedule_id"] != workTimer["id"] {
		t.Fatalf("ordinary work scheduler incorrectly viewed as an Artifact timer: %v", workPending)
	}
	timerURL := "/schedules/" + artifactTimer["id"].(string)
	timer := request(t, router, "GET", timerURL, "", "", 200)
	if timer["last_dispatch_at"] != nil || timer["next_due_at"] != artifactTimer["next_due_at"] || timer["target_status"] != "outside_activity_window" {
		t.Fatalf("out-of-window timer was advanced or mislabeled: %v", timer)
	}
	manual := request(t, router, "POST", "/runs", `{"target_kind":"artifact","target":"`+id+`","prompt":"Explicit check on older artifact"}`, "", 202)
	if manual["status"] != "queued" || manual["waiting"].(map[string]any)["code"] == "artifact_outside_window" {
		t.Fatalf("manual dispatch was treated as background work: %v", manual)
	}

	setSCMDetail(t, db, id, now, `{"merge":"open","revision":"head"}`)
	waitFor(t, func() bool {
		return request(t, router, "GET", timerURL, "", "", 200)["state"] == "completed"
	})
	inputs := lookupPending(t, router, "/pending?target="+id)
	if len(inputs) != 2 {
		t.Fatalf("one-time check should dispatch once after real activity returns: %v", inputs)
	}

	// A previously queued timed input also waits while the target is old,
	// preserving the operator's schedule and the same pending ID.
	t.Setenv("PMC_SCM_HISTORY", "1ns")
	for _, item := range lookupPending(t, router, "/pending?target="+id) {
		p := item.(map[string]any)
		if p["schedule_id"] == artifactTimer["id"] {
			if p["waiting"].(map[string]any)["code"] != "artifact_outside_window" || p["state"] != "queued" {
				t.Fatalf("already-queued timer lost its readiness reason or its input: %v", p)
			}
		}
	}
}

func configureSCMWindowRuntime(t *testing.T) {
	t.Helper()
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_SCM_HISTORY", "1h")
	root := t.TempDir()
	hc := filepath.Join(root, "hc-fixture")
	launcher := `#!/bin/sh
case "$1" in
run|get) printf '%s\n' '{"address":"t1","state":"live"}' ;;
ls) printf '%s\n' '{"terminals":[{"address":"t1","state":"live"}]}' ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(hc, []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"PMC_HC_BIN": hc, "PMC_CODEX_BIN": hc, "PMC_CLI_BIN": hc,
		"PMC_AGENT_CWD": root, "PMC_RUNTIME_DIR": filepath.Join(root, "runtime"),
	} {
		t.Setenv(name, value)
	}
}

func TestUnconfirmedSCMActivityDoesNotAuthorizeAutomaticRun(t *testing.T) {
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	id := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/project/repo/-/merge_requests/59"}`, "", 201)["id"].(string)
	request(t, router, "PATCH", "/artifacts/"+id, `{"management_mode":"managed","primary_followup_ref":"self"}`, "", 200)
	now := time.Now()
	setSCMDetail(t, db, id, now, `{"merge":"open","revision":"head","feedback":[{"key":"legacy","message":"A legacy queued observation"}]}`)
	// An older database has a delivery timestamp but no per-input provider
	// activity. A retained current snapshot cannot supply that missing proof.
	if _, err := db.Exec(`UPDATE events SET payload=json_remove(payload,'$.scm_activity_at') WHERE artifact_id=?`, id); err != nil {
		t.Fatal(err)
	}
	waiting := lookupPending(t, router, "/pending?target="+id)
	if len(waiting) != 1 || waiting[0].(map[string]any)["waiting"].(map[string]any)["code"] != "artifact_activity_unknown" {
		t.Fatalf("legacy receipt masqueraded as remote proof: %v", waiting)
	}
	setSCMDetail(t, db, id, time.Time{}, `{"merge":"open","revision":"head","scm_detail_activity_unconfirmed":true,"feedback":[{"key":"legacy","message":"A legacy queued observation"},{"key":"unknown","message":"New fact without confirmed source timing"}]}`)
	if got := lookupPending(t, router, "/pending?target="+id); len(got) != 1 {
		t.Fatalf("unconfirmed provider time created an automatic input: %v", got)
	}

	schedule := request(t, router, "POST", "/schedules", `{"target_kind":"artifact","target":"`+id+`","prompt":"Deferred scheduled review","at":"2020-01-01T00:00:00Z"}`, "", 201)
	explicit := request(t, router, "POST", "/runs", `{"target_kind":"artifact","target":"`+id+`","prompt":"Explicit inspection"}`, "", 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		return request(t, router, "GET", "/runs/"+explicit, "", "", 200)["status"] == "running"
	})
	claimed := lookupPending(t, router, "/pending?target="+id+"&state=claimed")
	if len(claimed) != 1 || claimed[0].(map[string]any)["kind"] != "manual" {
		t.Fatalf("explicit claim included an unverified automatic input: %v", claimed)
	}
	detail := request(t, router, "GET", "/schedules/"+schedule["id"].(string), "", "", 200)
	if detail["target_status"] != "activity_unconfirmed" || detail["last_dispatch_at"] != nil {
		t.Fatalf("missing detail authorized the scheduled check or showed the wrong reason: %v", detail)
	}
}

func TestDiscoveryLifecycleHoldsAutomaticWorkUntilMatchingDetail(t *testing.T) {
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Explicit work"}`, "", 201)["id"].(string)
	id := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/project/repo/-/merge_requests/8","work_id":"`+work+`"}`, "", 201)["id"].(string)
	request(t, router, "PATCH", "/artifacts/"+id, `{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":"`+work+`"}`, "", 200)
	now := time.Now()
	setSCMDetail(t, db, id, now.Add(-time.Minute), `{"merge":"open","revision":"head","feedback":[{"key":"old","message":"Open review feedback"}]}`)
	prev := lookupPending(t, router, "/pending?target="+work)
	if len(prev) != 1 {
		t.Fatalf("missing pending detail input before discovery: %v", prev)
	}
	discovery := now.UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := db.Exec(`UPDATE artifacts SET snapshot_json=json_set(snapshot_json,
		'$.discovered_updated_at',?,'$.discovered_merge','merged','$.discovered_merge_updated_at',?) WHERE id=?`, discovery, discovery, id); err != nil {
		t.Fatal(err)
	}
	waiting := lookupPending(t, router, "/pending?target="+work)
	if len(waiting) != 1 {
		t.Fatalf("discovery changed the queued inputs: %v", waiting)
	}
	blocker, _ := waiting[0].(map[string]any)["waiting"].(map[string]any)
	if blocker["code"] != "artifact_activity_unknown" {
		t.Fatalf("superseded open detail still authorized automatic work: %v", waiting)
	}

	schedule := request(t, router, "POST", "/schedules", `{"target_kind":"artifact","target":"`+id+`","prompt":"Scheduled artifact check","at":"2020-01-01T00:00:00Z"}`, "", 201)
	manual := request(t, router, "POST", "/runs", `{"target_kind":"artifact","target":"`+id+`","prompt":"Explicit artifact inspection"}`, "", 202)["id"].(string)
	stop := startWorker(t, db)
	waitFor(t, func() bool {
		return request(t, router, "GET", "/runs/"+manual, "", "", 200)["status"] == "running"
	})
	stop()
	claimed := lookupPending(t, router, "/pending?state=claimed")
	if len(claimed) != 1 || claimed[0].(map[string]any)["kind"] != "manual" {
		t.Fatalf("explicit run consumed an input based on superseded detail: %v", claimed)
	}
	timerPath := "/schedules/" + schedule["id"].(string)
	timer := request(t, router, "GET", timerPath, "", "", 200)
	if timer["target_status"] != "activity_unconfirmed" || timer["last_dispatch_at"] != nil {
		t.Fatalf("timer dispatched using superseded detail: %v", timer)
	}

	work = request(t, router, "POST", "/work", `{"title":"New responsibility"}`, "", 201)["id"].(string)
	request(t, router, "PATCH", "/artifacts/"+id, `{"primary_followup_kind":"work","primary_followup_ref":"`+work+`"}`, "", 200)
	rebound := lookupPending(t, router, "/pending?target="+work)
	if len(rebound) != 1 {
		t.Fatalf("rebind lost a temporarily held observation: %v", rebound)
	}
	reboundInput := rebound[0].(map[string]any)
	blocker, _ = reboundInput["waiting"].(map[string]any)
	if reboundInput["event_id"] != prev[0].(map[string]any)["event_id"] || blocker["code"] != "artifact_activity_unknown" {
		t.Fatalf("rebind changed the held source or let it dispatch: %v", reboundInput)
	}

	setSCMDetail(t, db, id, now, `{"merge":"merged","revision":"head","feedback":[{"key":"old","message":"Open review feedback"},{"key":"new","message":"Verified post-merge feedback"}]}`)
	active := lookupPending(t, router, "/pending?target="+work)
	if len(active) != 2 {
		t.Fatalf("matching detail did not preserve pending work or queue new confirmed feedback: %v", active)
	}
	for _, item := range active {
		blocker, _ := item.(map[string]any)["waiting"].(map[string]any)
		if blocker["code"] == "artifact_activity_unknown" {
			t.Fatalf("matching confirmation still blocked an eligible input: %v", item)
		}
	}
	timer = request(t, router, "GET", timerPath, "", "", 200)
	if timer["target_status"] == "activity_unconfirmed" {
		t.Fatalf("matching detail did not restore the timer: %v", timer)
	}
}
