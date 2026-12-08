package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestWebDispatchResolvesProjectManagerAndKeepsMissionTargets(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	_, chat, router := openChat(t, filepath.Join(root, "chat.db"), managerchat.Config{GlobalACP: true, LoadFacts: managerchat.LoadFacts})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	project := actionJSON(t, router, "POST", "/missions", `{"kind":"project","title":"Samples"}`, "", 201)["id"].(string)
	goal := actionJSON(t, router, "POST", "/missions", `{"kind":"goal","title":"Sample quality"}`, "", 201)["id"].(string)
	const request = "Advance eligible deliveries in Samples. Select the work yourself, verify read-only, and record evidence only in PMC."
	const scoped = "Inspect the sample quality goal."
	other := actionJSON(t, router, "POST", "/missions", `{"kind":"project","title":"Elsewhere"}`, "", 201)["id"].(string)
	cases := []struct{ message, role, target, project, selected, status string }{
		{request, "manager", project, project, "", "completed"},
		{"Check the goal within Samples.", "manager", goal, project, "", "rejected"},
		{scoped, "manager", goal, "", "", "completed"},
		{"Inspect only the selected project.", "manager", project, project, other, "rejected"},
		{"Use a Worker for the check.", "worker", project, project, "", "rejected"},
	}
	decisions := map[string]any{}
	for _, tc := range cases {
		body := map[string]string{"role": tc.role, "target_kind": "mission", "target": tc.target, "prompt": tc.message}
		if tc.project != "" {
			body["project_id"] = tc.project
		}
		args, err := json.Marshal(map[string]any{"body": body})
		if err != nil {
			t.Fatal(err)
		}
		decisions[tc.message] = map[string]string{"kind": "domain_action", "operation_name": "create_run", "operation_args": string(args), "reply": "Review the accepted run."}
	}
	script, err := json.Marshal(decisions)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACP_TEST_DECISIONS", string(script))
	runningChat(t, chat)
	for i, tc := range cases {
		in, err := json.Marshal(managerchat.Request{RequestID: fmt.Sprintf("scope-%d", i), Text: tc.message, ProjectID: tc.selected})
		if err != nil {
			t.Fatal(err)
		}
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", string(in), 202, &turn)
		done := waitTurn(t, router, turn.ID, "answered")
		if done.Action == nil || done.Action.Status != tc.status {
			t.Fatalf("%s: expected %s, got %s", tc.message, tc.status, done.Reply)
		}
	}
	var runs struct{ Items []execution.Run }
	chatRequest(t, router, "GET", "/runs", "", 200, &runs)
	if len(runs.Items) != 2 {
		t.Fatalf("expected two accepted runs, got %v", runs.Items)
	}
	for _, run := range runs.Items {
		switch run.Prompt {
		case request:
			if run.Role != "manager" || run.TargetKind != "manager" || run.Target != "default" || run.ProjectID != project {
				t.Fatalf("wrong project Manager dispatch: %+v", run)
			}
		case scoped:
			if run.Role != "manager" || run.TargetKind != "mission" || run.Target != goal || run.ProjectID != "" {
				t.Fatalf("wrong mission dispatch: %+v", run)
			}
		default:
			t.Fatalf("unexpected dispatch: %+v", run)
		}
	}
}
