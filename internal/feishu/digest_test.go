package feishu_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

type digestReasoner func(managerchat.ReasoningInput) managerchat.Decision

func (f digestReasoner) Decide(_ context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
	return f(in), nil
}

func TestPersonalDigestAndQuotedReplies(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	wire := &transportFixture{appID: "app", failOnce: "personal"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "digest.db"), wire)
	defer db.Close()
	router := chi.NewRouter()
	ledger.Register(router, db)
	mission.Register(router, db)
	chat := managerchat.New(db, managerchat.Config{Reasoner: digestReasoner(func(in managerchat.ReasoningInput) managerchat.Decision {
		if in.Message.Text == "Which option?" {
			return managerchat.Decision{Kind: managerchat.ClarifyDecision, Reply: "Choose A or B"}
		}
		if in.Message.Text == "Option B" {
			if len(in.History) != 1 || in.History[0].Text != "Which option?" {
				return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "WRONG CONTEXT"}
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "B recorded in the original conversation"}
		}
		return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "A different topic"}
	})})
	chat.Register(router)
	ctx, cancel := context.WithCancel(t.Context())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	post := func(path string, v any, status int) map[string]any { return call(t, router, "POST", path, v, status) }
	turn := func(req, text string) {
		post("/manager/chat/messages", map[string]string{"request_id": req, "text": text}, 202)
		wait(t, func() bool {
			var state string
			return db.QueryRow("SELECT state FROM manager_chat_turns WHERE request_id=?", req).Scan(&state) == nil && state == "answered"
		})
	}
	work := post("/work", map[string]string{"title": "Release", "status": "open"}, 201)["id"].(string)
	update := func(kind, summary string) {
		post("/updates", map[string]string{"kind": kind, "target_type": "work", "target_id": work, "summary": summary}, 201)
	}
	question := func(q string) string {
		return post("/attentions", map[string]string{"target_type": "work", "target_id": work, "question": q}, 201)["id"].(string)
	}
	update("highlight", "old history")
	pair(t, bridge, api, "personal", "pair1")
	bind := items(t, api, "/feishu/bindings")[0].(map[string]any)["id"].(string)
	path := "/feishu/bindings/" + bind + "/digest"
	call(t, api, "PUT", path, map[string]any{"enabled": true, "revision": 1}, 200)
	// A verified group-origin conversation stays quotable. A Web turn in the same window stays private.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, err = managerchat.EnqueueGroupReply(ctx, tx, managerchat.Request{RequestID: "q1", Text: "Which option?"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool {
		var state string
		return db.QueryRow("SELECT state FROM manager_chat_turns WHERE request_id='q1'").Scan(&state) == nil && state == "answered"
	})
	turn("unrelated-web", "Web-only question")
	att := question("Choose a release date")
	preview := post("/manager/chat/attentions/"+att+"/advice", map[string]int{"expected_revision": 1}, 200)
	if preview["reply"] != "A different topic" {
		t.Fatalf("expected private advice: %v", preview)
	}
	closed := question("Superseded")
	call(t, router, "PATCH", "/attentions/"+closed, map[string]any{"state": "resolved", "answer": "Already done", "expected_revision": 1}, 200)
	update("progress", "routine progress")
	post("/updates", map[string]string{"target_type": "work", "target_id": work, "actor": "Sample executor", "kind": "execution_delivered", "summary": "Silent stage delivery"}, 201)
	update("result", "Review the release artifact")
	if _, err := db.Exec("UPDATE feishu_bindings SET digest_due='' WHERE id=?", bind); err != nil {
		t.Fatal(err)
	}
	stop := runBridge(t, bridge)
	defer stop()
	wait(t, func() bool { return len(wire.recorded("personal")) >= 2 })
	calls := wire.recorded("personal")
	if len(calls) != 2 || calls[0] != calls[1] {
		t.Fatalf("retry changed card or identity: %+v", calls)
	}
	card := calls[0]
	var payload struct {
		Schema string
		Body   struct {
			Elements []struct {
				Tag      string
				Expanded bool
			}
		}
	}
	if json.Unmarshal([]byte(card.text), &payload) != nil || payload.Schema != "2.0" || len(payload.Body.Elements) != 4 ||
		payload.Body.Elements[2].Tag != "collapsible_panel" || payload.Body.Elements[2].Expanded {
		t.Fatalf("unexpected card: %s", card.text)
	}
	for _, value := range []string{"1. Manager 等你回复", "2. 待决定", "Choose A or B", "Review the release artifact", "Choose a release date"} {
		if !strings.Contains(card.text, value) {
			t.Errorf("card missing %s", value)
		}
	}
	for _, value := range []string{"old history", "routine progress", "Silent stage delivery", "Superseded", "Already done", "A different topic"} {
		if strings.Contains(card.text, value) {
			t.Errorf("card contained %s", value)
		}
	}
	turn("q2", "Unrelated newer web turn")
	quote := func(id, text string) {
		msg := event(id, "personal", text)
		msg.ParentID = "om_card_" + card.uuid
		receive(t, bridge, msg)
	}
	quote("ambiguous", "选 B")
	if len(items(t, api, "/runs?target_kind=manager")) != 0 {
		t.Fatal("ambiguous reply dispatched")
	}
	quote("answer", "2 决定 Friday")
	quote("answer", "2 决定 Friday")
	quote("stale", "2 决定 Tuesday")
	got := call(t, router, "GET", "/attentions/"+att, nil, 200)
	if got["answer"] != "Friday" || got["state"] != "resolved" {
		t.Fatalf("wrong decision: %+v", got)
	}
	quote("followup", "1 Option B")
	quote("followup", "1 Option B")
	wait(t, func() bool {
		var reply string
		return db.QueryRow("SELECT reply FROM manager_chat_turns WHERE text='Option B'").Scan(&reply) == nil && reply == "B recorded in the original conversation"
	})
	var count int
	if err := db.QueryRow("SELECT count(*) FROM manager_chat_turns WHERE text='Option B'").Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate follow-up", err, count)
	}
	call(t, api, "PUT", path, map[string]any{"enabled": false, "revision": 2}, 200)
	quote("revoked", "1 Late reply")
	var gotText string
	if err := db.QueryRow("SELECT text FROM feishu_outbox WHERE message_id='revoked'").Scan(&gotText); err != nil || !strings.Contains(gotText, "停用") {
		t.Fatalf("revoked card response: %s %v", gotText, err)
	}
}

