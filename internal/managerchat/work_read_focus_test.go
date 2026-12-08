package managerchat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

func TestWorkDetailReadBecomesSavedAndInheritedFocus(t *testing.T) {
	const title = "交接清单复核"
	const note = "北库签字样单已封存"
	var north, south, noDetails struct{ ID string }
	reason := func(_ context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
		call := managerops.Input{Name: "get_work", Path: map[string]string{"id": north.ID}}
		switch in.Message.Text {
		case "打开南库":
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "查看南库"}, nil
		case "按同名标题查询":
			call.Path["id"] = title
		case "按不存在的名字查询":
			call.Path["id"] = "不存在的交接"
		case "查看没有详情的响应":
			call.Path["id"] = noDetails.ID
		case "核对返回了其他 ID 的详情":
			call.Path["id"] = noDetails.ID
			call.Query = map[string]string{"environment": "test"}
		case "只列出缺少详情的测试对照":
			call = managerops.Input{Name: "list_work", Query: map[string]string{"q": "缺少详情的测试对照"}}
		case "列出同名工作":
			call = managerops.Input{Name: "list_work", Query: map[string]string{"q": title}}
		case "我接着补一句：" + note:
			if in.CurrentFocus == nil || in.CurrentWorkID != "" || in.CurrentRunID != "" {
				return managerchat.Decision{}, fmt.Errorf("unexpected inherited focus or assignment: %v %q %q", in.CurrentFocus, in.CurrentWorkID, in.CurrentRunID)
			}
			body, err := json.Marshal(map[string]string{"target_type": "work", "target_id": in.CurrentFocus.ID, "kind": "progress", "summary": note})
			if err != nil {
				return managerchat.Decision{}, err
			}
			call = managerops.Input{Name: "create_update", Body: body}
		}
		return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &call}, nil
	}
	db, service, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: reasonerFunc(reason), ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	})
	domain := chi.NewRouter()
	domain.Mount("/api/v1", router)
	service.UseDomainHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/work/"+noDetails.ID {
			if r.URL.Query().Get("environment") == "test" {
				fmt.Fprintf(w, `{"id":%q}`, north.ID)
			} else {
				fmt.Fprint(w, "{}")
			}
			return
		}
		domain.ServeHTTP(w, r)
	}))
	chatRequest(t, router, "POST", "/work", `{"title":"交接清单复核","outcome":"北库清单"}`, 201, &north)
	chatRequest(t, router, "POST", "/work", `{"title":"交接清单复核","outcome":"南库清单"}`, 201, &south)
	chatRequest(t, router, "POST", "/work", `{"title":"缺少详情的测试对照"}`, 201, &noDetails)
	runningChat(t, service)
	var anchor managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(
		`{"request_id":"open-south","text":"打开南库","focus":{"kind":"work","id":%q}}`, south.ID), 202, &anchor)
	waitTurn(t, router, anchor.ID, "answered")
	// Represent an older assignment recorded for the south card without starting a worker.
	if _, err := db.Exec("UPDATE manager_chat_turns SET work_id=? WHERE id=?", south.ID, anchor.ID); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, message, status, focus string }{
		{"ambiguous", "按同名标题查询", "rejected", south.ID},
		{"missing", "按不存在的名字查询", "rejected", south.ID},
		{"no-details", "查看没有详情的响应", "completed", south.ID},
		{"mismatched-result", "核对返回了其他 ID 的详情", "completed", south.ID},
		{"list", "列出同名工作", "completed", south.ID},
		{"compare", "比较 " + south.ID + " 和 " + north.ID, "completed", south.ID},
		{"list-one", "只列出缺少详情的测试对照", "completed", south.ID},
		{"compare-links", "比较 https://pmc.example.invalid/#/work/work/" + south.ID + " 和 " + north.ID, "completed", south.ID},
		{"comparison-by-description", "保留当前南库这张工作。只读另一张同名的北库原卡作为对照，下一句仍记南库。", "completed", south.ID},
		{"keep-selection", "去北库看看上一批发了什么，继续留在原卡", "completed", south.ID},
		{"comparison-by-id", "只读 " + north.ID + " 作参考，仍在原卡继续", "completed", south.ID},
		{"comparison-by-link", "Read https://pmc.example.invalid/#/work/work/" + north.ID + " for comparison. Keep the current card.", "completed", south.ID},
		{"choose", "换回北库，请读原卡", "completed", north.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := sendTurn(t, router, tc.name, tc.message)
			turn := waitTurn(t, router, request.ID, "answered")
			if turn.Focus == nil || turn.Focus.ID != tc.focus || turn.WorkID != "" || turn.RunID != "" || turn.Action == nil || turn.Action.Status != tc.status {
				t.Fatalf("wrong saved focus or receipt: %+v", turn)
			}
			if tc.name == "ambiguous" && len(turn.Action.Refs) != 2 {
				t.Fatalf("expected both same-name candidates, got %+v", turn.Action)
			}
			if tc.name == "list-one" && (len(turn.Action.Refs) != 1 || turn.Action.Refs[0].ID != noDetails.ID) {
				t.Fatalf("expected one unselected listing, got %+v", turn.Action)
			}
			if (tc.name == "choose" || tc.name == "keep-selection" || strings.HasPrefix(tc.name, "comparison-by-")) && (len(turn.Action.Refs) != 1 || turn.Action.Refs[0].ID != north.ID) {
				t.Fatalf("read a different Work: %+v", turn.Action)
			}
			var reloaded page
			chatRequest(t, router, "GET", "/manager/chat?include_facts=true", "", 200, &reloaded)
			if reloaded.CurrentFocus == nil || reloaded.CurrentFocus.ID != tc.focus || (tc.focus == north.ID && reloaded.CurrentWorkID != "") {
				t.Fatalf("reloaded focus=%+v linked assignment=%s", reloaded.CurrentFocus, reloaded.CurrentWorkID)
			}
		})
	}
	var works, runs, updates int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM work_items),(SELECT count(*) FROM runs),(SELECT count(*) FROM updates)").Scan(&works, &runs, &updates); err != nil {
		t.Fatal(err)
	}
	if works != 3 || runs != 0 || updates != 0 {
		t.Fatalf("read-only requests changed work/run/update counts: %d/%d/%d", works, runs, updates)
	}
	request := sendTurn(t, router, "append-note", "我接着补一句："+note)
	turn := waitTurn(t, router, request.ID, "answered")
	if turn.Action == nil || turn.Action.Status != "completed" || turn.Action.Name != "create_update" {
		t.Fatalf("missing note receipt: %+v", turn)
	}
	var savedNote struct{ Items []struct{ Summary string } }
	chatRequest(t, router, "GET", "/updates?target_type=work&target_id="+north.ID, "", 200, &savedNote)
	if len(savedNote.Items) != 1 || savedNote.Items[0].Summary != note {
		t.Fatalf("wrong notes on north: %+v", savedNote.Items)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM updates").Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected just the explicitly requested note, count=%d err=%v", count, err)
	}
	var previous managerchat.Turn
	chatRequest(t, router, "GET", "/manager/chat/messages/"+anchor.ID, "", 200, &previous)
	if previous.Focus == nil || previous.Focus.ID != south.ID || previous.WorkID != south.ID {
		t.Fatalf("older assignment changed: %+v", previous)
	}
}

