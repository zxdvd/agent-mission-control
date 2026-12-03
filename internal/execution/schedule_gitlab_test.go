package execution_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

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
	for _, action := range []string{"unlink", "hide", "manage", "pause Work", "cancel", "queued-unlink"} {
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
			if action == "queued-unlink" {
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
			case "pause Work":
				want = "paused"
				request(t, r, "PATCH", "/work/"+work, `{"status":"paused"}`, "", 200)
				request(t, r, "PATCH", "/work/"+work, `{"status":"open"}`, "", 200)
			case "cancel":
				request(t, r, "POST", path+"/cancel", "", "", 200)
			}
			if action != "queued-unlink" {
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
	request(t, r, "POST", "/schedules", arm, "", 201)
	mergedData := func(at time.Time) string {
		return fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, at.UTC().Format(time.RFC3339Nano))
	}
	for _, facts := range []string{`{"provider":"gitlab","merge":"unknown"}`, `{"provider":"gitlab","merge":"merged"}`, mergedData(earlier), mergedData(time.Now().Add(time.Hour))} {
		setSCMDetail(t, db, a, time.Now(), facts)
		if got := lookupPending(t, r, "/pending?target="+w); len(got) != 0 {
			t.Fatalf("ambiguous or pre-arm fact triggered: %s %v", facts, got)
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
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			db, r := scmWindowRouter(t)
			work := request(t, r, "POST", "/work", `{"title":"Check evidence"}`, "", 201)["id"].(string)
			artifact := request(t, r, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/28","work_id":%q}`, work), "", 201)["id"].(string)
			setSCMDetail(t, db, artifact, time.Now().Add(-time.Hour), `{"provider":"gitlab","merge":"open"}`)
			request(t, r, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, work, artifact), "", 201)
			merged := time.Now()
			listed := time.Now()
			if state == "merged" {
				listed = merged.Add(-time.Minute)
			}
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := ledger.MergeDiscoveryEvidence(t.Context(), tx, artifact, ledger.DiscoveryEvidence{Merge: state, UpdatedAt: listed}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			setSCMDetail(t, db, artifact, time.Now(), fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, merged.UTC().Format(time.RFC3339Nano)))
			if got := lookupPending(t, r, "/pending?target="+work); len(got) != 0 {
				t.Fatalf("merge time contradicts dated %s listing, got %v", state, got)
			}
		})
	}
}
