package managerchat_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

func openReferenceChat(t *testing.T, call managerops.Input) http.Handler {
	t.Helper()
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "references.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(context.Context, managerchat.ReasoningInput) (managerchat.Decision, error) {
			return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &call}, nil
		}),
	})
	domain := chi.NewRouter()
	domain.Mount("/api/v1", router)
	chat.UseDomainHandler(domain)
	runningChat(t, chat)
	return router
}

func TestManagerEditsTheNamedPlanEntryWithinItsPlan(t *testing.T) {
	router := openReferenceChat(t, managerops.Input{
		Name: "update_plan_entry", Path: map[string]string{"id": "First Plan", "entryID": "LiCode"},
		Body: json.RawMessage(`{"status":"committed"}`),
	})
	var first, second struct{ ID string }
	chatRequest(t, router, "POST", "/plans", `{"title":"First Plan","period_start":"2026-12-01","period_end":"2026-12-07"}`, 201, &first)
	chatRequest(t, router, "POST", "/plans", `{"title":"Second Plan","period_start":"2026-12-08","period_end":"2026-12-14"}`, 201, &second)
	firstEntries, secondEntries := "/plans/"+first.ID+"/entries", "/plans/"+second.ID+"/entries"
	var chosen, other struct{ ID, Status string }
	chatRequest(t, router, "POST", firstEntries, `{"title":"LiCode","status":"candidate"}`, 201, &chosen)
	chatRequest(t, router, "POST", secondEntries, `{"title":"LiCode","status":"candidate"}`, 201, &other)
	chatRequest(t, router, "PATCH", "/plans/"+first.ID, `{"expected_revision":1,"summary_md":"Updated plan scope"}`, 200, nil)

	receipt := sendTurn(t, router, "commit-plan-entry", "将第一期计划 First Plan 的 LiCode 条目列为承诺事项")
	result := waitTurn(t, router, receipt.ID, "answered")
	chatRequest(t, router, "GET", firstEntries+"/"+chosen.ID, "", 200, &chosen)
	chatRequest(t, router, "GET", secondEntries+"/"+other.ID, "", 200, &other)
	if chosen.Status != "committed" || other.Status != "candidate" {
		t.Fatalf("the scoped entry was not updated independently of its plan and the second entry: %s / %s, reply %q", chosen.Status, other.Status, result.Reply)
	}
}

func TestManagerCanScheduleANamedManagerTarget(t *testing.T) {
	router := openReferenceChat(t, managerops.Input{
		Name: "create_schedule", Body: json.RawMessage(`{"target_kind":"manager","target":"triage","role":"manager","prompt":"Report queue health","after":"24h","timezone":"UTC"}`),
	})
	receipt := sendTurn(t, router, "schedule-manager", "请安排 triage Manager 明天汇报队列状态")
	result := waitTurn(t, router, receipt.ID, "answered")
	var saved struct {
		Items []struct {
			TargetKind string `json:"target_kind"`
			Target     string `json:"target"`
			State      string `json:"state"`
		}
	}
	chatRequest(t, router, "GET", "/schedules?target_kind=manager&target=triage", "", 200, &saved)
	if len(saved.Items) != 1 || saved.Items[0].TargetKind != "manager" || saved.Items[0].Target != "triage" || saved.Items[0].State != "active" {
		t.Fatalf("named Manager was treated as a required existing record: %+v, reply %q", saved, result.Reply)
	}
}

func TestManagerBulkEditsResolveEachNamedArtifact(t *testing.T) {
	for _, scenario := range []struct{ name, body string }{
		{"array", `[{"id":"Alpha Review","hidden":true},{"id":"Beta Review","hidden":true}]`},
		{"object", `{"items":[{"id":"Alpha Review","hidden":true},{"id":"Beta Review","hidden":true}]}`},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			router := openReferenceChat(t, managerops.Input{Name: "batch_update_artifacts", Body: json.RawMessage(scenario.body)})
			var alpha, beta struct {
				ID     string
				Hidden bool
			}
			chatRequest(t, router, "POST", "/artifacts", `{"title":"Alpha Review","uri":"https://example.invalid/alpha"}`, 201, &alpha)
			chatRequest(t, router, "POST", "/artifacts", `{"title":"Beta Review","uri":"https://example.invalid/beta"}`, 201, &beta)
			receipt := sendTurn(t, router, "hide-reviews", "隐藏 Alpha Review 和 Beta Review 产物")
			result := waitTurn(t, router, receipt.ID, "answered")
			chatRequest(t, router, "GET", "/artifacts/"+alpha.ID, "", 200, &alpha)
			chatRequest(t, router, "GET", "/artifacts/"+beta.ID, "", 200, &beta)
			if !alpha.Hidden || !beta.Hidden {
				t.Fatalf("batch failed to apply to both named artifacts: %+v / %+v, reply %q", alpha, beta, result.Reply)
			}
		})
	}
}

func TestManagerRecordsVerificationForEachNamedTarget(t *testing.T) {
	router := openReferenceChat(t, managerops.Input{Name: "create_verification", Body: json.RawMessage(
		`{"kind":"test","verdict":"passed","summary":"The release checks passed.","target_refs":["Alpha Review","Release Work"]}`)})
	var artifact, work struct{ ID string }
	chatRequest(t, router, "POST", "/artifacts", `{"title":"Alpha Review","uri":"https://example.invalid/alpha"}`, 201, &artifact)
	chatRequest(t, router, "POST", "/work", `{"title":"Release Work"}`, 201, &work)
	receipt := sendTurn(t, router, "verify-both-targets", "给 Alpha Review 和 Release Work 记录发布测试通过")
	result := waitTurn(t, router, receipt.ID, "answered")
	var saved struct {
		Items []struct {
			TargetRefs []string `json:"target_refs"`
		}
	}
	chatRequest(t, router, "GET", "/verifications", "", 200, &saved)
	if len(saved.Items) != 1 || !slices.Contains(saved.Items[0].TargetRefs, artifact.ID) || !slices.Contains(saved.Items[0].TargetRefs, work.ID) {
		t.Fatalf("verification did not resolve both named targets: %+v, reply %q", saved, result.Reply)
	}
}

func TestManagerArtifactReferenceDoesNotChooseBetweenRepositories(t *testing.T) {
	router := openReferenceChat(t, managerops.Input{Name: "get_artifact", Path: map[string]string{"id": "!645"}})
	for _, uri := range []string{
		"https://gitlab.example.test/team/a/-/merge_requests/645",
		"https://gitlab.example.test/team/b/-/merge_requests/645",
		"https://gitlab.example.test/team/a/-/merge_requests/1645",
	} {
		chatRequest(t, router, "POST", "/artifacts", `{"uri":"`+uri+`","title":"!645"}`, 201, nil)
	}
	turn := sendTurn(t, router, "lookup-iid", "GitLab !645 到哪一步了？我不确定是哪个仓库。")
	answered := waitTurn(t, router, turn.ID, "answered")
	if answered.Action == nil || len(answered.Action.Refs) != 2 || !strings.Contains(answered.Reply, "team/a/-/merge_requests/645") ||
		!strings.Contains(answered.Reply, "team/b/-/merge_requests/645") || strings.Contains(answered.Reply, "1645") {
		t.Fatalf("ambiguous MR reference did not identify both candidate repositories: %+v", answered)
	}
}
