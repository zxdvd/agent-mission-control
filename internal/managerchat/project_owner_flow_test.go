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

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// The ACP peer selects an ongoing delegation. The native fixture then exercises
// the same PMC HTTP operations an actual owner would, without testing model judgment.
func TestProjectOwnerAdvancesIndependentWorkAndMakesOneOfflineReview(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, LoadFacts: managerchat.LoadFacts, ResolveFocus: managerchat.ResolveFocus,
	}, feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.PrivateWorkerProfileMigration,
		feishu.DigestSourcesMigration, feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, feishu.OriginReplyMigration,
		feishu.WebOriginDigestMigration, feishu.LegacyInputOriginMigration)
	platform.Register(router.(chi.Router), db, managerchat.ReadDeskProjectOwners)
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
	desk := call("GET", "/overview/desk", "", "", 200)
	owners, _ := desk["project_owners"].([]any)
	if len(owners) != 1 {
		t.Fatalf("expected one project owner on the overview: %v", desk)
	}
	projectOwner := owners[0].(map[string]any)
	if projectOwner["project_id"] != project || projectOwner["phase"] != "waiting" || projectOwner["waiting_on"] != "review" ||
		projectOwner["condition"] != condition || projectOwner["summary"] != nil || projectOwner["source_run_id"] != nil {
		t.Fatalf("overview lost the verified wait or duplicated business results: %v", projectOwner)
	}
	if workerDesk := call("GET", "/overview/desk", "", token, 200); workerDesk["project_owners"] != nil {
		t.Fatalf("operator handoff exposed to the execution channel: %v", workerDesk)
	}
	domain := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r.WithContext(platform.WithActor(r.Context(), "manager-chat:other-origin")))
	})
	if domainDesk := actionJSON(t, domain, "GET", "/overview/desk", "", "", 200); domainDesk["project_owners"] != nil {
		t.Fatalf("operator handoff exposed through an attributed Manager tool call: %v", domainDesk)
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

// Script the model at the ACP/native boundaries. Admission, execution
// settlement, owner routing, and the original Work and Web receipts use PMC.
func TestNativeProjectOwnerContinuesIndependentWorkAfterIncompleteHandoff(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, LoadFacts: managerchat.LoadFacts, ResolveFocus: managerchat.ResolveFocus,
	})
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
	project := call("POST", "/missions", `{"kind":"project","title":"Meter checks"}`, "", 201)["id"].(string)
	work := func(title string) string {
		t.Helper()
		return call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project), "", 201)["id"].(string)
	}
	update := func(work, kind, summary, token, evidence string) string {
		t.Helper()
		return call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":%q,"summary":%q,"evidence_refs":[%q]}`,
			work, kind, summary, evidence), token, 201)["id"].(string)
	}
	a, b, c := work("Supplier calibration"), work("Local meter totals"), work("Collector review")
	const waitFor = "The supplier must provide the calibration certificate."
	check := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"acceptance","verdict":"pending","summary":%q}`, a, waitFor), "", 201)["id"].(string)
	raw := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"fact","summary":"13,29"}`, b), "", 201)["id"].(string)
	external := call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"execution_started","actor":"outside collector","summary":"Reviewing in the original external session"}`, c), "", 201)["id"].(string)
	const uri = "https://review.example.test/c/tools/meter/+/17"
	artifact := call("POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q,"relation":"related"}`, uri, c), "", 201)["id"].(string)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const commentText = "The preview rounds to whole units."
	_, err = ledger.Observe(t.Context(), tx, artifact, ledger.Observation{
		CanonicalKey: "gerrit:review.example.test/17",
		Snapshot: []byte(fmt.Sprintf(`{"provider":"gerrit","transport":"ssh","gerrit_status":"NEW","gerrit_project":"tools/meter",
			"change_number":17,"patchset":2,"revision":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","merge":"open",
			"feedback_coverage":"partial","comments":{"meter.go":[{"author":{"username":"reviewer"},"patch_set":2,"line":14,"message":%q}]}}`, commentText)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	const grant = "Keep the meter checks moving on their existing cards. Decide which read-only checks are worth doing and record the evidence in PMC. Leave work in the outside collector's session with them."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":%q,"profile":"dsh","prompt":%q,"ongoing_project":true}}`, project, grant)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope."}}`, grant, args))
	runningChat(t, chat)
	proposal := waitTurn(t, router, sendTurn(t, router, "offer", grant).ID, "answered")
	if proposal.Action == nil || !proposal.Action.ConfirmationPending {
		t.Fatalf("missing original Web confirmation: %+v", proposal)
	}
	var confirmation managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"accept","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
	owner := waitTurn(t, router, confirmation.ID, "answered").RunID
	if owner == "" {
		t.Fatal("confirmed delegation did not start its project owner")
	}
	stop := start()
	defer stop()
	runs := func() []any { return call("GET", "/runs", "", "", 200)["items"].([]any) }
	finish := func(run string) {
		t.Helper()
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool { return call("GET", "/runs/"+run, "", "", 200)["status"] == "finished" })
	}
	token := waitChatToken(t, root, router, owner)
	first := call("GET", "/context", "", token, 200)["inputs"].([]any)
	if len(first) != 1 {
		t.Fatalf("the initial owner should receive only the confirmed delegation: %v", first)
	}
	update(a, "finding", waitFor, token, check)
	update(c, "finding", "The collector is reviewing in the original external session.", token, external)
	call("POST", "/checkpoint", `{"summary":"Recorded two findings on the original cards."}`, token, 200)
	finish(owner)
	hasOriginalRef := func(work string) bool {
		t.Helper()
		var source managerchat.Turn
		chatRequest(t, router, "GET", "/manager/chat/messages/"+proposal.ID, "", 200, &source)
		return slices.ContainsFunc(source.ReplyRefs, func(ref managerchat.ActionReference) bool { return ref.Kind == "work" && ref.ID == work })
	}
	if hasOriginalRef(b) {
		t.Fatal("the initial owner never touched the independent local sample")
	}
	// No new user message, result event, schedule or preselected ready Work.
	var resumed string
	waitAction(t, func() bool {
		for _, value := range runs() {
			run := value.(map[string]any)
			if run["id"] != owner && run["role"] == "manager" && run["status"] == "running" {
				resumed = run["id"].(string)
				return true
			}
		}
		return false
	})
	token = waitChatToken(t, root, router, resumed)
	native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(resumed)))
	if err != nil || string(native) != "native-"+strings.ToLower(owner) {
		t.Fatalf("handoff used a different native session: %q (%v)", native, err)
	}
	ctx := call("GET", "/context", "", token, 200)
	scope := ctx["project_delegation"].(map[string]any)
	inputs := ctx["inputs"].([]any)
	if scope["original_request"] != grant || scope["confirmed_by_web_turn"] != confirmation.ID || scope["revision"] != float64(1) ||
		len(inputs) != 1 {
		t.Fatalf("recovery changed the original grant or replayed the original input: %v %v", scope, inputs)
	}
	if payload := inputs[0].(map[string]any)["payload"].(map[string]any); payload["project_handoff"] != true || payload["parent_run_id"] != owner || payload["settled_input_id"] != first[0].(map[string]any)["id"] {
		t.Fatalf("recovery input lost its actual owner turn: %v", payload)
	}
	review := call("GET", "/artifacts/"+artifact, "", token, 200)
	if review["uri"] != uri || review["management_mode"] != "tracked" || review["primary_followup_ref"] != "" {
		t.Fatalf("related review was hidden or acquired a follow-up binding: %v", review)
	}
	snapshot := review["snapshot"].(map[string]any)
	comments := snapshot["comments"].(map[string]any)["meter.go"].([]any)
	if len(comments) != 1 {
		t.Fatalf("expected one inline observation on the related review: %v", comments)
	}
	note := comments[0].(map[string]any)
	if snapshot["feedback_coverage"] != "partial" || note["message"] != commentText || note["unresolved"] != nil || note["id"] != nil || note["patch_set"] != snapshot["patchset"] {
		t.Fatalf("related review lost the visible note or invented its status: %v", snapshot)
	}
	coordination := fmt.Sprintf("On patch set %v at meter.go:%v, the reviewer reports: %s Resolution is unconfirmed. The outside collector owns the review.", note["patch_set"], note["line"], note["message"])
	reviewFinding := update(c, "finding", coordination, token, artifact)
	if found := call("GET", "/verifications/"+check, "", token, 200); found["verdict"] != "pending" {
		t.Fatalf("recovery replaced the external dependency for A: %v", found)
	}
	cards := call("GET", "/work?mission_id="+project, "", token, 200)["items"].([]any)
	if !slices.ContainsFunc(cards, func(value any) bool { return value.(map[string]any)["id"] == b }) {
		t.Fatalf("could not rediscover the independent original card: %v", cards)
	}
	facts := call("GET", "/updates?target_type=work&kind=fact&target_id="+b, "", token, 200)["items"].([]any)
	if len(facts) != 1 || facts[0].(map[string]any)["id"] != raw {
		t.Fatalf("the original independent card lost its source evidence: %v", facts)
	}
	reading := facts[0].(map[string]any)["summary"].(string)
	var left, right int
	if _, err := fmt.Sscanf(reading, "%d,%d", &left, &right); err != nil {
		t.Fatal(err)
	}
	result := fmt.Sprintf("Verified the local meter total: %d", left+right)
	verified := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"test","verdict":"passed","summary":%q,"evidence_refs":[%q]}`, b, result, raw), token, 201)["id"].(string)
	delivery := update(b, "result", result, token, verified)
	call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"waiting","next":%q}`, result, waitFor), token, 200)
	finish(resumed)
	stop()

	if found := call("GET", "/updates/"+delivery, "", "", 200); found["summary"] != "Verified the local meter total: 42" || found["run_id"] != resumed || found["target_id"] != b {
		t.Fatalf("the original independent Work has no substantive result from the resumed owner: %v", found)
	}
	if found := call("GET", "/updates/"+reviewFinding, "", "", 200); found["summary"] != "On patch set 2 at meter.go:14, the reviewer reports: The preview rounds to whole units. Resolution is unconfirmed. The outside collector owns the review." ||
		found["target_id"] != c || found["run_id"] != resumed || !slices.Contains(found["evidence_refs"].([]any), any(artifact)) {
		t.Fatalf("the version-scoped review evidence was not recorded on the original Work: %v", found)
	}
	if !hasOriginalRef(b) {
		t.Fatal("the original Web delegation does not link the newly verified card")
	}
	handoff := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)["project_handoff"].(map[string]any)
	if handoff["phase"] != "waiting" || handoff["waiting_on"] != "condition" || handoff["next"] != waitFor || handoff["next_review_at"] != nil {
		t.Fatalf("the original Web delegation did not express the supplier dependency accurately: %v", handoff)
	}
	report := call("GET", "/work/"+c, "", "", 200)["progress"].(map[string]any)["execution_report"].(map[string]any)
	if report["id"] != external || report["kind"] != "execution_started" {
		t.Fatalf("recovery replaced the already active outside execution: %v", report)
	}
	if queued := call("GET", "/pending?state=queued", "", "", 200)["items"].([]any); len(queued) != 0 || len(runs()) != 2 {
		t.Fatalf("the deliberate wait left an extra run or queued input: %v %v", runs(), queued)
	}
	if schedules := call("GET", "/schedules", "", "", 200)["items"].([]any); len(schedules) != 0 {
		t.Fatalf("the stated dependency incorrectly started a timer: %v", schedules)
	}
	var history page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	log, err := os.ReadFile(wire)
	if err != nil || len(history.Items) != 2 || strings.Count(string(log), `"session/prompt"`) != 1 {
		t.Fatalf("the independent check needed another global prompt or user turn: %v (%v)", history.Items, err)
	}
}
