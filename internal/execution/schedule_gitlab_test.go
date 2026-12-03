package execution_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func openGitLabWaitFixture(t *testing.T, path string, extraMigrations ...string) (*sql.DB, http.Handler) {
	t.Helper()
	migrations := []string{ledger.Migration, mission.Migration, execution.Migration, execution.ScheduleReceiptsMigration,
		execution.ConcurrencyMigration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration,
		execution.ModelPolicyMigration, execution.GitLabMergeWaitMigration}
	db, err := platform.Open(path, append(migrations, extraMigrations...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	router := chi.NewRouter()
	ledger.Register(router, db)
	execution.Register(router, db)
	return db, router
}

func TestGitLabMergeWaitSettlesWithoutDispatchWhenMergePrecedesArm(t *testing.T) {
	for _, delay := range []time.Duration{-time.Second, 0} {
		t.Run(delay.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pmc.db")
			db, router := openGitLabWaitFixture(t, path)
			work := request(t, router, "POST", "/work", `{"title":"Check the original Work"}`, "", 201)["id"].(string)
			artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/88","work_id":%q}`, work), "", 201)["id"].(string)
			baseline := time.Now().Add(-time.Minute)
			setSCMDetail(t, db, artifact, baseline, `{"provider":"gitlab","merge":"open"}`)
			arm := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q,"request_id":"wait-88"}`, work, artifact)
			schedule := request(t, router, "POST", "/schedules", arm, "", 201)
			id := schedule["id"].(string)
			schedulePath := "/schedules/" + id
			armed, err := time.Parse(time.RFC3339Nano, schedule["created_at"].(string))
			if err != nil {
				t.Fatal(err)
			}
			format := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000000000Z") }
			mergedAt := format(armed.Add(delay))
			setSCMDetail(t, db, artifact, time.Now(), `{"provider":"gitlab","merge":"merged"}`)
			if got := request(t, router, "GET", schedulePath, "", "", 200); got["state"] != "active" || got["merge_wait_outcome"] != nil {
				t.Fatalf("missing exact merge time must leave the wait active: %v", got)
			}
			providerAt := time.Now()
			facts := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, mergedAt)
			var receipt map[string]any
			for range 3 {
				setSCMDetail(t, db, artifact, providerAt, facts)
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				db, router = openGitLabWaitFixture(t, path)
				got := request(t, router, "GET", schedulePath, "", "", 200)
				if got["state"] != "completed" || got["revision"] != float64(2) || got["last_dispatch_at"] != nil || got["latest_run"] != nil || got["merge_followup_state"] != nil {
					t.Fatalf("pre-arm merge should settle the wait without dispatch: %v", got)
				}
				proof, ok := got["merge_wait_outcome"].(map[string]any)
				if !ok || proof["reason"] != "merged_before_arm" || proof["artifact_id"] != artifact || proof["work_id"] != work ||
					proof["merged_at"] != mergedAt || proof["baseline_at"] != format(baseline) || proof["armed_at"] != format(armed) ||
					proof["scm_activity_at"] != format(providerAt) || proof["observed_at"] == "" || proof["observed_at"] == nil {
					t.Fatalf("missing proof of pre-arm merge: %v", got)
				}
				if receipt != nil && !reflect.DeepEqual(receipt, proof) {
					t.Fatalf("repeated Watch changed the saved outcome: %v to %v", receipt, proof)
				}
				receipt = proof
			}
			items := request(t, router, "GET", "/schedules?state=completed&target="+work, "", "", 200)["items"].([]any)
			if len(items) != 1 || !reflect.DeepEqual(items[0].(map[string]any)["merge_wait_outcome"], receipt) {
				t.Fatalf("list omitted the saved outcome: %v", items)
			}
			if retry := request(t, router, "POST", "/schedules", arm, "", 201); !reflect.DeepEqual(retry, schedule) {
				t.Fatalf("original arm receipt changed: %v", retry)
			}
			request(t, router, "PATCH", schedulePath, `{"state":"cancelled","revision":2}`, "", 409)
			if got := lookupPending(t, router, "/pending?state=all&target="+work); len(got) != 0 {
				t.Fatalf("pre-arm merge created a Work input: %v", got)
			}
			if got := request(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any); len(got) != 0 {
				t.Fatalf("pre-arm merge created a Run: %v", got)
			}
			events := request(t, router, "GET", "/events?kind=schedule.gitlab_merge_before_arm", "", "", 200)["items"].([]any)
			if len(events) != 1 || events[0].(map[string]any)["actionable"] != false {
				t.Fatalf("expected one non-actionable terminal event: %v", events)
			}
		})
	}
}

func TestGitLabMergeWaitWatchAdvancesRevisionBeforeOperatorWrites(t *testing.T) {
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Check the queued result"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/89","work_id":%q}`, work), "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	arm := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact)
	schedule := request(t, router, "POST", "/schedules", arm, "", 201)
	path := "/schedules/" + schedule["id"].(string)
	stale := request(t, router, "GET", path, "", "", 200)
	merged := time.Now()
	facts := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.UTC().Format(time.RFC3339Nano))
	setSCMDetail(t, db, artifact, merged, facts)
	queuePath := "/pending?target=" + work
	queued := lookupPending(t, router, queuePath)
	if len(queued) != 1 || queued[0].(map[string]any)["waiting"] != nil {
		t.Fatalf("expected exactly one claimable input: %v", queued)
	}
	request(t, router, "PATCH", path, fmt.Sprintf(`{"state":"paused","revision":%.0f}`, stale["revision"]), "", 409)
	request(t, router, "POST", path+"/cancel", fmt.Sprintf(`{"revision":%.0f,"request_id":"stale-cancel"}`, stale["revision"]), "", 409)
	current := request(t, router, "GET", path, "", "", 200)
	if current["state"] != "completed" || current["merge_followup_state"] != "queued" || current["revision"] != stale["revision"].(float64)+1 || current["merge_wait_outcome"] != nil {
		t.Fatalf("unexpected queued schedule state: %v", current)
	}
	request(t, router, "PATCH", path, fmt.Sprintf(`{"state":"paused","revision":%.0f}`, current["revision"]), "", 409)
	request(t, router, "POST", path+"/pause", "", "", 409)
	setSCMDetail(t, db, artifact, merged, facts)
	if again := lookupPending(t, router, queuePath); !reflect.DeepEqual(again, queued) {
		t.Fatalf("stale actions or repeated Watch changed the queued input: %v to %v", queued, again)
	}
	cancel := fmt.Sprintf(`{"revision":%.0f,"request_id":"confirmed-cancel"}`, current["revision"])
	cancelled := request(t, router, "POST", path+"/cancel", cancel, "", 200)
	if retry := request(t, router, "POST", path+"/cancel", cancel, "", 200); !reflect.DeepEqual(cancelled, retry) {
		t.Fatalf("explicit cancel lost its receipt: %v to %v", cancelled, retry)
	}
	if got := lookupPending(t, router, queuePath+"&state=cancelled"); len(got) != 1 || got[0].(map[string]any)["id"] != queued[0].(map[string]any)["id"] {
		t.Fatalf("explicit cancellation lost the input's identity: %v", got)
	}
}

func TestLegacyQueuedGitLabMergeWaitSurvivesRevisionUpgrade(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	path := filepath.Join(t.TempDir(), "pmc.db")
	db, router := openGitLabWaitFixture(t, path)
	work := request(t, router, "POST", "/work", `{"title":"Preserve the prior queued input"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/90","work_id":%q}`, work), "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	arm := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact)
	schedule := request(t, router, "POST", "/schedules", arm, "", 201)["id"].(string)
	merged := time.Now()
	setSCMDetail(t, db, artifact, merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.UTC().Format(time.RFC3339Nano)))
	// v3 used the arm revision for the schedule and its pending input even after Watch.
	fixture(t, db, "UPDATE schedules SET revision=1 WHERE id=?", schedule)
	fixture(t, db, "UPDATE pending_events SET schedule_revision=1 WHERE schedule_id=?", schedule)
	var oldID, oldEvent, oldPayload string
	if err := db.QueryRow(`SELECT p.id,p.event_id,e.payload FROM pending_events p JOIN events e ON e.id=p.event_id WHERE p.schedule_id=?`, schedule).
		Scan(&oldID, &oldEvent, &oldPayload); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, router = openGitLabWaitFixture(t, path, execution.GitLabMergeWaitRevisionMigration)
	schedulePath := "/schedules/" + schedule
	if current := request(t, router, "GET", schedulePath, "", "", 200); current["revision"] != float64(2) || current["merge_followup_state"] != "queued" {
		t.Fatalf("migration did not advance the old dispatched revision: %v", current)
	}
	request(t, router, "PATCH", schedulePath, `{"state":"cancelled","revision":1}`, "", 409)
	queued := lookupPending(t, router, "/pending?target="+work)
	if len(queued) != 1 || queued[0].(map[string]any)["id"] != oldID || queued[0].(map[string]any)["event_id"] != oldEvent || queued[0].(map[string]any)["waiting"] != nil {
		t.Fatalf("upgrade or stale action changed the queued Work input: %v", queued)
	}
	var payload string
	if err := db.QueryRow("SELECT payload FROM events WHERE id=?", oldEvent).Scan(&payload); err != nil || payload != oldPayload {
		t.Fatalf("migration changed the original event: %s, err=%v", payload, err)
	}
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		current := request(t, router, "GET", schedulePath, "", "", 200)
		run, _ := current["latest_run"].(map[string]any)
		return run["status"] == "finished"
	})
	if handled := lookupPending(t, router, "/pending?state=handled&target="+work); len(handled) != 1 || handled[0].(map[string]any)["id"] != oldID {
		t.Fatalf("worker did not claim the migrated input using its original proof: %v", handled)
	}
}