func TestDigestBoundedWindowsAndSwitchingGroups(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "switch.db"), wire)
	defer db.Close()
	router := chi.NewRouter()
	mission.Register(router, db)
	pair(t, bridge, api, "group-one", "pair-one")
	first := items(t, api, "/feishu/bindings")[0].(map[string]any)["id"].(string)
	pair(t, bridge, api, "group-two", "pair-two")
	second := items(t, api, "/feishu/bindings")[0].(map[string]any)["id"].(string)
	enable := func(id string) {
		call(t, api, "PUT", "/feishu/bindings/"+id+"/digest", map[string]any{"enabled": true, "revision": 1}, 200)
	}
	due := func(id string) {
		if _, err := db.Exec("UPDATE feishu_bindings SET digest_due='' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	}
	update := func(summary string) {
		call(t, router, "POST", "/updates", map[string]string{"kind": "highlight", "summary": summary}, 201)
	}
	enable(first)
	for i := range 10 {
		update(fmt.Sprintf("signal %d", i))
	}
	stop := runBridge(t, bridge)
	defer stop()
	due(first)
	wait(t, func() bool { return len(wire.recorded("group-one")) == 1 })
	var remaining int
	if err := db.QueryRow("SELECT count(*) FROM feishu_digest_pending WHERE binding_id=?", first).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatal("window dropped overflow", remaining, err)
	}
	var validWindow bool
	if err := db.QueryRow("SELECT julianday(digest_due)>julianday('now','+4 minutes') FROM feishu_bindings WHERE id=?", first).Scan(&validWindow); err != nil || !validWindow {
		t.Fatal("missing delivery cooldown", err)
	}
	enable(second)
	update("password: synthetic-password-value")
	due(second)
	wait(t, func() bool { return len(wire.recorded("group-two")) == 1 })
	got := wire.recorded("group-two")[0]
	if strings.Contains(got.text, "synthetic-password") || strings.Contains(got.text, "signal") || !strings.Contains(got.text, "详情请在工作台查看") {
		t.Fatalf("wrong group payload: %s", got.text)
	}
	msg := event("single", "group-two", "2027 年再跟进")
	msg.ParentID = "om_card_" + got.uuid
	receive(t, bridge, msg)
	var payload string
	if err := db.QueryRow("SELECT request_json FROM manager_chat_turns WHERE text LIKE '%2027 年再跟进'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var request managerchat.Request
	if err := json.Unmarshal([]byte(payload), &request); err != nil || request.Focus == nil || request.Focus.Kind != "update" {
		t.Fatalf("single quote lost its source: %+v %v", request, err)
	}
}

func startReminderGroup(t *testing.T, bridge *feishu.Bridge, api http.Handler, group string) string {
	t.Helper()
	pair(t, bridge, api, group, "pair-"+group)
	binding := items(t, api, "/feishu/bindings")[0].(map[string]any)["id"].(string)
	call(t, api, "PUT", "/feishu/bindings/"+binding+"/digest", map[string]any{"enabled": true, "revision": 1}, 200)
	return binding
}

func digestDomain(t *testing.T, db *sql.DB) (http.Handler, string) {
	t.Helper()
	router := chi.NewRouter()
	ledger.Register(router, db)
	mission.Register(router, db)
	work := call(t, router, "POST", "/work", map[string]string{"title": "Delivery"}, 201)["id"].(string)
	return router, work
}

func digestQuestion(t *testing.T, router http.Handler, work, text string) string {
	t.Helper()
	return call(t, router, "POST", "/attentions", map[string]string{"target_type": "work", "target_id": work, "question": text}, 201)["id"].(string)
}

func tickDigest(t *testing.T, bridge *feishu.Bridge, at time.Time) {
	t.Helper()
	if err := feishu.DeliverDigest(bridge, t.Context(), at); err != nil {
		t.Fatal(err)
	}
}

// Commit an assembled card at the same durable boundary used by older servers.
func freezeDigest(t *testing.T, db *sql.DB, at time.Time) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := feishu.PrepareDigest(t.Context(), tx, "app", at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedDigestAfterBindingSwitch(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "switch.db"), wire)
	defer db.Close()
	router, work := digestDomain(t, db)
	startReminderGroup(t, bridge, api, "old")
	digestQuestion(t, router, work, "Only old group")
	at := time.Now().Add(6 * time.Minute)
	freezeDigest(t, db, at)
	startReminderGroup(t, bridge, api, "new")
	digestQuestion(t, router, work, "Only new group")
	tickDigest(t, bridge, at.Add(time.Minute))
	cards := wire.recorded("new")
	if len(wire.recorded("old")) != 0 || len(cards) != 1 || !strings.Contains(cards[0].text, "Only new group") || strings.Contains(cards[0].text, "Only old group") {
		t.Fatalf("wrong destination or payload: %v, %v", wire.recorded("old"), cards)
	}
}

