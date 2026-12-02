package managerchat_test

import (
	"context"
	"path/filepath"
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