func TestGitLabMergeWaitAliasKeepsEligibleInputWhenCanonicalWaitDidNotDispatch(t *testing.T) {
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Resolve the MR's two saved locators"}`, "", 201)["id"].(string)
	register := func(project string) string {
		t.Helper()
		uri := "https://gitlab.example.test/team/" + project + "/-/merge_requests/91"
		return request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q}`, uri, work), "", 201)["id"].(string)
	}
	alias, canonical := register("old-project"), register("new-project")
	const key = "gitlab:https://gitlab.example.test/9!91"
	fixture(t, db, "UPDATE artifacts SET canonical_key=? WHERE id=?", key, canonical)
	baseline := time.Now().Add(-time.Minute)
	for _, artifact := range []string{alias, canonical} {
		setSCMDetail(t, db, artifact, baseline, `{"provider":"gitlab","merge":"open"}`)
	}
	arm := func(artifact string) string {
		t.Helper()
		return request(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)["id"].(string)
	}
	first := arm(alias)
	merged := time.Now()
	second := arm(canonical)
	facts := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.UTC().Format(time.RFC3339Nano))
	setSCMDetail(t, db, alias, merged, facts)
	setSCMDetail(t, db, canonical, merged, facts)
	if current := request(t, router, "GET", "/schedules/"+second, "", "", 200); current["merge_wait_outcome"] == nil {
		t.Fatalf("canonical receipt must describe the missed registration: %v", current)
	}
	queuePath := "/pending?target=" + work
	queued := lookupPending(t, router, queuePath)
	if len(queued) != 1 || queued[0].(map[string]any)["schedule_id"] != first {
		t.Fatalf("only the earlier arm should have dispatched: %v", queued)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := ledger.Observe(t.Context(), tx, alias, ledger.Observation{CanonicalKey: key, ExternalUpdatedAt: merged.UTC().Format(time.RFC3339Nano), Snapshot: json.RawMessage(facts)}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if current := request(t, router, "GET", "/schedules/"+first, "", "", 200); current["timing_spec"] != canonical || current["merge_followup_state"] != "queued" {
		t.Fatalf("identity consolidation withdrew the eligible input: %v", current)
	}
	if got := lookupPending(t, router, queuePath); len(got) != 1 || got[0].(map[string]any)["id"] != queued[0].(map[string]any)["id"] || got[0].(map[string]any)["waiting"] != nil {
		t.Fatalf("identity consolidation changed the existing eligible input: %v", got)
	}
}

func TestLinkedGitLabMergeWaitRecordsOneWorkInput(t *testing.T) {
	db, router := scmWindowRouter(t)
	work := request(t, router, "POST", "/work", `{"title":"Verify the merged change"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/8","work_id":%q}`, work), "", 201)["id"].(string)
	setSCMDetail(t, db, artifact, time.Now().Add(-time.Hour), `{"provider":"gitlab","merge":"open"}`)
	arm := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q,"request_id":"wait-8"}`, work, artifact)
	schedule := request(t, router, "POST", "/schedules", arm, "", 201)
	if schedule["timing_kind"] != "gitlab_merged" || schedule["timing_spec"] != artifact || schedule["next_due_at"] != nil || schedule["state"] != "active" {
		t.Fatalf("expected an armed Work condition without a clock deadline, got %v", schedule)
	}
	if got := lookupPending(t, router, "/pending?target="+work); len(got) != 0 {
		t.Fatalf("open MR dispatched: %v", got)
	}
	merged := time.Now().UTC()
	facts := fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.Format(time.RFC3339Nano))
	for range 2 {
		setSCMDetail(t, db, artifact, merged, facts)
	}
	pending := lookupPending(t, router, "/pending?target="+work)
	if len(pending) != 1 {
		t.Fatalf("wanted exactly one merge input, got %v", pending)
	}
	input := pending[0].(map[string]any)
	if input["kind"] != "schedule.gitlab_merged" || input["target"] != work || input["schedule_id"] != schedule["id"] || input["payload"].(map[string]any)["artifact_id"] != artifact {
		t.Fatalf("merge evidence or Work target missing: %v", input)
	}
	if got := request(t, router, "GET", "/schedules/"+schedule["id"].(string), "", "", 200); got["state"] != "completed" || got["last_dispatch_at"] == nil {
		t.Fatalf("one-shot schedule lost its dispatch receipt: %v", got)
	}
	if got := request(t, router, "POST", "/schedules", arm, "", 201); got["id"] != schedule["id"] || got["state"] != "active" {
		t.Fatalf("retry should return original arm receipt: %v", got)
	}
}

func TestGitLabWaitStopsWhenScopeIsWithdrawn(t *testing.T) {
	for _, action := range []string{"unlink", "hide", "manage", "pause Work", "cancel", "queued-unlink", "queued-pause Work"} {
		t.Run(action, func(t *testing.T) {
			db, r := scmWindowRouter(t)
			work := request(t, r, "POST", "/work", `{"title":"Original Work"}`, "", 201)["id"].(string)
			artifact := request(t, r, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/12","work_id":%q}`, work), "", 201)["id"].(string)
			setSCMDetail(t, db, artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
			original := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact)
			schedule := request(t, r, "POST", "/schedules", original, "", 201)
			request(t, r, "POST", "/schedules", original, "", 409)
			path := "/schedules/" + schedule["id"].(string)
			deliver := func() {
				merged := time.Now()
				setSCMDetail(t, db, artifact, merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.UTC().Format(time.RFC3339Nano)))
			}
			if action == "queued-unlink" || action == "queued-pause Work" {
				deliver()
			}
			want := "cancelled"
			switch action {
			case "unlink", "queued-unlink":
				link := "/work/" + work + "/artifacts/" + artifact
				request(t, r, "DELETE", link, "", "", 200)
				request(t, r, "POST", link, `{}`, "", 200)
			case "hide":
				request(t, r, "PATCH", "/artifacts/"+artifact, `{"hidden":true}`, "", 200)
				request(t, r, "PATCH", "/artifacts/"+artifact, `{"hidden":false}`, "", 200)
			case "manage":
				request(t, r, "PATCH", "/artifacts/"+artifact, `{"management_mode":"managed","primary_followup_ref":"self"}`, "", 200)
				request(t, r, "PATCH", "/artifacts/"+artifact, `{"management_mode":"tracked"}`, "", 200)
			case "pause Work", "queued-pause Work":
				if action == "pause Work" {
					want = "paused"
				}
				request(t, r, "PATCH", "/work/"+work, `{"status":"paused"}`, "", 200)
				request(t, r, "PATCH", "/work/"+work, `{"status":"open"}`, "", 200)
			case "cancel":
				request(t, r, "POST", path+"/cancel", "", "", 200)
			}
			if action != "queued-unlink" && action != "queued-pause Work" {
				deliver()
			}
			if got := request(t, r, "GET", path, "", "", 200); got["state"] != want {
				t.Errorf("withdrawn condition is %v", got["state"])
			}
			if got := lookupPending(t, r, "/pending?target="+work); len(got) != 0 {
				t.Errorf("withdrawn condition reappeared as input: %v", got)
			}
		})
	}
}

