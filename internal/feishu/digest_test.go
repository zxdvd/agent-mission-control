package feishu_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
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
	turn("q1", "Which option?")
	att := question("Choose a release date")
	closed := question("Superseded")
	call(t, router, "PATCH", "/attentions/"+closed, map[string]any{"state": "resolved", "answer": "Already done", "expected_revision": 1}, 200)
	update("progress", "routine progress")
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
	for _, value := range []string{"old history", "routine progress", "Superseded", "Already done"} {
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
