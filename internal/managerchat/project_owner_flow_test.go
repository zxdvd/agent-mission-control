package managerchat_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

// The ACP peer selects an ongoing delegation. The native fixture then exercises
// the same PMC HTTP operations an actual owner would, without testing model judgment.
func TestProjectOwnerAdvancesIndependentWorkAndMakesOneOfflineReview(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, LoadFacts: managerchat.LoadFacts, ResolveFocus: managerchat.ResolveFocus,
	}, feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.PrivateWorkerProfileMigration,
		feishu.DigestSourcesMigration, feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, feishu.OriginReplyMigration,
		feishu.WebOriginDigestMigration, feishu.LegacyInputOriginMigration)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	wire := filepath.Join(root, "acp-wire")
	t.Setenv("ACP_TEST_LOG", wire)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Sample audits"}`, "", 201)["id"].(string)
	work := func(title string) string {
		t.Helper()
		body := fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project)
		return call("POST", "/work", body, "", 201)["id"].(string)
	}
	a, b, c := work("Supplier sample"), work("Saved sample"), work("Collector's own sample")
	wait := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"acceptance","verdict":"pending","summary":"Waiting for the supplier calibration certificate"}`, a), "", 201)["id"].(string)
	raw := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"fact","summary":"3,7"}`, b), "", 201)["id"].(string)
	started := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_started","actor":"sample collector","summary":"Collector is checking their own sample"}`, c), "", 201)["id"].(string)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	until := deadline.Format(time.RFC3339)
	grant := "Keep Sample audits moving within the existing cards. Use read-only checks and record evidence in PMC. You may schedule one offline check before " + until + ". Leave samples owned by the outside collector with them."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":%q,"profile":"dsh","prompt":%q,"ongoing_project":true,"review_until":%q}}`, project, grant, until)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope."}}`, grant, args))
	runningChat(t, chat)
	proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
	if proposal.Action == nil || !proposal.Action.ConfirmationPending || !strings.Contains(proposal.Reply, "even without a new delivery") {
		t.Fatalf("missing original Web confirmation: %+v", proposal)
	}
	var confirmation managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"accept","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
	owner := waitTurn(t, router, confirmation.ID, "answered").RunID
	if owner == "" {
		t.Fatal("confirmed grant did not start its project owner")
	}
	stop := start()
	token := waitChatToken(t, root, router, owner)
	checkGrant := func(token string) map[string]any {
		t.Helper()
		facts := call("GET", "/context", "", token, 200)
		g := facts["project_delegation"].(map[string]any)
		reviewUntil, err := time.Parse(time.RFC3339, fmt.Sprint(g["review_until"]))
		if err != nil || !reviewUntil.Equal(deadline) || g["original_request"] != grant || g["confirmed_by_web_turn"] != confirmation.ID || g["revision"] != float64(1) || g["purposeful_review"] != true {
			t.Fatalf("lost original confirmed authority: %v", g)
		}
		return facts
	}
	checkGrant(token)
	if v := call("GET", "/verifications/"+wait, "", token, 200); v["verdict"] != "pending" {
		t.Fatalf("A was not waiting on the independent supplier: %v", v)
	}
	sample := call("GET", "/updates/"+raw, "", token, 200)
	var x, y int
	if _, err := fmt.Sscanf(sample["summary"].(string), "%d,%d", &x, &y); err != nil {
		t.Fatal(err)
	}
	measured := fmt.Sprintf("Verified saved sample total: %d", x+y)
	verified := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"test","verdict":"passed","summary":%q,"evidence_refs":[%q]}`, b, measured, raw), token, 201)["id"].(string)
	result := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"result","summary":%q,"evidence_refs":[%q]}`, b, measured, verified), token, 201)["id"].(string)
	const purpose = "supplier-certificate"
	const condition = "Check whether the supplier certificate has arrived in the local mailbox."
	checkpoint := fmt.Sprintf(`{"summary":"Verified saved sample; the supplier still owes the calibration certificate.","next":%q,"review_purpose":%q,"after":"30m"}`, condition, purpose)
	call("POST", "/checkpoint", strings.TrimSuffix(checkpoint, "}")+fmt.Sprintf(`,"review_work":%q}`, c), token, 409)
	armed := call("POST", "/checkpoint", checkpoint, token, 200)
	schedule, pending := armed["handoff_schedule_id"].(string), armed["handoff_pending_id"].(string)
	if retry := call("POST", "/checkpoint", checkpoint, token, 200); retry["handoff_schedule_id"] != schedule || retry["handoff_pending_id"] != pending {
		t.Fatalf("checkpoint retry created another review: %v", retry)
	}
	another := strings.Replace(checkpoint, purpose, "new-independent-purpose", 1)
	call("POST", "/checkpoint", strings.TrimSuffix(another, "}")+`,"replace":true}`, token, 409)
	settle := func(run string) {
		t.Helper()
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool { return call("GET", "/runs/"+run, "", "", 200)["status"] == "finished" })
	}
	settle(owner)
	stop()
	originalHasResult := func(work string) {
		t.Helper()
		var source managerchat.Turn
		chatRequest(t, router, "GET", "/manager/chat/messages/"+proposal.ID, "", 200, &source)
		if !slices.ContainsFunc(source.ReplyRefs, func(ref managerchat.ActionReference) bool { return ref.Kind == "work" && ref.ID == work }) {
			t.Fatalf("result was not visible on the original Web delegation: %+v", source.ReplyRefs)
		}
	}
	originalHasResult(b)
	statusAtOrigin := func() map[string]any {
		t.Helper()
		source := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)
		status, ok := source["project_handoff"].(map[string]any)
		if !ok {
			t.Fatalf("the original delegation had no handoff status: %v", source)
		}
		return status
	}
	if handoff := statusAtOrigin(); handoff["phase"] != "waiting" || handoff["waiting_on"] != "review" || handoff["review"] != purpose || handoff["next_review_at"] == nil {
		t.Fatalf("the original delegation did not show its recorded wait and review: %v", handoff)
	}
	if found := call("GET", "/updates/"+result, "", "", 200); found["summary"] != "Verified saved sample total: 10" || found["run_id"] != owner || found["target_id"] != b {
		t.Fatalf("B did not get an actual result on its original Work: %v", found)
	}
	if v := call("GET", "/verifications/"+wait, "", "", 200); v["verdict"] != "pending" {
		t.Fatalf("progress on B changed A's real wait: %v", v)
	}
	// The source has new evidence, but it has not sent a chat, SCM event, or PMC delivery.
	mailbox := filepath.Join(root, "calibration-certificate")
	if err := os.WriteFile(mailbox, []byte("calibration: accepted, certificate 831"), 0600); err != nil {
		t.Fatal(err)
	}
	// Move only the fixture clock. The ordinary scheduler still owns tick and claim.
	if _, err := db.Exec("UPDATE schedules SET next_due_at=? WHERE id=?", time.Now().UTC().Add(-time.Second).Format("2006-01-02T15:04:05.000000000Z"), schedule); err != nil {
		t.Fatal(err)
	}
	stop = start()
	var review string
	waitAction(t, func() bool {
		for _, row := range call("GET", "/runs", "", "", 200)["items"].([]any) {
			run := row.(map[string]any)
			if run["status"] == "running" && run["role"] == "manager" && run["id"] != owner {
				review = run["id"].(string)
				return true
			}
		}
		return false
	})
	live := waitChatToken(t, root, router, review)
	native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(review)))
	if err != nil || string(native) != "native-"+strings.ToLower(owner) {
		t.Fatalf("review used a different native session: %q (%v)", native, err)
	}
	inputs := checkGrant(live)["inputs"].([]any)
	if len(inputs) != 1 {
		t.Fatalf("expected one review input: %v", inputs)
	}
	input := inputs[0].(map[string]any)
	payload := input["payload"].(map[string]any)
	if input["id"] != pending || input["kind"] != "manager.project_review" || payload["purpose"] != purpose || payload["condition"] != condition || payload["work_id"] != nil {
		t.Fatalf("review did not use the original project appointment: %v", input)
	}
	mail, err := os.ReadFile(mailbox)
	if err != nil {
		t.Fatal(err)
	}
	finding := "Supplier mailbox returned " + string(mail)
	certificate := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"acceptance","verdict":"passed","summary":%q,"supersedes":%q}`, a, finding, wait), live, 201)["id"].(string)
	followup := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"result","summary":%q,"evidence_refs":[%q]}`, a, finding, certificate), live, 201)["id"].(string)
	call("POST", "/checkpoint", checkpoint, live, 409) // A timed input cannot arm another clock.
	call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q}`, finding), live, 200)
	settle(review)
	stop()
	if found := call("GET", "/updates/"+followup, "", "", 200); found["summary"] != "Supplier mailbox returned calibration: accepted, certificate 831" || found["run_id"] != review || found["target_id"] != a {
		t.Fatalf("review did not write the new fact to A: %v", found)
	}
	originalHasResult(a)
	if handoff := statusAtOrigin(); handoff["phase"] != "recorded" || handoff["summary"] != finding || handoff["next_review_at"] != nil {
		t.Fatalf("the original delegation did not show the review's actual result: %v", handoff)
	}
	var reviewPrivate, inGroupDigest bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM feishu_digest_private WHERE actor=?),
		EXISTS(SELECT 1 FROM feishu_digest_update WHERE source=?)`, review, followup).Scan(&reviewPrivate, &inGroupDigest); err != nil || !reviewPrivate || inGroupDigest {
		t.Fatalf("review result crossed the original private Web boundary: private=%t group=%t (%v)", reviewPrivate, inGroupDigest, err)
	}
	rediscovered := call("GET", "/work/"+c, "", "", 200)["progress"].(map[string]any)["execution_report"].(map[string]any)
	if rediscovered["id"] != started || rediscovered["kind"] != "execution_started" {
		t.Fatalf("changed the external owner's real report: %v", rediscovered)
	}
	schedules := call("GET", "/schedules", "", "", 200)["items"].([]any)
	queued := call("GET", "/pending", "", "", 200)["items"].([]any)
	runs := call("GET", "/runs", "", "", 200)["items"].([]any)
	if len(schedules) != 1 || schedules[0].(map[string]any)["state"] != "completed" || len(queued) != 0 || len(runs) != 2 {
		t.Fatalf("review duplicated, looped, or started a Worker: %v %v %v", schedules, queued, runs)
	}
	var history page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	log, err := os.ReadFile(wire)
	if err != nil || len(history.Items) != 2 || strings.Count(string(log), `"session/prompt"`) != 1 {
		t.Fatalf("offline activity needed another global prompt or user turn: %v (%v)", history.Items, err)
	}
}