func TestMergeWaitRequiresVerifiedPostArmProviderTime(t *testing.T) {
	db, r := scmWindowRouter(t)
	w := request(t, r, "POST", "/work", `{"title":"Verify the source timestamp"}`, "", 201)["id"].(string)
	a := request(t, r, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/group/p/-/merge_requests/7","work_id":%q}`, w), "", 201)["id"].(string)
	arm := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, w, a)
	request(t, r, "POST", "/schedules", arm, "", 409) // No Watch baseline.
	earlier := time.Now().Add(-time.Minute)
	setSCMDetail(t, db, a, earlier, `{"provider":"gitlab","merge":"open"}`)
	for _, extra := range []string{`"prompt":"run a pipeline"`, `"skill":"deploy"`, `"after":"1s"`, `"model":"new"`, `"role":"manager"`, `"session_id":"n"`, `"cwd":"/"`} {
		request(t, r, "POST", "/schedules", arm[:len(arm)-1]+","+extra+"}", "", 400)
	}
	path := "/schedules/" + request(t, r, "POST", "/schedules", arm, "", 201)["id"].(string)
	mergedData := func(at time.Time) string {
		return fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, at.UTC().Format(time.RFC3339Nano))
	}
	for _, facts := range []string{`{"provider":"gitlab","merge":"unknown"}`, `{"provider":"gitlab","merge":"merged"}`, `{"provider":"gitlab","merge":"merged","merged_at":"undated"}`, mergedData(earlier), mergedData(time.Now().Add(time.Hour))} {
		setSCMDetail(t, db, a, time.Now(), facts)
		if got := lookupPending(t, r, "/pending?target="+w); len(got) != 0 {
			t.Fatalf("ambiguous or pre-arm fact triggered: %s %v", facts, got)
		}
		if got := request(t, r, "GET", path, "", "", 200); got["state"] != "active" || got["merge_wait_outcome"] != nil {
			t.Fatalf("ambiguous fact settled the wait: %s %v", facts, got)
		}
	}
	opened := time.Now()
	setSCMDetail(t, db, a, opened, `{"provider":"gitlab","merge":"open"}`)
	setSCMDetail(t, db, a, opened, mergedData(opened))
	if pending := lookupPending(t, r, "/pending?target="+w); len(pending) != 0 {
		t.Fatalf("equal-time contradictory open and merged produced an input: %v", pending)
	}
	merged := time.Now()
	setSCMDetail(t, db, a, merged, `{"provider":"gitlab","merge":"merged"}`)
	setSCMDetail(t, db, a, merged, mergedData(merged))
	if pending := lookupPending(t, r, "/pending?target="+w); len(pending) != 1 {
		t.Fatalf("completed timestamp proof should release one wait: %v", pending)
	}
	request(t, r, "POST", "/schedules", arm, "", 409)
}

