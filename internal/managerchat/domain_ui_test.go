package managerchat_test

import (
	"context"
	"maps"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

func TestBrowserActionPreservesFiltersAndRejectsExternalNavigation(t *testing.T) {
	config := managerchat.Config{Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
		call := managerops.Input{Name: "ui.navigate", Path: map[string]string{"page": "work"}, Query: map[string]string{"operational": "queued"}}
		switch input.Message.Text {
		case "Open external site":
			call.Path["page"] = "https://provider.invalid"
		case "Open using a credential":
			call.Query["q"] = "password=fixture-private-value"
		case "Show queued and completed work":
			call.Query["status"] = "done"
		}
		return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &call}, nil
	})}
	_, service, router := openChat(t, filepath.Join(t.TempDir(), "browser.db"), config)
	runningChat(t, service)
	requested := sendTurn(t, router, "show-queued-work", "Show queued work")
	result := waitTurn(t, router, requested.ID, "answered")
	if result.Action == nil || result.Action.UI == nil || result.Action.UI.Kind != "navigate" ||
		result.Action.UI.Page != "work" || result.Action.UI.Query["operational"] != "queued" || result.Action.UI.Query["status"] != "open" {
		t.Fatalf("saved receipt omitted its browser filter: %+v", result.Action)
	}
	for _, example := range []struct{ id, message, status string }{
		{"external-page", "Open external site", "rejected"},
		{"private-query", "Open using a credential", "rejected"},
		{"conflicting-filters", "Show queued and completed work", "rejected"},
	} {
		requested := sendTurn(t, router, example.id, example.message)
		result := waitTurn(t, router, requested.ID, "answered")
		if result.Action == nil || result.Action.UI != nil || result.Action.Status != example.status {
			t.Fatalf("unsafe browser arguments received an actionable receipt: %+v", result.Action)
		}
	}
}

func TestBrowserNavigationSelectsOverviewAndExecutionViews(t *testing.T) {
	cases := []struct {
		message, page string
		query, want   map[string]string
	}{
		{"Assigned open reviews", "overview", map[string]string{"homeScope": "review", "homeDelivery": "open"}, map[string]string{"homeScope": "review", "homeDelivery": "open"}},
		{"Weekly focus on work overview", "overview", map[string]string{"homeWork": "queued", "homeFocusOffset": "3"}, map[string]string{"homeWork": "queued", "homeFocusOffset": "3"}},
		{"First weekly focus page", "overview", map[string]string{"homeFocusOffset": "0"}, map[string]string{"homeFocusOffset": "0"}},
		{"Runs in progress", "activity", map[string]string{"runs": "in-progress"}, map[string]string{"tab": "runs", "runs": "in-progress"}},
		{"Runs requiring reconciliation", "activity", map[string]string{"tab": "runs", "runs": "reconcile"}, map[string]string{"tab": "runs", "runs": "reconcile"}},
		{"Queued inputs", "activity", map[string]string{"tab": "pending"}, map[string]string{"tab": "pending"}},
		{"All unsettled inputs", "activity", map[string]string{"inputs": "all"}, map[string]string{"tab": "pending", "inputs": "all"}},
		{"Schedule input tab conflict", "activity", map[string]string{"tab": "diagnostics", "inputs": "all"}, nil},
		{"Run tab conflict", "activity", map[string]string{"tab": "pending", "runs": "reconcile"}, nil},
		{"Invalid run view", "activity", map[string]string{"runs": "finished"}, nil},
		{"Negative weekly focus offset", "overview", map[string]string{"homeFocusOffset": "-1"}, nil},
		{"Non-integer weekly focus offset", "overview", map[string]string{"homeFocusOffset": "3.0"}, nil},
		{"Unrepresentable weekly focus offset", "overview", map[string]string{"homeFocusOffset": "9007199254740992"}, nil},
	}
	config := managerchat.Config{Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
		for _, tc := range cases {
			if input.Message.Text == tc.message {
				return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{
					Name: "ui.navigate", Path: map[string]string{"page": tc.page}, Query: tc.query,
				}}, nil
			}
		}
		return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "Unexpected request"}, nil
	})}
	_, service, router := openChat(t, filepath.Join(t.TempDir(), "browser-filters.db"), config)
	runningChat(t, service)
	for index, tc := range cases {
		t.Run(tc.message, func(t *testing.T) {
			requested := sendTurn(t, router, "navigate-"+strconv.Itoa(index), tc.message)
			result := waitTurn(t, router, requested.ID, "answered")
			if tc.want == nil {
				if result.Action == nil || result.Action.Status != "rejected" || result.Action.UI != nil {
					t.Fatalf("invalid browser query received an actionable receipt: %+v", result.Action)
				}
				return
			}
			if result.Action == nil || result.Action.UI == nil || result.Action.UI.Kind != "navigate" ||
				result.Action.UI.Page != tc.page || !maps.Equal(result.Action.UI.Query, tc.want) {
				t.Fatalf("browser receipt lost the requested view: %+v", result.Action)
			}
		})
	}
}

func TestBrowserNavigationResolvesPlanForScopedMissionList(t *testing.T) {
	config := managerchat.Config{Reasoner: reasonerFunc(func(_ context.Context, _ managerchat.ReasoningInput) (managerchat.Decision, error) {
		return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{
			Name: "ui.navigate", Path: map[string]string{"page": "missions"}, Query: map[string]string{"plan_id": "Browser plan scope"},
		}}, nil
	})}
	_, service, router := openChat(t, filepath.Join(t.TempDir(), "browser-plan.db"), config)
	var plan struct{ ID string }
	chatRequest(t, router, "POST", "/plans", `{"title":"Browser plan scope","period_start":"2026-12-01","period_end":"2026-12-07"}`, 201, &plan)
	runningChat(t, service)
	requested := sendTurn(t, router, "show-linked-missions", "Open the goals related to Browser plan scope")
	result := waitTurn(t, router, requested.ID, "answered")
	if result.Action == nil || result.Action.UI == nil || result.Action.UI.Page != "missions" || result.Action.UI.Query["plan_id"] != plan.ID {
		t.Fatalf("saved browser receipt omitted the plan scope: %+v", result.Action)
	}
}
