package managerchat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestManagerCreatesAProjectWithoutDispatchingExecution(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	installDSHConversationFixture(t)
	setDSHProjectDecision(t, `{"kind":"create_project","reply":"我会处理。","title":"LiCode"}`)
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: managerchat.NewNativeReasoner(nil), ResolveFocus: managerchat.ResolveFocus,
		LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction,
	})
	runningChat(t, chat)
	sent := sendTurn(t, router, "create-licode", "创建一个 LiCode 项目吧")
	result := waitTurn(t, router, sent.ID, "answered")
	if result.Decision != "create_project" || result.Disposition != "project_created" || result.Reply != "已创建项目「LiCode」。" ||
		result.Focus == nil || result.Focus.Kind != "project" || result.WorkID != "" || result.RunID != "" {
		t.Fatalf("project request returned an unexpected receipt: %+v", result)
	}
	var project struct{ ID, Kind, Title, Status string }
	chatRequest(t, router, "GET", "/missions/"+result.Focus.ID, "", 200, &project)
	if project.ID == "" || project.Kind != "project" || project.Title != "LiCode" || project.Status != "open" {
		t.Fatalf("the receipt did not link the saved project: %+v", project)
	}
	var history page
	chatRequest(t, router, "GET", "/manager/chat?include_facts=true", "", 200, &history)
	if history.CurrentFocus == nil || *history.CurrentFocus != *result.Focus || !strings.Contains(string(history.Facts), "LiCode") {
		t.Fatalf("a subsequent chat turn would lose the project's context: %+v", history)
	}
	assertNoManagerExecution(t, router)
}

func TestManagerReplaysProjectReceiptAndReusesTheNamedProjectAcrossIndependentTurns(t *testing.T) {
	installDSHConversationFixture(t)
	setDSHProjectDecision(t, `{"kind":"create_project","reply":"我会处理。","title":"LiCode"}`)
	path := filepath.Join(t.TempDir(), "pmc.db")
	config := managerchat.Config{Reasoner: managerchat.NewNativeReasoner(nil), ResolveFocus: managerchat.ResolveFocus,
		LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction}
	db, chat, router := openChat(t, path, config)
	stop := runningChat(t, chat)
	sent := sendTurn(t, router, "create-licode", "创建一个 LiCode 项目吧")
	created := waitTurn(t, router, sent.ID, "answered")
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, chat, router = openChat(t, path, config)
	runningChat(t, chat)
	replay := sendTurn(t, router, "create-licode", "创建一个 LiCode 项目吧")
	if created.ProjectID == "" || replay.ID != created.ID || replay.ProjectID != created.ProjectID ||
		replay.ProjectTitle != "LiCode" || replay.Disposition != "project_created" {
		t.Fatalf("restart changed the original project receipt: original=%+v replay=%+v", created, replay)
	}
	setDSHProjectDecision(t, `{"kind":"create_project","reply":"我会处理。","title":"licode"}`)
	var repeat managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages",
		`{"request_id":"another-request","text":"在 PMC 新建 licode 项目","independent":true,"cwd":"/execution-only"}`, 202, &repeat)
	resolved := waitTurn(t, router, repeat.ID, "answered")
	if resolved.ID == created.ID || resolved.ProjectID != created.ProjectID || resolved.ProjectTitle != "LiCode" ||
		resolved.Disposition != "project_exists" || resolved.Reply != "项目「LiCode」已存在。" {
		t.Fatalf("an independent request for the same project duplicated or lost the record: %+v", resolved)
	}
	var projects struct{ Items []struct{ ID string } }
	chatRequest(t, router, "GET", "/missions?kind=project", "", 200, &projects)
	if len(projects.Items) != 1 || projects.Items[0].ID != created.ProjectID {
		t.Fatalf("unexpected projects after repeating the request: %+v", projects)
	}
	assertNoManagerExecution(t, router)
}

func TestManagerClarifiesWhenExistingProjectsHaveTheSameName(t *testing.T) {
	installDSHConversationFixture(t)
	setDSHProjectDecision(t, `{"kind":"create_project","reply":"我会处理。","title":"LiCode"}`)
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: managerchat.NewNativeReasoner(nil), ApplyAction: managerchat.ApplyAction,
	})
	chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"LiCode"}`, 201, nil)
	chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"licode"}`, 201, nil)
	runningChat(t, chat)
	receipt := sendTurn(t, router, "ambiguous-project", "创建一个 LiCode 项目吧")
	result := waitTurn(t, router, receipt.ID, "answered")
	if result.Decision != managerchat.ClarifyDecision || result.ProjectID != "" || result.Focus != nil || !strings.Contains(result.Reply, "多个同名项目") {
		t.Fatalf("ambiguous name was linked or silently accepted: %+v", result)
	}
	var projects struct{ Items []json.RawMessage }
	chatRequest(t, router, "GET", "/missions?kind=project", "", 200, &projects)
	if len(projects.Items) != 2 {
		t.Fatalf("ambiguous name changed the project list: %s", projects.Items)
	}
	assertNoManagerExecution(t, router)
}

