package execution_test

import (
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestScheduleRetriesReturnTheOriginalReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	beforeReceipts, err := platform.Open(path, execution.Migration)
	if err != nil {
		t.Fatal(err)
	}
	if err := beforeReceipts.Close(); err != nil {
		t.Fatal(err)
	}
	open := func() (http.Handler, func() error) {
		t.Helper()
		db, err := platform.Open(path, execution.Migration, execution.ScheduleReceiptsMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
		if err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		execution.Register(router, db)
		return router, db.Close
	}
	router, closeDB := open()
	original := `{"prompt":"Review delivery","every":"30m","target_kind":"manager","request_id":"create-sweep"}`
	created := request(t, router, "POST", "/schedules", original, "", 201)
	id := created["id"].(string)
	changed := `{"prompt":"Review new delivery","revision":1,"request_id":"edit-sweep"}`
	edited := request(t, router, "PATCH", "/schedules/"+id, changed, "", 200)
	if err := closeDB(); err != nil {
		t.Fatal(err)
	}
	router, closeDB = open()
	t.Cleanup(func() { _ = closeDB() })
	if got := request(t, router, "POST", "/schedules", original, "", 201); !reflect.DeepEqual(got, created) {
		t.Fatalf("create retry should return its original response: %v vs %v", got, created)
	}
	if got := request(t, router, "PATCH", "/schedules/"+id, changed, "", 200); !reflect.DeepEqual(got, edited) {
		t.Fatalf("edit retry should return its original response: %v vs %v", got, edited)
	}
	request(t, router, "POST", "/schedules", `{"prompt":"Different schedule","every":"45m","request_id":"create-sweep"}`, "", 409)
	request(t, router, "POST", "/schedules", `{"prompt":"Different schedule","every":"45m","request_id":"edit-sweep"}`, "", 409)
	items := request(t, router, "GET", "/schedules", "", "", 200)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["prompt"] != "Review new delivery" {
		t.Fatalf("retries or conflicts changed schedule state: %v", items)
	}
}

func TestReschedulingACompletedScheduleValidatesItsDispatch(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), workFixtureMigration, execution.Migration, execution.ScheduleReceiptsMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	router := chi.NewRouter()
	execution.Register(router, db)
	created := request(t, router, "POST", "/schedules", `{"prompt":"One-time sweep","target_kind":"manager","at":"2020-01-01T00:00:00Z"}`, "", 201)
	path := "/schedules/" + created["id"].(string)
	stop := startWorker(t, db)
	waitFor(t, func() bool { return request(t, router, "GET", path, "", "", 200)["state"] == "completed" })
	stop()
	request(t, router, "PATCH", path, `{"after":"2h","role":"invalid"}`, "", 400)
	if got := request(t, router, "GET", path, "", "", 200); got["state"] != "completed" || got["role"] != "manager" {
		t.Fatalf("an invalid edit should leave the completed schedule alone: %v", got)
	}
	if got := request(t, router, "PATCH", path, `{"after":"2h"}`, "", 200); got["state"] != "active" || got["next_due_at"] == nil {
		t.Fatalf("valid new timing should reactivate a completed schedule: %v", got)
	}
}
