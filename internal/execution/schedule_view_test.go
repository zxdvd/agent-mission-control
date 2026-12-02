package execution_test

import (
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestScheduleReadSeparatesBlockedTargetQueuedDispatchAndActualStart(t *testing.T) {
	db, err := platform.Open(":memory:", workFixtureMigration, execution.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := chi.NewRouter()
	execution.Register(app, db)
	fixture(t, db, `INSERT INTO work_items (id,status) VALUES ('W_target','paused')`)
	fixture(t, db, `INSERT INTO schedules (id,role,target_kind,target,timing_kind,timing_spec,timezone,state,next_due_at,last_dispatch_at,created_at,updated_at)
		VALUES ('S_check','worker','work','W_target','every','2h','UTC','active',?,?,?,?)`, pageTestTime, pageTestTime, pageTestTime, pageTestTime)
	fixture(t, db, `INSERT INTO events (id,source_key,kind,observed_at) VALUES ('E_due','fixture-due','schedule.due',?)`, pageTestTime)
	fixture(t, db, `INSERT INTO pending_events (id,event_id,schedule_id,scope,target_kind,target,created_at,updated_at)
		VALUES ('P_due','E_due','S_check','work:W_target','work','W_target',?,?)`, pageTestTime, pageTestTime)
	fixture(t, db, `INSERT INTO runs (id,scope,role,target_kind,target,status,created_at,updated_at)
		VALUES ('R_waiting','work:W_target','worker','work','W_target','queued',?,?)`, pageTestTime, pageTestTime)
	fixture(t, db, `INSERT INTO run_inputs (run_id,pending_id) VALUES ('R_waiting','P_due')`)

	list := request(t, app, "GET", "/schedules?limit=1", "", "", 200)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["target_status"] != "paused" {
		t.Fatalf("schedule page omitted blocked work status: %v", list)
	}
	path := "/schedules/S_check"
	queued := request(t, app, "GET", path, "", "", 200)
	if queued["target_status"] != "paused" || queued["last_dispatch_at"] != pageTestTime || queued["latest_run"] != nil {
		t.Fatalf("queueing was reported as an actual start: %v", queued)
	}
	started := "2026-12-01T13:01:00.000000000Z"
	fixture(t, db, `UPDATE runs SET status='finished', started_at=? WHERE id='R_waiting'`, started)
	fixture(t, db, `INSERT INTO runs (id,scope,role,target_kind,target,status,started_at,created_at,updated_at)
		VALUES ('R_unrelated','work:W_target','worker','work','W_target','finished','2026-12-01T13:02:00Z',?,?)`, pageTestTime, pageTestTime)
	got := request(t, app, "GET", path, "", "", 200)
	latest, _ := got["latest_run"].(map[string]any)
	if latest["id"] != "R_waiting" || latest["started_at"] != started || latest["status"] != "finished" {
		t.Fatalf("expected actual execution from the recorded schedule input: %v", got)
	}
}
