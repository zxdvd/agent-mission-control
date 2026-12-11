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

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestGerritReviewResumesOnlyTheExplicitOriginalOwner(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "review.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db, func(uri, key, project, scope string) bool {
		return strings.HasPrefix(uri, "https://review.example.test/c/tools/sample/+/") &&
			strings.HasPrefix(key, "gerrit:review.example.test/") && project == "tools/sample" &&
			(scope == "fixture-watch-ssh" || scope == "fixture-watch-http")
	})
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
		call("POST", "/checkpoint", `{"summary":"Recorded evidence on the original Work"}`, token, 200)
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
	stop = start()
	var resumed string
	waitAction(t, func() bool {
		for _, raw := range call("GET", "/runs?role=manager", "", "", 200)["items"].([]any) {
			if run := raw.(map[string]any); run["id"] != owner && run["status"] == "running" {
				resumed = run["id"].(string)
				return true
			}
		}
		return false
	})
	token = waitChatToken(t, root, router, resumed)
	native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(resumed)))
	if err != nil || string(native) != "native-"+strings.ToLower(owner) {
		t.Fatalf("review reached the wrong native session: %q (%v)", native, err)
	}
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
	observe(managed, 51, 16, &conflict, note{"gerrit:comment:real-3", at(15), 2}, first, second, old)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("downgraded artifact woke a Manager or Worker: %v", queue)
	}
	call("PATCH", "/artifacts/"+managed, fmt.Sprintf(`{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":%q}`, work), "", 200)
	var stopped managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"withdraw","text":"Stop","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":1}`, confirmation.ID, project), 202, &stopped)
	if result := waitTurn(t, router, stopped.ID, "answered"); result.Action == nil || result.Action.Status != "completed" {
		t.Fatalf("Web withdrawal did not stop the original grant: %+v", result)
	}
	observe(managed, 51, 18, &conflict, note{"gerrit:comment:real-4", at(17), 2}, first, second, old)
	if queue := pending(); len(queue) != 0 {
		t.Fatalf("withdrawn project authorization still woke on a managed review: %v", queue)
	}
}