func TestManagerProjectScopeDoesNotAdoptAnEarlierWorkAssignment(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	installDSHConversationFixture(t)
	setDSHProjectDecision(t, `{"kind":"create_work","reply":"我会处理。","title":"排查发布故障","instruction":"排查发布故障并报告原因。"}`)
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: managerchat.NewNativeReasoner(nil), ResolveFocus: managerchat.ResolveFocus,
		LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction,
	})
	runningChat(t, chat)
	assignment := sendTurn(t, router, "delegate", "帮我排查另一个项目的发布故障")
	work := waitTurn(t, router, assignment.ID, "dispatched")
	setDSHProjectDecision(t, `{"kind":"create_project","reply":"我会处理。","title":"LiCode"}`)
	created := sendTurn(t, router, "create-licode", "创建一个 LiCode 项目吧")
	project := waitTurn(t, router, created.ID, "answered")
	setDSHProjectDecision(t, fmt.Sprintf(`{"kind":"continue_work","reply":"会继续处理。","work_id":%q}`, work.WorkID))
	continued := sendTurn(t, router, "continue-project", "继续处理这个项目")
	clarified := waitTurn(t, router, continued.ID, "answered")
	if clarified.Decision != managerchat.ClarifyDecision || clarified.WorkID != "" || clarified.RunID != "" {
		t.Fatalf("project follow-up picked an earlier unrelated Work: %+v", clarified)
	}
	var history page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	if history.CurrentFocus == nil || history.CurrentFocus.ID != project.ProjectID || history.CurrentWorkID != "" || history.CurrentRunID != "" {
		t.Fatalf("the older Work remained the current execution target: %+v", history)
	}
	explicit := sendTurn(t, router, "continue-work", "继续这个工作 "+work.WorkID)
	result := waitTurn(t, router, explicit.ID, "answered")
	if result.Decision != managerchat.ContinueWorkDecision || result.WorkID != work.WorkID || result.Disposition != "already_arranged" {
		t.Fatalf("explicitly referring to the saved Work lost it: %+v", result)
	}
}

func TestManagerProjectAndReceiptAreSavedTogetherOnRetry(t *testing.T) {
	installDSHConversationFixture(t)
	setDSHProjectDecision(t, `{"kind":"create_project","reply":"我会处理。","title":"LiCode"}`)
	var failedOnce atomic.Bool
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: managerchat.NewNativeReasoner(nil),
		ApplyAction: func(ctx context.Context, tx *sql.Tx, input managerchat.ReasoningInput, decision managerchat.Decision) (managerchat.Links, error) {
			links, err := managerchat.ApplyAction(ctx, tx, input, decision)
			if err == nil && failedOnce.CompareAndSwap(false, true) {
				return managerchat.Links{}, errors.New("simulated failure before saving the project receipt")
			}
			return links, err
		},
	})
	runningChat(t, chat)
	sent := sendTurn(t, router, "create-licode", "创建一个 LiCode 项目吧")
	failed := waitTurn(t, router, sent.ID, "failed")
	if failed.ProjectID != "" || failed.Focus != nil || failed.Reply != "" {
		t.Fatalf("failed turn showed a saved project: %+v", failed)
	}
	var projects struct{ Items []struct{ ID string } }
	chatRequest(t, router, "GET", "/missions?kind=project", "", 200, &projects)
	if len(projects.Items) != 0 {
		t.Fatalf("project escaped the failed receipt transaction: %+v", projects)
	}
	chatRequest(t, router, "POST", "/manager/chat/messages/"+sent.ID+"/retry", "", 202, nil)
	result := waitTurn(t, router, sent.ID, "answered")
	chatRequest(t, router, "GET", "/missions?kind=project", "", 200, &projects)
	if result.Disposition != "project_created" || len(projects.Items) != 1 || projects.Items[0].ID != result.ProjectID {
		t.Fatalf("retry did not produce one committed project and receipt: %+v %+v", result, projects)
	}
}

func setDSHProjectDecision(t *testing.T, decision string) {
	t.Helper()
	encoded, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_TEST_MANAGER_DECISION", string(encoded))
}

func assertNoManagerExecution(t *testing.T, router http.Handler) {
	t.Helper()
	for _, endpoint := range []string{"/work", "/runs", "/sessions"} {
		var result struct{ Items []json.RawMessage }
		chatRequest(t, router, "GET", endpoint, "", 200, &result)
		if len(result.Items) != 0 {
			t.Errorf("project creation left records at %s: %s", endpoint, result.Items)
		}
	}
}
