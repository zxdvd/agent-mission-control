package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestGerritReviewResumesOnlyTheExplicitOriginalOwner(t *testing.T) {
	watch := func(uri, key, project, scope string) bool {
		return strings.HasPrefix(uri, "https://review.example.test/c/tools/sample/+/") &&
			strings.HasPrefix(key, "gerrit:review.example.test/") && project == "tools/sample" &&
			(scope == "fixture-watch-ssh" || scope == "fixture-watch-http")
	}
	db, chat, router := openChatWithWatches(t, filepath.Join(t.TempDir(), "review.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	}, execution.WatchMatchers{Gerrit: watch})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db, watch)
	installDelegatingDSH(t, root)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	const grant = "Keep checking the original sample review. Read its current version and record local verification evidence on its Work."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Samples","profile":"dsh","prompt":%q,"ongoing_project":true}}`, grant)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope"}}`, grant, args))
	runningChat(t, chat)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
	work := call("POST", "/work", fmt.Sprintf(`{"title":"Verify the existing review","mission_id":%q}`, project), "", 201)["id"].(string)
	register := func(number int, relation string) string {
		t.Helper()
		uri := fmt.Sprintf("https://review.example.test/c/tools/sample/+/%d", number)
		return call("POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q,"relation":%q}`, uri, work, relation), "", 201)["id"].(string)
	}
	managed, related, tracked := register(51, "produces"), register(52, "related"), register(53, "produces")
	call("PATCH", "/artifacts/"+managed, fmt.Sprintf(`{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":%q}`, work), "", 200)

	proposal := waitTurn(t, router, sendTurn(t, router, "direction", grant).ID, "answered")
	var confirmation managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"approve","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
	owner := waitTurn(t, router, confirmation.ID, "answered").RunID
	if owner == "" {
		t.Fatal("confirmed project has no native Manager run")
	}
	stop := start()
	token := waitChatToken(t, root, router, owner)
	call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"On the original review, waiting for reviewer evidence","evidence_refs":[%q]}`, work, managed), token, 201)
	finish := func(run, token string) {
		t.Helper()
		call("POST", "/checkpoint", `{"summary":"Recorded evidence on the original Work","project_disposition":"waiting","next":"Wait for the external reviewer's next verified response."}`, token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool { return call("GET", "/runs/"+run, "", "", 200)["status"] == "finished" })
	}
	finish(owner, token)
	stop()

	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	now := time.Now().Add(-time.Minute).Truncate(time.Second)
	type note struct {
		key, updated string
		patch        int
	}
	clean, conflict := false, true
	transport := "ssh"
	var mergedAt string
	observe := func(id string, number, seconds int, conflict *bool, notes ...note) {
		t.Helper()
		at := now.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
		feedback := make([]map[string]any, 0, len(notes))
		for _, entry := range notes {
			feedback = append(feedback, map[string]any{
				"key": entry.key, "kind": "comment", "patchset": entry.patch, "path": "fixture.go", "actor": "reviewer",
				"observed_comment_at": entry.updated, "body": "Private provider review text",
			})
		}
		fields := map[string]any{
			"provider": "gerrit", "transport": transport, "gerrit_project": "tools/sample", "gerrit_status": "NEW",
			"change_number": number, "patchset": 2, "branch": "main", "change_id": fmt.Sprintf("I%d", number),
			"revision": head, "merge": "open", "feedback": feedback, "feedback_coverage": "partial",
		}
		if conflict != nil {
			fields["gerrit_conflict"] = *conflict
		}
		if mergedAt != "" {
			fields["merge"], fields["gerrit_status"] = "merged", "MERGED"
			fields["gerrit_merged_at"], fields["gerrit_merge_source"] = mergedAt, "rest_submitted"
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		key := fmt.Sprintf("gerrit:review.example.test/%d", number)
		if _, err := ledger.Observe(t.Context(), tx, id, ledger.Observation{
			CanonicalKey: key, ObservedAt: at, CheckedAt: at, ExternalUpdatedAt: at, GerritWatchScope: "fixture-watch-" + transport,
			Snapshot: raw,
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	at := func(seconds int) string {
		return now.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
	}
	first := note{"gerrit:comment:real-1", at(3), 2}
	old := note{"gerrit:comment:old", at(-1), 2}
	sameSecond := note{"gerrit:comment:not-newer", at(0), 2}
	previousPatch := note{"gerrit:comment:old-patch", at(2), 1}
	synthetic := note{"gerrit:comment:ssh-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", at(2), 2}
	for i, id := range []string{managed, related, tracked} {
		observe(id, 51+i, 0, nil)
		observe(id, 51+i, 2, nil, old, sameSecond, previousPatch, synthetic)
	}
	pending := func() []any { return call("GET", "/pending?state=queued", "", "", 200)["items"].([]any) }
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("backfilled, obsolete patch or generated comments woke a Manager or Worker: %v", queue)
	}
	for i, id := range []string{managed, related, tracked} {
		observe(id, 51+i, 4, nil, first, old)
		observe(id, 51+i, 5, nil, first, old)
	}
	queue := pending()
	if len(queue) != 1 || queue[0].(map[string]any)["artifact_id"] != managed {
		t.Fatalf("one real new comment should wake the explicitly managed Work only: %v", queue)
	}
	startOwner := func() (string, string) {
		t.Helper()
		stop = start()
		var runID string
		waitAction(t, func() bool {
			for _, raw := range call("GET", "/runs?role=manager", "", "", 200)["items"].([]any) {
				if run := raw.(map[string]any); run["id"] != owner && run["status"] == "running" {
					runID = run["id"].(string)
					return true
				}
			}
			return false
		})
		live := waitChatToken(t, root, router, runID)
		native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(runID)))
		if err != nil || string(native) != "native-"+strings.ToLower(owner) {
			t.Fatalf("review reached the wrong native session: %q (%v)", native, err)
		}
		return runID, live
	}
	resumed, token := startOwner()
	facts := call("GET", "/context", "", token, 200)
	inputs := facts["inputs"].([]any)
	if len(inputs) != 1 {
		t.Fatalf("expected one original review input: %v", inputs)
	}
	payload := inputs[0].(map[string]any)["payload"].(map[string]any)
	if payload["work_id"] != work || payload["artifact_id"] != managed || payload["revision"] != head ||
		!slices.Contains(payload["changes"].([]any), any("review")) || strings.Contains(fmt.Sprint(payload), "Private provider review text") {
		t.Fatalf("resume should carry a review reference on the original card without provider text: %v", payload)
	}
	mergeWait := fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gerrit_merged":%q`, work, managed)
	call("POST", "/schedules", mergeWait+"}", "", 409)
	mergeWait += `,"return_to_manager":true}`
	other := call("POST", "/work", fmt.Sprintf(`{"title":"Check related evidence","mission_id":%q}`, project), "", 201)["id"].(string)
	call("POST", "/work/"+other+"/artifacts/"+managed, `{"relation":"related"}`, "", 200)
	call("POST", "/schedules", strings.Replace(mergeWait, work, other, 1), token, 409)
	withdrawnWait := call("POST", "/schedules", mergeWait, token, 201)["id"].(string)
	finish(resumed, token)
	stop()
	second := note{"gerrit:comment:real-2", at(6), 2}
	observe(managed, 51, 7, nil, first, second, old)
	if queue := pending(); len(queue) != 1 {
		t.Fatalf("expected the second real review before external takeover: %v", queue)
	}
	ownership := func(kind string) {
		t.Helper()
		call("POST", "/updates", fmt.Sprintf(`{"kind":%q,"actor":"local reviewer","target_type":"work","target_id":%q,"summary":"Reviewer reported their own verification"}`, kind, work), "", 201)
	}
	ownership("execution_started")
	stop = start()
	waitAction(t, func() bool { return len(pending()) == 0 })
	stop()
	if runs := call("GET", "/runs", "", "", 200)["items"].([]any); len(runs) != 2 {
		t.Fatalf("queued review resumed after an external executor took over: %v", runs)
	}
	ownership("execution_delivered")
	// Use trusted REST-shaped facts for conflict checks. An SSH observation
	// that supplies no conflict evidence cannot serve as the clean baseline.
	transport = "http"
	observe(managed, 51, 8, &clean, first, second, old)
	observe(managed, 51, 9, nil, first, second, old)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("unchanged replay or unknown conflict woke the owner: %v", queue)
	}
	observe(managed, 51, 10, &conflict, first, second, old)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("regained conflict coverage was treated as a new transition: %v", queue)
	}
	observe(managed, 51, 11, &clean, first, second, old)
	observe(managed, 51, 12, &conflict, first, second, old)
	queue = pending()
	if len(queue) != 1 || !slices.Contains(queue[0].(map[string]any)["payload"].(map[string]any)["changes"].([]any), any("conflict")) {
		t.Fatalf("new confirmed conflict did not reach the managed review's owner: %v", queue)
	}
	observe(managed, 51, 13, &clean, first, second, old)
	stop = start()
	waitAction(t, func() bool { return len(pending()) == 0 })
	stop()
	if runs := call("GET", "/runs", "", "", 200)["items"].([]any); len(runs) != 2 {
		t.Fatalf("cleared conflict still caused a resume: %v", runs)
	}
	observe(managed, 51, 14, &conflict, first, second, old)
	call("PATCH", "/artifacts/"+managed, `{"management_mode":"tracked"}`, "", 200)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("downgrading management must cancel its unclaimed input: %v", queue)
	}
	if got := call("GET", "/schedules/"+withdrawnWait, "", "", 200); got["state"] != "cancelled" {
		t.Fatalf("downgrading management retained the old managed merge return: %v", got)
	}
	observe(managed, 51, 16, &conflict, note{"gerrit:comment:real-3", at(15), 2}, first, second, old)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("downgraded artifact woke a Manager or Worker: %v", queue)
	}
	call("PATCH", "/artifacts/"+managed, fmt.Sprintf(`{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":%q}`, work), "", 200)
	observe(managed, 51, 18, &conflict, note{"gerrit:comment:real-4", at(17), 2}, first, second, old)
	reader, readerToken := startOwner()
	armed := call("POST", "/schedules", mergeWait, readerToken, 201)["id"].(string)
	finish(reader, readerToken)
	stop()
	merge := func(artifact string, number int, schedule string) {
		t.Helper()
		// Separate the recorded arm and provider merge into distinct seconds without sleeping.
		mergeTime := time.Now().UTC().Truncate(time.Second).Add(-time.Second)
		if _, err := db.Exec(`UPDATE events SET observed_at=? WHERE source_key=?`, mergeTime.Add(-2*time.Second).Format("2006-01-02T15:04:05.000000000Z"), "schedule:"+schedule+":1:gerrit_merge_armed"); err != nil {
			t.Fatal(err)
		}
		mergedAt = mergeTime.Format(time.RFC3339Nano)
		secondOfMerge := int(mergeTime.Sub(now).Seconds())
		observe(artifact, number, secondOfMerge, &clean, first, second, old)
		observe(artifact, number, secondOfMerge, &clean, first, second, old)
		mergedAt = ""
	}
	merge(managed, 51, armed)
	mergeRun, mergeToken := startOwner()
	mergeInputs := call("GET", "/context", "", mergeToken, 200)["inputs"].([]any)
	if len(mergeInputs) != 1 {
		t.Fatalf("expected one confirmed merge return: %v", mergeInputs)
	}
	mergeInput := mergeInputs[0].(map[string]any)
	mergeFact := mergeInput["payload"].(map[string]any)
	if mergeInput["schedule_id"] != armed || mergeFact["work_id"] != work || mergeFact["parent_run_id"] != reader || mergeFact["child_run_id"] == nil {
		t.Fatalf("missing verified merge receipt on the original managed review: %v", mergeInput)
	}
	if receipt := call("GET", "/runs/"+mergeFact["child_run_id"].(string), "", "", 200); receipt["profile"] != platform.MergeCheckProfile || receipt["status"] != "finished" || receipt["target"] != work {
		t.Fatalf("a managed merge should settle read-only evidence on the original Work: %v", receipt)
	}
	armMerge := func(artifact string, number int) string {
		t.Helper()
		call("PATCH", "/artifacts/"+artifact, fmt.Sprintf(`{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":%q}`, work), "", 200)
		observe(artifact, number, 20, &clean, first, second, old)
		return call("POST", "/schedules", strings.Replace(mergeWait, managed, artifact, 1), mergeToken, 201)["id"].(string)
	}
	queuedReturn := func(schedule, kind string) bool {
		return slices.ContainsFunc(pending(), func(raw any) bool {
			entry := raw.(map[string]any)
			return entry["schedule_id"] == schedule && entry["kind"] == kind
		})
	}
	// Keep the original owner occupied while a fact queues, then remove its binding.
	obsolete := armMerge(related, 52)
	merge(related, 52, obsolete)
	waitAction(t, func() bool { return queuedReturn(obsolete, "manager.delegation_result") })
	call("PATCH", "/artifacts/"+related, `{"management_mode":"tracked"}`, "", 200)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("the downgraded review retained or redirected its queued return: %v", queue)
	}
	// An external executor can take ownership after the observer queues a merge
	// but before its read-only Work receipt is settled. A verified child of this
	// same grant can still be running when Watch records that merge.
	preempted := armMerge(tracked, 53)
	child := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"dsh","prompt":"Read the original review evidence","return_to_manager":true}`, work), mergeToken, 202)["id"].(string)
	childToken := waitChatToken(t, root, router, child)
	stop()
	merge(tracked, 53, preempted)
	if !queuedReturn(preempted, "schedule.gerrit_merged") {
		t.Fatal("fixture did not hold the original merge observation before receipt settlement")
	}
	ownership("execution_started")
	call("POST", "/checkpoint", `{"summary":"Independently checked the last review before external takeover."}`, childToken, 200)
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(child))
	stop = start()
	waitAction(t, func() bool { return !queuedReturn(preempted, "schedule.gerrit_merged") })
	if got := call("GET", "/schedules/"+preempted, "", "", 200); got["latest_run"] != nil {
		t.Fatalf("external takeover still wrote a read-only Work receipt: %v", got)
	}
	ownership("execution_delivered")
	lateArtifact := register(54, "related")
	late := armMerge(lateArtifact, 54)
	call("POST", "/checkpoint", `{"summary":"Verified confirmed merge on the original review","project_disposition":"no_action"}`, mergeToken, 200)
	var stopped managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"withdraw","text":"Stop","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":1}`, confirmation.ID, project), 202, &stopped)
	if result := waitTurn(t, router, stopped.ID, "answered"); result.Action == nil || result.Action.Status != "completed" {
		t.Fatalf("Web withdrawal did not stop the original grant: %+v", result)
	}
	merge(lateArtifact, 54, late)
	if got := call("GET", "/schedules/"+late, "", "", 200); got["state"] != "cancelled" || got["latest_run"] != nil {
		t.Fatalf("withdrawal left an active managed wait or a new Work receipt: %v", got)
	}
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(mergeRun))
	waitAction(t, func() bool { return call("GET", "/runs/"+mergeRun, "", "", 200)["status"] != "running" })
	stop()
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("withdrawn project authorization retained a queued merge return: %v", queue)
	}
	if runs := call("GET", "/runs?target=default", "", "", 200)["items"].([]any); len(runs) != 4 {
		t.Fatalf("a replay or obsolete merge started another native owner: %v", runs)
	}
	runs := call("GET", "/runs?target="+work, "", "", 200)["items"].([]any)
	var receipts int
	for _, run := range runs {
		if run.(map[string]any)["profile"] == platform.MergeCheckProfile {
			receipts++
		}
	}
	if receipts != 2 {
		t.Fatalf("only the two verified merges before withdrawal should have Work receipts: %v", runs)
	}
}
