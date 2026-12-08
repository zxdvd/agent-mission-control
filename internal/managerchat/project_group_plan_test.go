package managerchat_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

func TestGlobalManagerCorrectsAProjectGroupPlanWithoutDelegating(t *testing.T) {
	const initial = "在性能与规模化里记下目标和计划，等待 10 万条 staging 就绪后做浏览器回归，另在隔离 PostgreSQL 验证规模。"
	const correction = "只有 5000 条的 staging"
	const question = "现在性能与规模化的目标、证据和下一步是什么？"
	const goal = "验证 10 万 Issue 的性能与规模化"
	const stagingStep = "现有 5,000 条 staging 浏览器回归"
	const isolationStep = "隔离 PostgreSQL 的 10 万条定向验证"
	const result = "工作台目录返回 304，空闲时无请求"
	const scope = "现有 staging 的工作台目录和空闲行为"
	type row struct {
		ID, Title, Status, Summary string
		Revision                   int
	}
	type step struct {
		WorkID string `json:"work_id"`
		Action string `json:"action"`
		Owner  string `json:"owner,omitempty"`
	}
	type evidence struct {
		WorkID   string `json:"work_id"`
		UpdateID string `json:"update_id"`
		Scope    string `json:"scope"`
		Summary  string `json:"summary,omitempty"`
	}
	type plan struct {
		Revision int
		Goal     string
		Steps    []step
		Evidence []evidence
	}
	type arguments struct {
		Path map[string]string `json:"path"`
		Body map[string]any    `json:"body,omitempty"`
	}

	root := t.TempDir()
	database := filepath.Join(root, "chat.db")
	wire := filepath.Join(root, "wire")
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", t.TempDir())
	t.Setenv("ACP_TEST_LOG", wire)
	open := func() (*sql.DB, *managerchat.Service, http.Handler) {
		t.Helper()
		db, chat, router := openChat(t, database, managerchat.Config{
			GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts,
		}, mission.ProjectWorkGroupsMigration, feishu.Migration, feishu.DigestMigration,
			feishu.PrivateChatMigration, feishu.DigestSourcesMigration, feishu.WorkQuestionDigestMigration, feishu.OriginReplyMigration,
			mission.GroupPlanMigration, feishu.GroupPlanDigestMigration)
		chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
		return db, chat, router
	}
	db, chat, router := open()
	if _, err := db.Exec(`INSERT INTO feishu_bindings(id,app_id,chat_id,chat_type,label,profile,cwd,created_at,updated_at,digest_since)
		VALUES('synthetic-digest','local','group','group','Group digest','codex',?,'','','enabled')`, root); err != nil {
		t.Fatal(err)
	}
	var project, group, staging, isolation, original row
	chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"Synthetic issue tracker"}`, 201, &project)
	groups := "/missions/" + project.ID + "/work-groups"
	chatRequest(t, router, "POST", groups, `{"title":"性能与规模化"}`, 201, &group)
	chatRequest(t, router, "POST", "/work", fmt.Sprintf(`{"title":"浏览器回归","mission_id":%q}`, project.ID), 201, &staging)
	chatRequest(t, router, "POST", "/work", fmt.Sprintf(`{"title":"隔离规模验证","mission_id":%q}`, project.ID), 201, &isolation)
	for _, work := range []row{staging, isolation} {
		chatRequest(t, router, "PATCH", "/work/"+work.ID+"/group", fmt.Sprintf(`{"group_id":%q}`, group.ID), 200, nil)
	}
	chatRequest(t, router, "POST", "/updates", fmt.Sprintf(`{"kind":"evidence","target_type":"work","target_id":%q,"summary":%q}`, staging.ID, result), 201, &original)

	path := map[string]string{"id": project.ID, "groupID": group.ID}
	proof := evidence{WorkID: staging.ID, UpdateID: original.ID, Scope: scope}
	marshal := func(v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	operation := func(name string, body map[string]any) map[string]string {
		target := path
		if name == "get_group_plan" {
			target = map[string]string{"id": project.ID, "groupID": "性能与规模化"}
		}
		return map[string]string{"kind": "domain_action", "reply": "Review the group plan", "operation_name": name,
			"operation_args": marshal(arguments{Path: target, Body: body})}
	}
	save := func(revision int, steps ...step) map[string]string {
		return operation("save_group_plan", map[string]any{"expected_revision": revision, "goal": goal, "steps": steps, "evidence": []evidence{proof}})
	}
	corrected := []step{{WorkID: staging.ID, Action: stagingStep, Owner: "Test lead"}, {WorkID: isolation.ID, Action: isolationStep}}
	t.Setenv("ACP_TEST_DECISIONS", marshal(map[string]map[string]string{
		initial:    save(0, step{WorkID: staging.ID, Action: "等待 10 万条 staging 就绪"}, corrected[1]),
		correction: save(1, corrected...),
		question:   operation("get_group_plan", nil),
	}))

	turn := func(key, message, op string, focus *managerchat.Reference) managerchat.Turn {
		t.Helper()
		var receipt managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", marshal(managerchat.Request{RequestID: key, Text: message, Focus: focus}), 202, &receipt)
		got := waitTurn(t, router, receipt.ID, "answered")
		if got.Action == nil || got.Action.Name != op || got.Action.Status != "completed" || got.RunID != "" {
			t.Fatalf("%s did not complete as a plan operation: %+v", message, got)
		}
		return got
	}
	stop := runningChat(t, chat)
	turn("initial-plan", initial, "save_group_plan", &managerchat.Reference{Kind: "project", ID: project.ID})
	turn("correct-plan", correction, "save_group_plan", nil)
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen the durable workspace and use a different physical directory so
	// the following question starts a new native ACP session.
	t.Setenv("PMC_MANAGER_CWD", t.TempDir())
	db, chat, router = open()
	runningChat(t, chat)
	answer := turn("read-corrected-plan", question, "get_group_plan", nil)
	for _, want := range []string{goal, stagingStep, isolationStep, "Test lead", scope, result} {
		if !strings.Contains(answer.Reply, want) {
			t.Fatalf("fresh Manager answer omitted %q: %s", want, answer.Reply)
		}
	}
	if strings.Contains(answer.Reply, "等待 10 万条 staging") {
		t.Fatalf("answer kept the obsolete staging assumption: %s", answer.Reply)
	}
	var saved plan
	chatRequest(t, router, "GET", groups+"/"+group.ID+"/plan", "", 200, &saved)
	proof.Summary = result
	if saved.Revision != 2 || saved.Goal != goal || len(saved.Steps) != 2 || saved.Steps[0] != corrected[0] || saved.Steps[1] != corrected[1] ||
		len(saved.Evidence) != 1 || saved.Evidence[0] != proof {
		t.Fatalf("saved plan lost scope, owner, or source: %+v", saved)
	}
	for _, work := range []row{staging, isolation} {
		var current row
		chatRequest(t, router, "GET", "/work/"+work.ID, "", 200, &current)
		if current != work || current.Status != "open" {
			t.Fatalf("plan edit changed the original Work: before %+v, after %+v", work, current)
		}
	}
	var oldEvidence row
	chatRequest(t, router, "GET", "/updates/"+original.ID, "", 200, &oldEvidence)
	if oldEvidence != original {
		t.Fatalf("plan edit changed the original evidence: before %+v, after %+v", original, oldEvidence)
	}
	for _, route := range []string{"/runs", "/pending?state=all"} {
		var listed struct{ Items []json.RawMessage }
		chatRequest(t, router, "GET", route, "", 200, &listed)
		if len(listed.Items) != 0 {
			t.Fatalf("changing or reading the plan created execution state on %s: %+v", route, listed.Items)
		}
	}
	var outbox, digest int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM feishu_outbox), (SELECT count(*) FROM feishu_digest_pending)`).Scan(&outbox, &digest); err != nil {
		t.Fatal(err)
	}
	if outbox != 0 || digest != 0 {
		t.Fatalf("plan changes created outbound notifications: outbox %d, digest %d", outbox, digest)
	}
	log, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(log), `"session/new"`) != 2 || strings.Count(string(log), correction) != 1 {
		t.Fatal("fresh question did not use a new native session without replay")
	}
	seen := map[string]plan{}
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		var call struct {
			Method string
			Params struct{ Prompt []struct{ Text string } }
		}
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		if call.Method != "session/prompt" {
			continue
		}
		var input struct {
			Message managerchat.Request
			Facts   struct {
				GroupSample struct {
					Groups []struct {
						ID   string
						Plan plan
					}
				} `json:"project_group_sample"`
			}
		}
		if err := json.Unmarshal([]byte(call.Params.Prompt[0].Text), &input); err != nil {
			t.Fatal(err)
		}
		for _, category := range input.Facts.GroupSample.Groups {
			if category.ID == group.ID {
				seen[input.Message.Text] = category.Plan
			}
		}
	}
	if seen[correction].Revision != 1 || seen[question].Revision != 2 || seen[question].Goal != goal {
		t.Fatalf("Manager did not receive the saved plan for the selected project: before correction %+v, after %+v", seen[correction], seen[question])
	}
}