func TestPreparedDigestAfterHumanAnswer(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "digest.db"), wire)
	defer db.Close()
	router, work := digestDomain(t, db)
	startReminderGroup(t, bridge, api, "group")
	old := digestQuestion(t, router, work, "Already answered")
	live := digestQuestion(t, router, work, "Still pending")
	call(t, router, "POST", "/updates", map[string]string{"kind": "result", "summary": "Keep this result"}, 201)
	freezeDigest(t, db, time.Now().Add(6*time.Minute))
	call(t, router, "PATCH", "/attentions/"+old, map[string]any{"state": "resolved", "answer": "Done", "expected_revision": 1}, 200)
	tickDigest(t, bridge, time.Now().Add(7*time.Minute))
	if got := len(wire.recorded("group")); got != 1 {
		t.Fatalf("sent %d cards, want 1", got)
	}
	card := wire.recorded("group")[0]
	if strings.Contains(card.text, "Already answered") || !strings.Contains(card.text, "Still pending") || !strings.Contains(card.text, "Keep this result") {
		t.Fatalf("stale or missing item in mixed card: %s", card.text)
	}
	msg := event("decide", "group", "1 决定 Yes")
	msg.ParentID = "om_card_" + card.uuid
	receive(t, bridge, msg)
	if got := call(t, router, "GET", "/attentions/"+live, nil, 200); got["answer"] != "Yes" {
		t.Fatalf("renumbered quote: %v", got)
	}
}

