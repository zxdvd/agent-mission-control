package execution_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestRunReconciliationFilterPrecedesPagination(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	execution.Register(r, db)
	old := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"review-me","prompt":"Original stopped Run"}`, "", 202)["id"].(string)
	unknown := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"unconfirmed","prompt":"Missing runtime evidence"}`, "", 202)["id"].(string)
	if _, err := db.ExecContext(context.Background(), `UPDATE runs SET status='cancelled', needs_review=1 WHERE id=?`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `UPDATE runs SET status='unknown' WHERE id=?`, unknown); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 29; i++ {
		run := request(t, r, "POST", "/runs", fmt.Sprintf(`{"target_kind":"manager","target":"ordinary-%d","prompt":"Cancelled before launch"}`, i), "", 202)
		request(t, r, "POST", "/runs/"+run["id"].(string)+"/cancel", "", "", 200)
	}
	const path = "/runs?reconcile=true&limit=1"
	first := request(t, r, http.MethodGet, path, "", "", 200)
	if data := first["items"].([]any); len(data) != 1 || data[0].(map[string]any)["id"] != unknown || first["next_cursor"] == "" {
		t.Fatalf("unknown run missing from diagnostic page: %v", first)
	}
	second := request(t, r, http.MethodGet, path+"&cursor="+first["next_cursor"].(string), "", "", 200)
	if data := second["items"].([]any); len(data) != 1 || data[0].(map[string]any)["id"] != old || second["next_cursor"] != "" {
		t.Fatalf("older pending reconciliation hidden by unrelated cancellations: %v", second)
	}
}

func TestQueueStatusDistinguishesRuntimeCapacityAndReconciliation(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_MANAGER_SLOTS", "1")
	t.Setenv("PMC_HC_BIN", filepath.Join(t.TempDir(), "unavailable"))
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), execution.Migration, execution.ConcurrencyMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	execution.Register(r, db)
	queued := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"candidate","prompt":"Keep this work pending"}`, "", 202)["id"].(string)
	assertWait := func(wanted string) {
		t.Helper()
		got := request(t, r, "GET", "/runs/"+queued, "", "", 200)["waiting"]
		if got == nil || got.(map[string]any)["code"] != wanted {
			t.Fatalf("run should report %s: %v", wanted, got)
		}
		items := request(t, r, "GET", "/pending?target=candidate", "", "", 200)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected one pending request: %v", items)
		}
		status := items[0].(map[string]any)["waiting"]
		if status == nil || status.(map[string]any)["code"] != wanted {
			t.Fatalf("pending request should report %s: %v", wanted, status)
		}
	}
	assertWait("runtime_unavailable")

	// Availability for queue diagnostics only checks whether the programs
	// exist. No runtime worker is started in this test.
	executable := filepath.Join(t.TempDir(), "runtime")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_HC_BIN", executable)
	t.Setenv("PMC_DSH_BIN", executable)
	t.Setenv("PMC_CLI_BIN", executable)
	other := request(t, r, "POST", "/runs", `{"target_kind":"manager","target":"another","prompt":"Occupy the one manager slot"}`, "", 202)["id"].(string)
	if _, err := db.ExecContext(context.Background(), "UPDATE runs SET status='running',slot='manager' WHERE id=?", other); err != nil {
		t.Fatal(err)
	}
	assertWait("capacity")

	if _, err := db.ExecContext(context.Background(), "UPDATE runs SET scope='manager:candidate',status='unknown',needs_review=1 WHERE id=?", other); err != nil {
		t.Fatal(err)
	}
	assertWait("reconcile")
}
