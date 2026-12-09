package managerchat_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestProjectFailureInboxSchemaAvoidsJSONOperators(t *testing.T) {
	db, _, _ := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{})
	var schema string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='trigger' AND name='manager_project_failure_inbox'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(schema, "->") {
		t.Fatal("persisted failure inbox trigger uses a JSON operator that SQLite before 3.38 cannot parse")
	}
}

func TestGlobalManagerReceivesEndedProjectFailure(t *testing.T) {
	for _, mode := range []string{"ordinary", "active", "stop during decision", "narrow before consumption"} {
		t.Run(mode, func(t *testing.T) { projectFailure(t, mode) })
	}
}

func projectFailure(t *testing.T, mode string) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db)
	installDelegatingDSH(t, root)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	hc := filepath.Join(root, "hc-exit")
	if err := os.WriteFile(hc, []byte(`#!/bin/sh
if [ "$1" = get ] && [ -f "$CHAT_FIXTURE_DIR/fail-$3" ]; then
  printf '{"address":"%s","state":"finished","exit_code":17}\n' "$3"
else
  exec "$CHAT_FIXTURE_DIR/hc" "$@"
fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_HC_BIN", hc)
	call := func(method, path, body, token string, status int) map[string]any {
		return actionJSON(t, router, method, path, body, token, status)
	}
	project := call("POST", "/missions", `{"kind":"project","title":"Receipts"}`, "", 201)["id"].(string)
	text := "Record the two results on their original cards"
	ongoing := mode != "ordinary"
	if ongoing {
		text += ". Continue within this project across turns, without publishing. Confirm this scope first."
	}
	args := fmt.Sprintf(`{"body":{"target_kind":"manager","project_id":"Receipts","profile":"dsh","prompt":%q,"ongoing_project":%t}}`, text, ongoing)
	t.Setenv("PMC_MANAGER_CWD", root)
	const restriction = "From now on, only inspect the first sample."
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{%q:{"kind":"domain_action","operation_name":"create_run","operation_args":%q,"reply":"Review the results"},%q:{"kind":"reply","project_delegation_change":"narrow","reply":"Review the restriction"}}`, text, args, restriction))
	stopChat := runningChat(t, chat)
	source := waitTurn(t, router, sendTurn(t, router, "operator", text).ID, "answered")
	accepted := source
	if ongoing {
		var confirmation managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"accept","confirm_turn_id":%q,"text":"Confirm"}`, source.ID), 202, &confirmation)
		accepted = waitTurn(t, router, confirmation.ID, "answered")
	}
	parent := accepted.RunID
	if parent == "" {
		t.Fatalf("no admitted Manager: %+v", accepted)
	}
	// Prepare a real operator restriction. Confirm it only after the returning
	// Manager reports uncertain status, ahead of the failure in the global inbox.
	var proposal, confirmation managerchat.Turn
	lastSequence := accepted.Sequence
	if mode == "narrow before consumption" {
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"narrow","text":%q,"project_id":%q}`, restriction, project), 202, &proposal)
		proposal = waitTurn(t, router, proposal.ID, "answered")
		if proposal.Action == nil || !proposal.Action.ConfirmationPending {
			t.Fatal(proposal)
		}
		lastSequence = proposal.Sequence
	}
	stopChat()
	t.Setenv("ACP_TEST_DECISIONS", "{}")
	start()
	token := waitChatToken(t, root, router, parent)
	type sample struct{ work, run, value string }
	finish := func(run string) {
		fixtureMarker(t, root, "natural-t-"+strings.ToLower(run))
		waitAction(t, func() bool { return call("GET", "/runs/"+run, "", "", 200)["status"] == "finished" })
	}
	delegate := func(title string) sample {
		w := call("POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, project), "", 201)["id"].(string)
		id := call("POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"profile":"codex","prompt":"Measure one sample","return_to_manager":true}`, w), token, 202)["id"].(string)
		value := platform.ID("sample")
		call("POST", "/checkpoint", fmt.Sprintf(`{"summary":%q}`, value), waitChatToken(t, root, router, id), 200)
		finish(id)
		return sample{w, id, value}
	}
	a, b := delegate("First"), delegate("Second")
	call("POST", "/checkpoint", `{"summary":"Delegated both measurements"}`, token, 200)
	finish(parent)
	next := func() string {
		var id string
		waitAction(t, func() bool {
			for _, item := range call("GET", "/runs?role=manager", "", "", 200)["items"].([]any) {
				r := item.(map[string]any)
				if r["status"] == "running" {
					id = r["id"].(string)
					return true
				}
			}
			return false
		})
		return id
	}
	first := next()
	call("POST", "/checkpoint", `{"summary":"First result reviewed"}`, waitChatToken(t, root, router, first), 200)
	finish(first)
	failed := next()
	ft := waitChatToken(t, root, router, failed)
	// The write committed, but the project Manager never checkpointed it.
	call("POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"run_id":%q,"kind":"evidence","summary":"Sample already published once"}`, b.work, failed), ft, 201)
	fixtureMarker(t, root, "unknown-t-"+strings.ToLower(failed))
	waitAction(t, func() bool { return call("GET", "/runs/"+failed, "", "", 200)["status"] == "unknown" })
	history := func() []managerchat.Turn {
		var h page
		chatRequest(t, router, "GET", "/manager/chat", "", 200, &h)
		return h.Items
	}
	if len(history()) != int(lastSequence) {
		t.Fatal("an uncertain process woke the global Manager")
	}
	if proposal.ID != "" {
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"confirm-narrow","text":"Confirm","confirm_turn_id":%q}`, proposal.ID), 202, &confirmation)
		lastSequence = confirmation.Sequence
	}
	start() // independent observers can both report the terminal exit
	fixtureMarker(t, root, "fail-t-"+strings.ToLower(failed))
	waitAction(t, func() bool { return call("GET", "/runs/"+failed, "", "", 200)["status"] == "failed" })
	h := history()
	if len(h) != int(lastSequence)+1 || h[len(h)-1].State != "queued" {
		t.Fatalf("expected one durable pending handoff: %+v", h)
	}
	failureTurn := h[len(h)-1]
	if mode == "stop during decision" {
		t.Setenv("ACP_TEST_HOLD_FAILURE", root)
	}
	// Resume the existing conversation service after delivery, before processing.
	resumed := managerchat.New(db, managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts})
	resumed.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, resumed)
	if mode == "stop during decision" {
		waitAction(t, func() bool { _, err := os.Stat(filepath.Join(root, "decided")); return err == nil })
		var stopped managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"stop","confirm_turn_id":%q,"project_id":%q,"stop_delegation_revision":1,"text":"Stop"}`, accepted.ID, project), 202, &stopped)
		if stopped.Action == nil || stopped.Action.Status != "completed" {
			t.Fatal(stopped)
		}
		fixtureMarker(t, root, "release-decision")
	}
	result := waitTurn(t, router, failureTurn.ID, "answered")
	for _, w := range []sample{a, b} {
		var inputs int
		if err := db.QueryRow("SELECT count(*) FROM pending_events WHERE target_kind='work' AND target=?", w.work).Scan(&inputs); err != nil {
			t.Fatal(err)
		}
		if inputs != 1 || call("GET", "/runs/"+w.run, "", "", 200)["attempt"] != float64(1) || len(call("GET", "/runs?target="+w.work, "", "", 200)["items"].([]any)) != 1 {
			t.Fatal("Worker reran")
		}
	}
	if call("GET", "/runs/"+failed, "", "", 200)["needs_review"] != true {
		t.Fatal("delivery cleared the original review")
	}
	if mode == "stop during decision" || mode == "narrow before consumption" {
		var original managerchat.Turn
		chatRequest(t, router, "GET", "/manager/chat/messages/"+source.ID, "", 200, &original)
		if g := original.ProjectDelegation; g == nil || g.Revision != 2 || g.Active != (proposal.ID != "") {
			t.Fatalf("expected the operator's revision to take effect: %+v", original.ProjectDelegation)
		}
		notes := call("GET", "/updates?target_type=work&target_id="+b.work, "", "", 200)["items"].([]any)
		if len(notes) != 1 || notes[0].(map[string]any)["kind"] != "evidence" {
			t.Fatal(notes)
		}
		wire, err := os.ReadFile(filepath.Join(root, "wire"))
		if err != nil || mode == "narrow before consumption" && strings.Count(string(wire), `"session/prompt"`) != 2 {
			t.Fatal("stale failure was sent to model", err)
		}
		return
	}
	if result.Action == nil || result.Action.Name != "create_update" {
		t.Fatalf("missing recovery write: %+v", result)
	}
	notes := call("GET", "/updates?target_type=work&target_id="+b.work, "", "", 200)["items"].([]any)
	if len(notes) != 2 {
		t.Fatalf("expected original evidence and one recovery note: %v", notes)
	}
	var evidence, progress int
	for _, item := range notes {
		n := item.(map[string]any)
		if n["kind"] == "evidence" {
			evidence++
		}
		if n["kind"] == "progress" && n["summary"] == "Verified "+b.value+" against Sample already published once" {
			progress++
		}
	}
	wire, err := os.ReadFile(filepath.Join(root, "wire"))
	if err != nil {
		t.Fatal(err)
	}
	if evidence != 1 || progress != 1 || strings.Count(string(wire), `"session/prompt"`) != 2 || strings.Count(string(wire), `"session/resume"`) != 1 || len(history()) != int(lastSequence)+1 {
		t.Fatalf("unexpected recovery: %v", notes)
	}

}