func TestDigestRetryAfterRestart(t *testing.T) {
	for _, change := range []string{"unchanged", "answered", "revised", "switched"} {
		t.Run(change, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "restart.db")
			wire := &transportFixture{appID: "app", failOnce: "first"}
			db, bridge, api := openBridge(t, path, wire)
			router, work := digestDomain(t, db)
			binding := startReminderGroup(t, bridge, api, "first")
			id := digestQuestion(t, router, work, "Original question")
			result := call(t, router, "POST", "/updates", map[string]string{"kind": "result", "summary": "Independent result"}, 201)["id"].(string)
			at := time.Now().Add(6 * time.Minute)
			tickDigest(t, bridge, at)
			calls := wire.recorded("first")
			if len(calls) != 1 {
				t.Fatalf("expected one uncertain send, got %v", calls)
			}
			original := calls[0]
			// Replay the same queued occurrence while delivery is uncertain.
			for range 2 {
				if _, err := db.Exec("INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source) VALUES(?,'update',?)", binding, result); err != nil {
					t.Fatal(err)
				}
			}
			switch change {
			case "answered":
				call(t, router, "PATCH", "/attentions/"+id, map[string]any{"state": "resolved", "answer": "Recorded", "expected_revision": 1}, 200)
			case "revised":
				call(t, router, "PATCH", "/attentions/"+id, map[string]any{"question": "Revised question", "expected_revision": 1}, 200)
			case "switched":
				startReminderGroup(t, bridge, api, "second")
				digestQuestion(t, router, work, "New group only")
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, bridge, _ = openBridge(t, path, wire)
			defer db.Close()
			tickDigest(t, bridge, at.Add(2*time.Second))
			if change == "answered" || change == "revised" {
				// A replay can also reach the pending table after the uncertain card was retired.
				if _, err := db.Exec("INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source) VALUES(?,'update',?)", binding, result); err != nil {
					t.Fatal(err)
				}
			}
			tickDigest(t, bridge, at.Add(10*time.Minute))
			after := wire.recorded("first")
			var receipt string
			var attempts int
			if err := db.QueryRow("SELECT message_id,attempts FROM feishu_digests WHERE uuid=?", original.uuid).Scan(&receipt, &attempts); err != nil {
				t.Fatal(err)
			}
			if change == "unchanged" {
				if len(after) != 2 || after[1] != original || receipt != "om_card_"+original.uuid || attempts != 2 {
					t.Fatalf("retry changed identity or content: %v / %q / %d", after, receipt, attempts)
				}
				return
			}
			if attempts != 1 || receipt != "" {
				t.Fatalf("obsolete original retried or marked delivered: %d / %q", attempts, receipt)
			}
			quote := event("uncertain", "first", "2 继续跟进")
			quote.ParentID = "om_card_" + original.uuid
			receive(t, bridge, quote)
			var delegated int
			if err := db.QueryRow("SELECT count(*) FROM feishu_inbox WHERE message_id=? AND pending_id IS NOT NULL", quote.ID).Scan(&delegated); err != nil || delegated != 0 {
				t.Fatalf("uncertain quote created a Manager dispatch: %d, %v", delegated, err)
			}
			if change == "answered" {
				var hint string
				if err := db.QueryRow("SELECT text FROM feishu_outbox WHERE message_id=?", quote.ID).Scan(&hint); err != nil || !strings.Contains(hint, "无法核对") {
					t.Fatalf("ambiguous quote feedback: %q / %v", hint, err)
				}
				plain := event("new-job", "first", "New work")
				receive(t, bridge, plain)
				ordinaryQuote := event("known-quote", "first", "Follow up")
				ordinaryQuote.ParentID = plain.ID
				receive(t, bridge, ordinaryQuote)
				var dispatched int
				if err := db.QueryRow("SELECT count(*) FROM feishu_inbox WHERE message_id IN (?,?) AND pending_id IS NOT NULL", plain.ID, ordinaryQuote.ID).Scan(&dispatched); err != nil || dispatched != 2 {
					t.Fatalf("ordinary group dispatches: %d / %v", dispatched, err)
				}
			}
			if change == "revised" {
				if len(after) != 2 || after[1].uuid == original.uuid || !strings.Contains(after[1].text, "Revised question") || strings.Contains(after[1].text, "Independent result") {
					t.Fatalf("new revision mixed with a replay: %v", after)
				}
			} else if len(after) != 1 {
				t.Fatalf("obsolete or duplicate notification: %+v", after)
			}
			if change == "switched" {
				newGroup := wire.recorded("second")
				if len(newGroup) != 1 || !strings.Contains(newGroup[0].text, "New group only") || strings.Contains(newGroup[0].text, "Original question") || strings.Contains(newGroup[0].text, "Independent result") {
					t.Fatalf("wrong binding payload: %+v", newGroup)
				}
			}
		})
	}
}

