package cli

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

func TestCLICommandsCoverManagerOperations(t *testing.T) {
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	key := func(method, path string) string {
		return method + " " + placeholder.ReplaceAllString(path, "{}")
	}
	covered := make(map[string]bool)
	for _, group := range commands {
		for _, command := range group {
			if command.path != "" {
				covered[key(command.method, command.path)] = true
			}
			if command.bulk != "" {
				covered[key(http.MethodPost, command.bulk)] = true
			}
		}
	}
	for _, op := range managerops.Catalog() {
		if !covered[key(op.Method, op.Route)] {
			t.Errorf("Manager operation %q lacks a CLI command for %s %s", op.Name, op.Method, op.Route)
		}
	}
}
