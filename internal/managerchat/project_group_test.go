package managerchat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

func TestManagerWorkGroupingUsesResolvedWorkAndDestination(t *testing.T) {
	type row struct{ ID string }
	var project, other, first, twin, external, major, minor row
	calls := make(chan managerops.Input, 1)
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "chat.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(ctx context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
			var call managerops.Input
			select {
			case call = <-calls:
			case <-ctx.Done():
				return managerchat.Decision{}, ctx.Err()
			}
			if in.Message.RequestID == "to-root" {
				if in.CurrentFocus == nil {
					return managerchat.Decision{}, fmt.Errorf("missing Work focus")
				}
				call.Path = map[string]string{"id": in.CurrentFocus.ID}
			}
			return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &call}, nil
		}), ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
	})
	if _, err := db.Exec(mission.ProjectWorkGroupsMigration); err != nil {
		t.Fatal(err)
	}
	domain := chi.NewRouter()
	domain.Mount("/api/v1", router)
	chat.UseDomainHandler(domain)
	for _, p := range []*row{&project, &other} {
		chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"同名项目"}`, 201, p)
	}
	for _, w := range []*row{&first, &twin, &external} {
		p := project.ID
		if w == &external {
			p = other.ID
		}
		chatRequest(t, router, "POST", "/work", fmt.Sprintf(`{"title":"私聊收发","mission_id":%q}`, p), 201, w)
	}
	groups := "/missions/" + project.ID + "/work-groups"
	chatRequest(t, router, "POST", groups, `{"title":"飞书接入"}`, 201, &major)
	chatRequest(t, router, "POST", groups, fmt.Sprintf(`{"title":"连接配置","parent_id":%q}`, major.ID), 201, &minor)
	var second row
	chatRequest(t, router, "POST", groups, `{"title":"应用接入"}`, 201, &second)
	chatRequest(t, router, "POST", groups, fmt.Sprintf(`{"title":"连接配置","parent_id":%q}`, second.ID), 201, nil)

	// The conversation service is running, the synthetic Worker is already occupied.
	// Starting a scheduler is unnecessary for observing a move of its target.
	if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,prompt,status,created_at,updated_at)
		VALUES('R_busy','work',?,'busy-scope','worker','执行中','running','old','old')`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schedules(id,target_kind,target,role,prompt,timing_kind,timing_spec,timezone,state,created_at,updated_at)
		VALUES('SC_wait','work',?,'worker','等待合入','gitlab_merged','A_fixture','UTC','active','old','old')`, first.ID); err != nil {
		t.Fatal(err)
	}

	run := func(key, text, target, body string, focus *managerchat.Reference) managerchat.Turn {
		t.Helper()
		calls <- managerops.Input{Name: "move_work_group", Path: map[string]string{"id": target}, Body: json.RawMessage(body)}
		message, err := json.Marshal(managerchat.Request{RequestID: key, Text: text, Focus: focus})
		if err != nil {
			t.Fatal(err)
		}
		var ack managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", string(message), 202, &ack)
		return waitTurn(t, router, ack.ID, "answered")
	}
	runningChat(t, chat)
	selectedProject := &managerchat.Reference{Kind: "project", ID: project.ID}
	path := `{"path":["飞书接入","连接配置"]}`
	for _, tc := range []struct{ key, text, target, body, hint string }{
		{"ambiguous-work", "把私聊收发移到飞书接入→连接配置", "私聊收发", path, twin.ID},
		{"guessed-work-id", "把私聊收发移到飞书接入→连接配置", first.ID, path, twin.ID},
		{"ambiguous-project", "把同名项目的私聊收发移回项目", "私聊收发", `{"project_id":"同名项目","path":[]}`, other.ID},
		{"guessed-project", "把同名项目的私聊收发移回项目", "私聊收发", fmt.Sprintf(`{"project_id":%q,"path":[]}`, other.ID), other.ID},
		{"unnamed-work", "把它移到飞书接入→连接配置", first.ID, path, "请提供名称或 ID"},
		{"unnamed-destination", first.ID + " 移到合适的分类", first.ID, path, "请指明"},
		{"guessed-parent", first.ID + " 移到连接配置", first.ID, path, "分类同名"},
		{"guessed-group-id", first.ID + " 移到连接配置", first.ID, fmt.Sprintf(`{"group_id":%q}`, minor.ID), "分类同名"},
		{"missing", first.ID + " 移到未创建的分类", first.ID, `{"path":["未创建的分类"]}`, "找不到"},
	} {
		got := run(tc.key, tc.text, tc.target, tc.body, selectedProject)
		if got.Action == nil || got.Action.Status != "rejected" || !strings.Contains(got.Reply, tc.hint) {
			t.Fatalf("%s: %+v", tc.key, got)
		}
	}
	var n int
	count := func(query string) int {
		t.Helper()
		if err := db.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("SELECT count(*) FROM work_group_memberships") != 0 {
		t.Fatal("an ambiguous move wrote a membership")
	}
	got := run("chosen", "把 "+first.ID+" 移到飞书接入→连接配置", first.ID, path, selectedProject)
	if got.Focus == nil || got.Focus.ID != first.ID || got.Action == nil || got.Action.Status != "completed" {
		t.Fatalf("chosen move: %+v", got)
	}
	var member, group string
	if err := db.QueryRow("SELECT work_id,group_id FROM work_group_memberships").Scan(&member, &group); err != nil || member != first.ID || group != minor.ID {
		t.Fatalf("wrong move: %s %s %v", member, group, err)
	}
	back := run("to-root", "这条移回项目", "", `{"path":[]}`, nil)
	if back.Action == nil || back.Action.Status != "completed" || !strings.Contains(back.Reply, "项目直属") || count("SELECT count(*) FROM work_group_memberships") != 0 {
		t.Fatalf("return to project: %+v", back)
	}
	for query, want := range map[string]int{
		"SELECT count(*) FROM work_items": 3, "SELECT count(*) FROM work_items WHERE revision=1": 3,
		"SELECT count(*) FROM runs": 1, "SELECT count(*) FROM schedules": 1,
		"SELECT count(*) FROM project_work_groups": 4,
	} {
		if count(query) != want {
			t.Fatalf("%s != %d", query, want)
		}
	}
	for _, query := range []string{"SELECT target FROM runs WHERE id='R_busy' AND status='running'", "SELECT target FROM schedules WHERE id='SC_wait' AND state='active'"} {
		var target string
		if err := db.QueryRow(query).Scan(&target); err != nil || target != first.ID {
			t.Fatalf("original execution changed: %v %s", err, target)
		}
	}
}