func TestOpenArtifactQuestionSurvivesIdentityMerge(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "merge.db"), wire)
	defer db.Close()
	router, _ := digestDomain(t, db)
	startReminderGroup(t, bridge, api, "group")
	artifact := func(uri string) string {
		return call(t, router, "POST", "/artifacts", map[string]string{"uri": uri}, 201)["id"].(string)
	}
	old := artifact("https://example.org/old/item")
	current := artifact("https://example.org/new/item")
	id := call(t, router, "POST", "/attentions", map[string]string{"target_type": "artifact", "target_id": old, "question": "Choose owner"}, 201)["id"].(string)
	at := time.Now().Add(6 * time.Minute)
	freezeDigest(t, db, at)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := mission.RepointArtifact(t.Context(), tx, old, current); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tickDigest(t, bridge, at)
	tickDigest(t, bridge, at.Add(6*time.Minute))
	cards := wire.recorded("group")
	if len(cards) != 1 {
		t.Fatalf("open question after merge: got %d cards", len(cards))
	}
	msg := event("answer", "group", "决定 Sam")
	msg.ParentID = "om_card_" + cards[0].uuid
	receive(t, bridge, msg)
	if got := call(t, router, "GET", "/attentions/"+id, nil, 200); got["answer"] != "Sam" || got["target_id"] != current {
		t.Fatalf("incorrect target or frozen revision: %v", got)
	}
}

func TestGroupReportsWorkerRoundFromItsTerminalReceipt(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "round.db"), wire)
	defer db.Close()
	startReminderGroup(t, bridge, api, "group")
	router, work := digestDomain(t, db)
	run := call(t, api, "POST", "/runs", map[string]string{"target_kind": "work", "target": work, "role": "worker", "profile": "codex", "prompt": "Compare releases"}, 202)["id"].(string)
	at := time.Now().Add(time.Hour)
	update := func(target, kind, actor, summary string) {
		t.Helper()
		call(t, router, "POST", "/updates", map[string]string{"target_type": "work", "target_id": target, "kind": kind, "actor": actor, "run_id": run, "summary": summary}, 201)
	}
	settle(t, db, run, "Processing", false)
	for i, part := range []string{"REL-801 已校验", "CR 1035 等待签核", "PR #77 已交付"} {
		card := call(t, router, "POST", "/work", map[string]string{"title": "Component"}, 201)["id"].(string)
		update(card, "result", run, part)
		if i == 1 {
			digestQuestion(t, router, card, "Approve the release?")
		}
		tickDigest(t, bridge, at)
		calls := wire.recorded("group")
		if i == 0 && len(calls) != 0 || i > 0 && (len(calls) != 1 || !strings.Contains(calls[0].text, "Approve the release?") || strings.Contains(calls[0].text, part)) {
			t.Fatalf("unexpected delivery in component window %d: %v", i, calls)
		}
		at = at.Add(6 * time.Minute)
	}
	update(work, "highlight", run, "Independent release warning")
	update(work, "result", "operator", "Independent operator finding")
	settle(t, db, run, deliverySummary+"\nWork "+work+" Run "+run, true)
	if _, err := db.Exec("UPDATE runs SET checkpoint=json_set(checkpoint,'$.next','请确认 REL-432') WHERE id=?", run); err != nil {
		t.Fatal(err)
	}
	tickDigest(t, bridge, at.Add(time.Hour))
	got := wire.recorded("group")
	if len(got) != 2 {
		t.Fatalf("expected one question and one terminal digest, got %v", got)
	}
	card := got[1].text
	assertReadableDelivery(t, strings.ReplaceAll(card, `\n`, "\n"))
	for _, want := range []string{"Independent release warning", "Independent operator finding", "REL-801 已校验", "CR 1035 等待签核", "PR #77 已交付", "下一步：请确认 REL-432", `"tag":"lark_md"`} {
		if !strings.Contains(card, want) {
			t.Errorf("missing %q in %s", want, card)
		}
	}
	tickDigest(t, bridge, at.Add(2*time.Hour))
	if calls := wire.recorded("group"); len(calls) != 2 {
		t.Fatalf("repeated a settled round: %v", calls)
	}
}

const deliverySummary = "REL-432 三项核对完成。MR !47 已通过；PR #563 等待评审。\nhttps://example.invalid/repo/-/merge_requests/47\ncommit: 09abcdef12345678abcdef12345678abcdef1234\n工作目录：/workspace/checkouts/worker"

func assertReadableDelivery(t *testing.T, text string) {
	t.Helper()
	for _, want := range []string{"REL-432 三项核对完成。", "MR !47 已通过", "PR #563 等待评审", "https://example.invalid/repo/-/merge_requests/47", "\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q: %s", want, text)
		}
	}
	for _, leak := range []string{"09abcdef", "/workspace/checkouts", "工作目录", "W_", "R_"} {
		if strings.Contains(text, leak) {
			t.Errorf("unexpected %q: %s", leak, text)
		}
	}
}
