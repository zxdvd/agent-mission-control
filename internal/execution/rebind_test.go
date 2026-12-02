package execution_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestDueArtifactScheduleKeepsItsRequestWhenPrimaryWorkChanges(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(t.TempDir()+"/pmc.db", ledger.Migration, mission.Migration, execution.Migration, execution.ScheduleReceiptsMigration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := chi.NewRouter()
	ledger.Register(r, db)
	execution.Register(r, db)
	a := request(t, r, http.MethodPost, "/work", `{"title":"Original owner"}`, "", 201)["id"].(string)
	b := request(t, r, http.MethodPost, "/work", `{"title":"New owner"}`, "", 201)["id"].(string)
	artifact := request(t, r, http.MethodPost, "/artifacts", `{"uri":"https://gitlab.example.com/project/api/-/merge_requests/34"}`, "", 201)["id"].(string)
	manage := func(work string) {
		t.Helper()
		request(t, r, http.MethodPatch, "/artifacts/"+artifact, `{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":"`+work+`"}`, "", 200)
	}
	manage(a)
	setSCMDetail(t, db, artifact, time.Now(), `{"merge":"open","revision":"head"}`)
	schedule := request(t, r, http.MethodPost, "/schedules", `{"target_kind":"artifact","target":"`+artifact+`","prompt":"Follow up on this review","at":"2020-01-01T00:00:00Z"}`, "", 201)
	stop := startWorker(t, db)
	defer stop()
	pending := func(work string) []any {
		return request(t, r, http.MethodGet, "/pending?scope=work:"+work, "", "", 200)["items"].([]any)
	}
	waitFor(t, func() bool { return len(pending(a)) == 1 })
	id := pending(a)[0].(map[string]any)["id"]
	manage(b)
	newer := pending(b)
	if len(pending(a)) != 0 || len(newer) != 1 {
		t.Fatalf("request did not move to new scope: old=%v new=%v", pending(a), newer)
	}
	input := newer[0].(map[string]any)
	if input["id"] != id || input["schedule_id"] != schedule["id"] || input["target"] != artifact || input["state"] != "queued" {
		t.Fatalf("queued request changed its identity or schedule: %v", newer)
	}
}
