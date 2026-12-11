package managerchat_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/observer"
)

func TestSCMChangesResumeTheConfirmedProjectOwner(t *testing.T) {
	type revision struct {
		head, ci string
		updated  time.Time
		review   bool
	}
	var scm atomic.Pointer[revision]
	var servedStale atomic.Bool
	const firstHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const secondHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const staleHead = "ffffffffffffffffffffffffffffffffffffffff"
	originalUpdated := time.Now().Add(-time.Minute)
	scm.Store(&revision{head: firstHead, ci: "running", updated: originalUpdated})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		detail := scm.Load()
		switch {
		case strings.HasSuffix(r.URL.Path, "/discussions"):
			if detail.review {
				fmt.Fprintf(w, `[{"id":"review-thread","notes":[{"id":97,"author":{"id":9,"username":"reviewer"},"body":"Review sample coverage","resolvable":true,"resolved":false,"position":{"head_sha":%q}}]}]`, detail.head)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case strings.HasSuffix(r.URL.Path, "/approvals"):
			fmt.Fprint(w, `{"approved":false,"approved_by":[]}`)
			if detail.head == staleHead && strings.HasSuffix(r.URL.Path, "/41/approvals") {
				servedStale.Store(true)
			}
		case strings.HasPrefix(r.URL.Path, "/api/v4/projects/"):
			_, mr := filepath.Split(r.URL.Path)
			if mr != "41" && mr != "42" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"project_id":8,"iid":%s,"state":"opened","updated_at":%q,"sha":%q,
				"head_pipeline":{"id":71,"sha":%q,"status":%q},"reviewers":[]}`, mr, detail.updated.UTC().Format(time.RFC3339Nano), detail.head, detail.head, detail.ci)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(provider.Close)
	t.Setenv("PMC_GITLAB_URL", provider.URL)
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GITLAB_TOKEN", "")
	t.Setenv("PMC_GITLAB_USER", "")
	t.Setenv("PMC_GITLAB_PROJECTS", "")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "1ms")

	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "project.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	}, observer.Migration, feishu.Migration, feishu.DigestMigration, feishu.PrivateChatMigration, feishu.PrivateWorkerProfileMigration,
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
	const grant = "Keep checking the existing Samples deliverables across turns. Use local and SCM read-only evidence and record findings on the original cards. Ask before publishing."
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Samples","profile":"dsh","prompt":%q,"ongoing_project":true}}`, grant)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the scope"}}`, grant, args))
	runningChat(t, chat)
	attributed := withExecutionActor(db, router)
	call := func(method, path, body, token string, status int) map[string]any {
		t.Helper()
		return actionJSON(t, attributed, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
	makeDelivery := func(title, mr string) (work, artifact string) {
		t.Helper()
		work = call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project), "", 201)["id"].(string)
		artifact = call("POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q,"relation":"produces"}`, provider.URL+"/samples/demo/-/merge_requests/"+mr, work), "", 201)["id"].(string)
		return
	}
	work, artifact := makeDelivery("Existing sample delivery", "41")
	_, unrelated := makeDelivery("Delivery still with another owner", "42")
	independent := call("POST", "/work", fmt.Sprintf(`{"title":"Independent saved sample","mission_id":%q}`, project), "", 201)["id"].(string)
	originalSample := call("POST", "/updates", fmt.Sprintf(`{"kind":"fact","target_type":"work","target_id":%q,"summary":"4,9"}`, independent), "", 201)["id"].(string)
	ctx, cancel := context.WithCancel(t.Context())
	done := observer.Start(ctx, db)
	t.Cleanup(func() { cancel(); <-done })
	read := func(id string) map[string]any { return call("GET", "/artifacts/"+id, "", "", 200) }
	observed := func(id, head, ci string) {
		t.Helper()
		waitAction(t, func() bool {
			a := read(id)
			snapshot, _ := a["snapshot"].(map[string]any)
			pipeline, _ := snapshot["ci"].(map[string]any)
			return a["sync_status"] == "synced" && snapshot["revision"] == head && pipeline["status"] == ci
		})
	}
	observed(artifact, firstHead, "running")
	observed(unrelated, firstHead, "running")
	proposal := waitTurn(t, router, sendTurn(t, router, "direction", grant).ID, "answered")
	if proposal.Action == nil || !proposal.Action.ConfirmationPending {
		t.Fatalf("missing Web scope confirmation: %+v", proposal)
	}
	var confirmation managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"approve","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
	owner := waitTurn(t, router, confirmation.ID, "answered").RunID
	if owner == "" {
		t.Fatal("confirmed project has no native Manager run")
	}
	stop := start()
	token := waitChatToken(t, root, router, owner)
	call("POST", "/updates", fmt.Sprintf(`{"kind":"finding","target_type":"work","target_id":%q,"summary":"Verified the baseline revision; waiting for its CI result","evidence_refs":[%q]}`, work, artifact), token, 201)
	finish := func(run, summary, condition, token string) {
		t.Helper()
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q,"project_disposition":"waiting","next":%q}`, summary, condition), token, 200)
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool { return call("GET", "/runs/"+run, "", "", 200)["status"] == "finished" })
	}
	finish(owner, "Verified the original revision.", "CI needs to finish for the original revision.", token)
	stop()
	assertQuiet := func(wantRuns int) {
		t.Helper()
		if runs := call("GET", "/runs", "", "", 200)["items"].([]any); len(runs) != wantRuns {
			t.Fatalf("unexpected additional execution: %v", runs)
		}
		if queued := call("GET", "/pending?state=queued", "", "", 200)["items"].([]any); len(queued) != 0 {
			t.Fatalf("unexpected pending continuation: %v", queued)
		}
	}
	assertQuiet(1)

	resumeFrom := func(head, ci, finding string, priorRuns int, wants ...string) {
		t.Helper()
		observed(artifact, head, ci)
		observed(unrelated, head, ci)
		if queued := call("GET", "/pending?state=queued", "", "", 200)["items"].([]any); len(queued) != 1 {
			t.Fatalf("provider updated %s/%s while the owner was idle; want one continuation for the original Work, got %v", head, ci, queued)
		}
		stop := start()
		var returned string
		waitAction(t, func() bool {
			for _, entry := range call("GET", "/runs?role=manager", "", "", 200)["items"].([]any) {
				run := entry.(map[string]any)
				if run["status"] == "running" && run["id"] != owner {
					returned = run["id"].(string)
					return true
				}
			}
			return false
		})
		token := waitChatToken(t, root, router, returned)
		native, err := os.ReadFile(filepath.Join(root, "session-"+strings.ToLower(returned)))
		if err != nil || string(native) != "native-"+strings.ToLower(owner) {
			t.Fatalf("new SCM result reached the wrong native session: %q (%v)", native, err)
		}
		facts := call("GET", "/context", "", token, 200)
		authorization, _ := facts["project_delegation"].(map[string]any)
		if authorization["original_request"] != grant || authorization["confirmed_by_web_turn"] != confirmation.ID || authorization["revision"] != float64(1) {
			t.Fatalf("observation changed the confirmed project authority: %v", authorization)
		}
		inputs, _ := facts["inputs"].([]any)
		if len(inputs) != 1 {
			t.Fatalf("one observation snapshot resumed the owner with %d inputs: %v", len(inputs), inputs)
		}
		payload := inputs[0].(map[string]any)["payload"].(map[string]any)
		if payload["work_id"] != work || payload["artifact_id"] != artifact || payload["revision"] != head || payload["scm_observation"] != true {
			t.Fatalf("original owner received the wrong provider observation: %v", payload)
		}
		changes, _ := payload["changes"].([]any)
		for _, want := range wants {
			if !slices.Contains(changes, any(want)) {
				t.Fatalf("original owner did not receive the %q change: %v", want, payload)
			}
		}
		if strings.Contains(fmt.Sprint(payload), "Review sample coverage") {
			t.Fatalf("the provider's review text was copied into the input: %v", payload)
		}
		// The resumed native fixture checks the current Artifact and persists a
		// finding through the same PMC APIs used by a deployed native Agent.
		snapshot := call("GET", "/artifacts/"+artifact, "", token, 200)["snapshot"].(map[string]any)
		pipeline := snapshot["ci"].(map[string]any)
		if pipeline["status"] != ci || pipeline["revision"] != head || (ci == "success" && snapshot["review"] != "feedback") {
			t.Fatalf("provider evidence did not match the exact revision: %v", snapshot)
		}
		update := call("POST", "/updates", fmt.Sprintf(`{"kind":"result","target_type":"work","target_id":%q,"summary":%q,"evidence_refs":[%q]}`, work, finding, artifact), token, 201)
		var independentResult string
		condition := "CI needs to finish for the replacement revision."
		if ci == "success" {
			condition = "The reviewer needs to confirm sample coverage."
			// The fixture chooses a different original card while the observed review is still open.
			sample := call("GET", "/updates/"+originalSample, "", token, 200)
			var first, second int
			if _, err := fmt.Sscanf(sample["summary"].(string), "%d,%d", &first, &second); err != nil {
				t.Fatal(err)
			}
			summary := fmt.Sprintf("Verified independent sample total %d", first+second)
			proof := call("POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"test","verdict":"passed","summary":%q,"evidence_refs":[%q]}`, independent, summary, originalSample), token, 201)["id"].(string)
			independentResult = call("POST", "/updates", fmt.Sprintf(`{"kind":"result","target_type":"work","target_id":%q,"summary":%q,"evidence_refs":[%q]}`, independent, summary, proof), token, 201)["id"].(string)
		}
		finish(returned, finding, condition, token)
		stop()
		results := call("GET", "/updates?target_type=work&kind=result&target_id="+work, "", "", 200)["items"].([]any)
		if len(results) != priorRuns || update["run_id"] != returned {
			t.Fatalf("verified facts were not written once to the original Work by its native owner: %v", results)
		}
		source := call("GET", "/manager/chat/messages/"+proposal.ID, "", "", 200)
		if followup, ok := source["manager_followup"].(map[string]any); !ok || followup["update_id"] != update["id"] || followup["work_id"] != work {
			t.Fatalf("original Web delegation could not see its Work result: %v", source)
		}
		if independentResult != "" {
			result := call("GET", "/updates/"+independentResult, "", "", 200)
			refs := source["reply_refs"].([]any)
			if result["run_id"] != returned || result["target_id"] != independent || result["summary"] != "Verified independent sample total 13" ||
				!slices.ContainsFunc(refs, func(raw any) bool { return raw.(map[string]any)["id"] == independent }) {
				t.Fatalf("the SCM wake did not verify and surface the other existing Work: %v %v", result, refs)
			}
			if got := read(artifact)["snapshot"].(map[string]any)["review"]; got != "feedback" {
				t.Fatalf("the other Work's progress replaced the still-open review: %v", got)
			}
		}
		var rootPrivate, resumedPrivate, inGroupDigest bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM feishu_digest_private WHERE actor=?),
			EXISTS(SELECT 1 FROM feishu_digest_private WHERE actor=?),
			EXISTS(SELECT 1 FROM feishu_digest_update WHERE source=?)`, owner, returned, update["id"]).Scan(&rootPrivate, &resumedPrivate, &inGroupDigest); err != nil {
			t.Fatal(err)
		}
		if !rootPrivate || !resumedPrivate || inGroupDigest {
			t.Fatalf("private Web provenance did not protect the resumed Manager and result: %t %t %t", rootPrivate, resumedPrivate, inGroupDigest)
		}
		stamp := read(artifact)["checked_at"]
		waitAction(t, func() bool { return read(artifact)["checked_at"] != stamp })
		assertQuiet(priorRuns + 1)
	}

	// The pipeline and discussion can change while the MR timestamp stays put.
	scm.Store(&revision{head: firstHead, ci: "success", updated: originalUpdated, review: true})
	resumeFrom(firstHead, "success", "Pipeline 71 passed on the original revision; the coverage review remains open.", 1, "ci", "review")

	// A delayed response for an older head must not supersede or wake the owner.
	current := scm.Load()
	scm.Store(&revision{head: staleHead, ci: "success", updated: originalUpdated.Add(-time.Second)})
	waitAction(t, servedStale.Load)
	scm.Store(current)
	stamp := read(artifact)["checked_at"]
	waitAction(t, func() bool { return read(artifact)["checked_at"] != stamp })
	observed(artifact, firstHead, "success")
	assertQuiet(2)

	headUpdated := time.Now()
	scm.Store(&revision{head: secondHead, ci: "pending", updated: headUpdated})
	observed(artifact, secondHead, "pending")
	observed(unrelated, secondHead, "pending")
	if queued := call("GET", "/pending?state=queued", "", "", 200)["items"].([]any); len(queued) != 1 {
		t.Fatalf("new revision did not reach the owner queue: %v", queued)
	}
	// A transient same-revision CI transition cannot discard the unclaimed revision.
	scm.Store(&revision{head: secondHead, ci: "running", updated: headUpdated})
	resumeFrom(secondHead, "running", "Verified the replacement revision, which still awaits CI.", 2, "revision")
	var h page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &h)
	log, err := os.ReadFile(wire)
	if err != nil || len(h.Items) != 2 || strings.Count(string(log), `"session/prompt"`) != 1 {
		t.Fatalf("SCM observation needed a second operator message or global-model prompt: %+v (%v)", h.Items, err)
	}
	report := func(kind, summary string) {
		t.Helper()
		call("POST", "/updates", fmt.Sprintf(`{"kind":%q,"actor":"local reviewer","target_type":"work","target_id":%q,"summary":%q}`, kind, work, summary), "", 201)
	}
	report("execution_started", "Reviewer took over verification in the original checkout")
	const takeoverHead = "cccccccccccccccccccccccccccccccccccccccc"
	scm.Store(&revision{head: takeoverHead, ci: "running", updated: time.Now()})
	observed(artifact, takeoverHead, "running")
	assertQuiet(3)
	report("execution_delivered", "Reviewer completed the independent verification")
	// Withdrawal still uses the actual Web control. Another genuine revision must
	// be observable without creating an input for the stopped owner.
	var stopped managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"withdraw","text":"Stop","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":1}`, confirmation.ID, project), 202, &stopped)
	if result := waitTurn(t, router, stopped.ID, "answered"); result.Action == nil || result.Action.Status != "completed" {
		t.Fatalf("unable to stop original delegation: %+v", result)
	}
	const finalHead = "dddddddddddddddddddddddddddddddddddddddd"
	scm.Store(&revision{head: finalHead, ci: "running", updated: time.Now()})
	observed(artifact, finalHead, "running")
	assertQuiet(3)
	shared := call("POST", "/updates", fmt.Sprintf(`{"kind":"highlight","target_type":"work","target_id":%q,"summary":"Independent operator note"}`, work), "", 201)
	var inGroupDigest bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM feishu_digest_update WHERE source=?)", shared["id"]).Scan(&inGroupDigest); err != nil || !inGroupDigest {
		t.Fatalf("private provenance hid an independent update to the same Work: %t (%v)", inGroupDigest, err)
	}
}
