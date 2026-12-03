package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/observer"
)

func TestManagerOperationsCoverWorkspaceRoutes(t *testing.T) {
	const prefix = "/api/v1"
	handler := router(nil, false, &feishu.Bridge{}, integrationPreferences{
		scm: &observer.Preferences{}, feishu: &feishu.Preferences{},
	}, &managerchat.Service{})
	registered := make(map[string]bool)
	if err := chi.Walk(handler.(chi.Routes), func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if route, ok := strings.CutPrefix(path, prefix); ok {
			registered[method+" "+route] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, op := range managerops.Catalog() {
		key := op.Method + " " + op.Route
		if !registered[key] {
			t.Errorf("%s does not match an available workspace route: %s", op.Name, key)
		}
		delete(registered, key)
	}
	// The conversation transport drives the Manager itself. The execution
	// checkpoint accepts worker-owned credentials and is not a Web operation.
	for _, route := range []string{
		"GET /manager/chat", "GET /manager/chat/unread", "POST /manager/chat/unread/{id}/read",
		"POST /manager/chat/messages", "GET /manager/chat/messages/{id}", "POST /manager/chat/messages/{id}/retry",
		"POST /manager/chat/attentions/{id}/advice", "POST /checkpoint",
	} {
		delete(registered, route)
	}
	for key := range registered {
		t.Errorf("new workspace route needs a Manager operation or an explicit transport exception: %s", key)
	}
}
