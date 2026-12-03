package managerchat_test

import (
	"net/http"
	"strings"
	"testing"
)

const noWorkFollowup = `{"summary":"Export checked","work_followup":"none"}`

func auditWorker(t *testing.T) (router http.Handler, work, run, token string, finish func()) {
	t.Helper()
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	work = actionJSON(t, router, "POST", "/work", `{"title":"Audit the export"}`, "", 201)["id"].(string)
	run = actionJSON(t, router, "POST", "/runs", `{"target_kind":"work","target":"`+work+`","role":"worker","profile":"codex","prompt":"Audit the export"}`, "", 202)["id"].(string)
	start()
	token = waitChatToken(t, root, router, run)
	return router, work, run, token, func() {
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool {
			return actionJSON(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "finished"
		})
	}
}

func TestWorkerReportsNoWorkFollowup(t *testing.T) {
	router, work, run, token, finish := auditWorker(t)
	actionJSON(t, router, "POST", "/updates", `{"target_type":"work","target_id":"`+work+`","kind":"result","summary":"Export checksum verified","run_id":"`+run+`","actor":"`+run+`"}`, "", 201)
	actionJSON(t, router, "POST", "/checkpoint", noWorkFollowup, token, 200)
	finish()
	retry := actionJSON(t, router, "POST", "/checkpoint", noWorkFollowup, token, 200)
	if retry["checkpoint"].(map[string]any)["work_followup"] != "none" {
		t.Fatal("repeat submission did not return the recorded Work receipt")
	}
	if items := actionJSON(t, router, "GET", "/work?unarranged=true", "", "", 200)["items"].([]any); len(items) != 0 {
		t.Fatalf("finished audit still needs an arrangement: %v", items)
	}
	card := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)
	if card["status"] != "open" {
		t.Fatal("Work receipt changed the business status")
	}
	actionJSON(t, router, "POST", "/updates", `{"target_type":"work","target_id":"`+work+`","kind":"decision","summary":"Validate an additional timezone"}`, "", 201)
	actionJSON(t, router, "POST", "/checkpoint", noWorkFollowup, token, 200)
	items := actionJSON(t, router, "GET", "/work?unarranged=true", "", "", 200)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != work {
		t.Fatal("replayed receipt hid a newer decision")
	}
}

func TestWorkFollowupRejectsConflictingCheckpoint(t *testing.T) {
	router, _, run, token, _ := auditWorker(t)
	for _, extra := range []string{`"work_followup":"maybe"`, `"work_followup":"none","next":"Release tomorrow"`,
		`"work_followup":"none","immediate":true`, `"work_followup":"none","after":"5m"`, `"work_followup":"none","unprocessed":["P_fixture"]`} {
		actionJSON(t, router, "POST", "/checkpoint", `{"summary":"Export checked",`+extra+`}`, token, 400)
	}
	if r := actionJSON(t, router, "GET", "/runs/"+run, "", "", 200); r["checkpoint"] != nil {
		t.Fatalf("invalid receipt was saved: %v", r)
	}
}

func TestNoWorkFollowupCannotEraseConcurrentInstructions(t *testing.T) {
	router, work, _, token, _ := auditWorker(t)
	actionJSON(t, router, "PATCH", "/work/"+work, `{"continuation_md":"Validate the new export format"}`, "", 200)
	actionJSON(t, router, "POST", "/checkpoint", noWorkFollowup, token, 200)
	card := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)
	if card["continuation_md"] != "Validate the new export format" {
		t.Fatalf("stale checkpoint replaced a new instruction: %v", card)
	}
}

func TestCorrectedWorkReceiptKeepsAcceptanceHandoff(t *testing.T) {
	router, work, _, token, finish := auditWorker(t)
	actionJSON(t, router, "POST", "/verifications", `{"kind":"acceptance","target_refs":["`+work+`"],"environment":"test","summary":"Needs operator sign-off","verdict":"pending","details":{"next_owner":"human","next_action":"Sign off the export"}}`, "", 201)
	actionJSON(t, router, "POST", "/checkpoint", `{"summary":"First check","next":"Check the audit log"}`, token, 200)
	actionJSON(t, router, "POST", "/checkpoint", `{"summary":"Audit complete","work_followup":"none","replace":true}`, token, 200)
	finish()
	card := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)
	if card["progress"].(map[string]any)["next_action"] != "Sign off the export" {
		t.Fatalf("explicit acceptance handoff lost: %v", card["progress"])
	}
}

func TestWorkReceiptSettlesOnlyCapturedInput(t *testing.T) {
	router, work, _, token, finish := auditWorker(t)
	// A second manual dispatch to this scope arrives after the original batch was claimed.
	const prompt = "Check a newly reported mismatch"
	actionJSON(t, router, "POST", "/runs", `{"target_kind":"work","target":"`+work+`","role":"worker","profile":"codex","prompt":"`+prompt+`"}`, "", 202)
	queued := actionJSON(t, router, "GET", "/pending?target="+work+"&state=queued", "", "", 200)["items"].([]any)
	if len(queued) != 1 {
		t.Fatalf("late input: %v", queued)
	}
	lateID := queued[0].(map[string]any)["id"]
	actionJSON(t, router, "POST", "/checkpoint", noWorkFollowup, token, 200)
	finish()
	waitAction(t, func() bool {
		claimed := actionJSON(t, router, "GET", "/pending?target="+work+"&state=claimed", "", "", 200)["items"].([]any)
		return len(claimed) == 1 && claimed[0].(map[string]any)["id"] == lateID
	})
}

func TestWorkReceiptCannotCancelEditedSchedule(t *testing.T) {
	router, work, _, token, finish := auditWorker(t)
	receipt := actionJSON(t, router, "POST", "/checkpoint", `{"summary":"Export checked","next":"Verify release","after":"3h"}`, token, 200)
	schedule := receipt["handoff_schedule_id"].(string)
	actionJSON(t, router, "PATCH", "/schedules/"+schedule, `{"revision":1,"prompt":"Verify the independent release test","after":"4h"}`, "", 200)
	actionJSON(t, router, "POST", "/checkpoint", `{"summary":"Audit complete","work_followup":"none","replace":true}`, token, 409)
	finish()
	saved := actionJSON(t, router, "GET", "/schedules/"+schedule, "", "", 200)
	card := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)
	if saved["state"] != "active" || saved["revision"] != float64(2) || saved["prompt"] != "Verify the independent release test" || card["continuation_md"] != "Verify release" {
		t.Fatalf("replacement mutated a newer arrangement: %v, handoff %v", saved, card["continuation_md"])
	}
}

func TestFailedAcceptanceReopensArrangementAfterWorkReceipt(t *testing.T) {
	router, work, _, token, finish := auditWorker(t)
	actionJSON(t, router, "POST", "/checkpoint", noWorkFollowup, token, 200)
	finish()
	actionJSON(t, router, "POST", "/verifications", `{"kind":"acceptance","target_refs":["`+work+`"],"environment":"test","summary":"Export is missing one column","verdict":"failed"}`, "", 201)
	items := actionJSON(t, router, "GET", "/work?unarranged=true", "", "", 200)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != work {
		t.Fatal("failed acceptance still needs an arrangement")
	}
}