func TestMergedArtifactAliasArmsOnlyCanonicalGitLabWait(t *testing.T) {
	db, r := scmWindowRouter(t)
	w := request(t, r, "POST", "/work", `{"title":"Verify an old MR link"}`, "", 201)["id"].(string)
	a := request(t, r, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/31","work_id":%q}`, w), "", 201)["id"].(string)
	// Existing installations retain old artifact IDs after identity consolidation.
	fixture(t, db, "INSERT INTO artifact_redirects(id,artifact_id) VALUES(?,?)", "A_old", a)
	setSCMDetail(t, db, a, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	arm := func(id, requestID string) string {
		return fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q,"request_id":%q}`, w, id, requestID)
	}
	for range 2 {
		schedule := request(t, r, "POST", "/schedules", arm("A_old", "old-id"), "", 201)
		if schedule["timing_spec"] != a {
			t.Fatalf("old ID should resolve to a single current MR: %v", schedule)
		}
	}
	request(t, r, "POST", "/schedules", arm(a, "separate-request"), "", 409)
	request(t, r, "POST", "/schedules", arm(a, "old-id"), "", 409)
}

func TestGitLabMergeTimeMustAgreeWithDatedDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		preArm      bool
	}{
		{name: "post-arm-open-list", state: "open"}, {name: "post-arm-merged-list", state: "merged"},
		{name: "pre-arm-open-list", state: "open", preArm: true}, {name: "pre-arm-merged-list", state: "merged", preArm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, r := scmWindowRouter(t)
			work := request(t, r, "POST", "/work", `{"title":"Check evidence"}`, "", 201)["id"].(string)
			artifact := request(t, r, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/28","work_id":%q}`, work), "", 201)["id"].(string)
			setSCMDetail(t, db, artifact, time.Now().Add(-time.Hour), `{"provider":"gitlab","merge":"open"}`)
			schedule := request(t, r, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)["id"].(string)
			merged := time.Now()
			if tc.preArm {
				merged = merged.Add(-time.Minute)
			}
			listed := time.Now()
			if tc.state == "merged" {
				listed = merged.Add(-time.Minute)
			}
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := ledger.MergeDiscoveryEvidence(t.Context(), tx, artifact, ledger.DiscoveryEvidence{Merge: tc.state, UpdatedAt: listed}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			setSCMDetail(t, db, artifact, time.Now(), fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.UTC().Format(time.RFC3339Nano)))
			if got := lookupPending(t, r, "/pending?target="+work); len(got) != 0 {
				t.Fatalf("merge time contradicts dated %s listing, got %v", tc.state, got)
			}
			if got := request(t, r, "GET", "/schedules/"+schedule, "", "", 200); got["state"] != "active" || got["merge_wait_outcome"] != nil {
				t.Fatalf("contradictory detail settled the wait: %v", got)
			}
		})
	}
}