func TestWebInvestigationUsesWorkContextWithoutEndingAtStatus(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	_, chat, router := openChat(t, filepath.Join(root, "pmc.db"), managerchat.Config{
		GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction,
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	var work struct{ ID string }
	chatRequest(t, router, "POST", "/work", `{"title":"Sample delivery","outcome":"Investigate sample delivery overhead"}`, 201, &work)
	runningChat(t, chat)
	status := sendTurn(t, router, "status", "What is the recorded status of Sample delivery?")
	status = waitTurn(t, router, status.ID, "answered")
	if status.Action == nil || status.Action.Name != "get_work" || status.Action.Status != "completed" || status.Focus == nil || status.Focus.ID != work.ID || status.RunID != "" {
		t.Fatalf("status should read and select the Work without execution: %+v", status)
	}
	const request = "Does Sample delivery cache each response? Look at the current source and staging evidence read-only, then suggest the smallest way to reduce overhead."
	inspection := sendTurn(t, router, "inspection", request)
	inspection = waitTurn(t, router, inspection.ID, "dispatched")
	if inspection.Decision != managerchat.ContinueWorkDecision || inspection.WorkID != work.ID || inspection.RunID == "" {
		t.Fatalf("investigation should continue on the selected Work: %+v", inspection)
	}
	runs := actionJSON(t, router, "GET", "/runs", "", "", 200)["items"].([]any)
	if len(runs) != 1 || !strings.Contains(runs[0].(map[string]any)["prompt"].(string), request) {
		t.Fatalf("expected one Run preserving the requested checks and limits: %+v", runs)
	}
}

func TestWebAdviceLinksOnlyWorkReadInThisTurn(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	_, chat, router := openChat(t, filepath.Join(root, "pmc.db"), managerchat.Config{GlobalACP: true, LoadFacts: managerchat.LoadFacts})
	makeWork := func(title string) string {
		return actionJSON(t, router, "POST", "/work", fmt.Sprintf(`{"title":%q}`, title), "", 201)["id"].(string)
	}
	a, b := makeWork("Sample inventory"), makeWork("Sample balance")
	t.Setenv("ACP_TEST_UNREAD_WORK", makeWork("Unrelated"))
	runningChat(t, chat)
	want := []managerchat.ActionReference{{Kind: "work", ID: a, Label: "Sample inventory"}, {Kind: "work", ID: b, Label: "Sample balance"}}
	for index, text := range []string{"Which sample cards should I pick up next?", "Which sample cards should I pick up next? Reply first."} {
		turn := sendTurn(t, router, fmt.Sprintf("advice-%d", index), text)
		waitTurn(t, router, turn.ID, "answered")
		var stored managerchat.Turn
		chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &stored)
		if !slices.Equal(stored.ReplyRefs, want) || stored.Reply != "Review the inventory, then the balance." || stored.Action != nil || stored.RunID != "" || stored.WorkID != "" {
			t.Fatalf("advice should retain just its verified card links: %+v", stored)
		}
	}
}

func TestWebWorkLookupSeparatesNamedProjectFromInheritedFocus(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	_, chat, router := openChat(t, filepath.Join(root, "pmc.db"), managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts}, mission.ProjectWorkGroupsMigration, mission.GroupPlanMigration)
	create := func(project, work string) (string, managerchat.ActionReference) {
		id := actionJSON(t, router, "POST", "/missions", fmt.Sprintf(`{"kind":"project","title":%q}`, project), "", 201)["id"].(string)
		card := actionJSON(t, router, "POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, work, id), "", 201)["id"].(string)
		return id, managerchat.ActionReference{Kind: "work", ID: card, Label: work}
	}
	a, pier := create("Harbor", "Gate checklist for the pier")
	_, grove := create("Orchard", "Gate checklist for the grove")
	runningChat(t, chat)
	ask := func(id, text, fields string) managerchat.Turn {
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":%q,"text":%q%s}`, id, text, fields), 202, &turn)
		return waitTurn(t, router, turn.ID, "answered")
	}
	anchor := fmt.Sprintf(`,"focus":{"kind":"project","id":%q}`, a)
	ask("first", "Show Harbor.", anchor)
	const question = "Compare Harbor and Orchard gate checklists. Give me their original cards."
	for _, tc := range []struct {
		name, fields string
		want         []managerchat.ActionReference
	}{
		{"inherited", "", []managerchat.ActionReference{pier, grove}},
		{"selected", fmt.Sprintf(`,"project_id":%q`, a), []managerchat.ActionReference{pier}},
		{"anchored", anchor, []managerchat.ActionReference{pier}},
	} {
		out := ask(tc.name, question, tc.fields)
		if !slices.Equal(out.ReplyRefs, tc.want) || out.Focus == nil || out.Focus.ID != a || out.RunID != "" || out.Action != nil {
			t.Fatalf("%s: %+v", tc.name, out)
		}
	}
}
