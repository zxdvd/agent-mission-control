package execution_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type retirementRun struct {
	db                  *sql.DB
	router              http.Handler
	artifact, run, root string
	inputs              map[string]string
	stop                func()
}

func startRetirementRun(t *testing.T) retirementRun {
	t.Helper()
	configureSCMWindowRuntime(t)
	db, router := scmWindowRouter(t)
	root := t.TempDir()
	t.Setenv("PMC_RETIREMENT_FIXTURE_DIR", root)
	hc := os.Getenv("PMC_HC_BIN")
	codex := filepath.Join(root, "codex")
	t.Setenv("PMC_CODEX_BIN", codex)
	putLaunchFixture(t, hc, `#!/bin/sh
case "$1" in
run)
  until [ "$1" = -- ]; do shift; done
  shift
  "$@" >/dev/null || exit 1
  printf '%s\n' '{"address":"retirement:fixture","state":"live"}'
  ;;
ls) printf '%s\n' '{"terminals":[{"address":"retirement:fixture"}]}' ;;
get)
  if [ -f "$PMC_RETIREMENT_FIXTURE_DIR/done" ]; then
    printf '%s\n' '{"address":"retirement:fixture","state":"finished","exit_code":0}'
  else
    printf '%s\n' '{"address":"retirement:fixture","state":"live"}'
  fi
  ;;
*) exit 1 ;;
esac
`)
	putLaunchFixture(t, codex, `#!/bin/sh
printf '%s' "$PMC_EXECUTION_CONTEXT" > "$PMC_RETIREMENT_FIXTURE_DIR/token"
printf '%s\n' '{"type":"thread.started","thread_id":"native-retirement-fixture"}' '{"type":"turn.completed"}'
`)
	work := request(t, router, "POST", "/work", `{"title":"Follow up on review"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/155"}`, "", 201)["id"].(string)
	request(t, router, "PATCH", "/artifacts/"+artifact, fmt.Sprintf(`{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":%q}`, work), "", 200)
	setSCMDetail(t, db, artifact, time.Now(), `{"merge":"open","revision":"head","feedback":[{"key":"gone","message":"First old note"},{"key":"worked","message":"Second old note"},{"key":"current","message":"Still needed"}]}`)
	stop := startWorker(t, db)
	var run string
	waitFor(t, func() bool {
		runs := request(t, router, "GET", "/runs?status=running&target="+work, "", "", 200)["items"].([]any)
		if len(runs) == 0 {
			return false
		}
		run = runs[0].(map[string]any)["id"].(string)
		return true
	})
	pending := lookupPending(t, router, "/pending?target="+work+"&state=claimed")
	if len(pending) != 3 {
		t.Fatalf("expected one fixed batch of three observations: %v", pending)
	}
	inputs := map[string]string{}
	for _, entry := range pending {
		row := entry.(map[string]any)
		inputs[row["payload"].(map[string]any)["key"].(string)] = row["id"].(string)
	}
	return retirementRun{db: db, router: router, artifact: artifact, run: run, root: root, inputs: inputs, stop: stop}
}

func (r retirementRun) withdrawFeedback(t *testing.T) {
	t.Helper()
	setSCMDetail(t, r.db, r.artifact, time.Now(), `{"merge":"open","revision":"head","feedback":[{"key":"current","message":"Still needed"}]}`)
}

func (r retirementRun) expectInput(t *testing.T, key, expected string) {
	t.Helper()
	var state string
	const query = `SELECT p.state FROM pending_events p JOIN run_inputs i ON p.id=i.pending_id WHERE i.run_id=? AND p.id=?`
	if err := r.db.QueryRowContext(t.Context(), query, r.run, r.inputs[key]).Scan(&state); err != nil || state != expected {
		t.Fatalf("fixed input %q: state=%q, want %q, error=%v", key, state, expected, err)
	}
}

func TestReconciliationCannotReviveRetiredFeedback(t *testing.T) {
	for _, retryNow := range []bool{true, false} {
		t.Run(fmt.Sprintf("retry_now_%t", retryNow), func(t *testing.T) {
			r := startRetirementRun(t)
			r.stop()
			r.withdrawFeedback(t)
			r.expectInput(t, "gone", "revoked")
			path := "/runs/" + r.run + "/reconcile"
			if !retryNow {
				// The previous server kept an already retired claim in its original state.
				fixture(t, r.db, `UPDATE pending_events SET state='claimed' WHERE id=?`, r.inputs["gone"])
			}
			request(t, r.router, "POST", path, fmt.Sprintf(`{"confirmed_inactive":true,"retry":%t}`, retryNow), "", 200)
			if !retryNow {
				r.expectInput(t, "gone", "cancelled")
				r.expectInput(t, "current", "parked")
				fixture(t, r.db, `UPDATE pending_events SET state='parked',preferred_run=? WHERE id=?`, r.run, r.inputs["gone"])
				request(t, r.router, "POST", path, `{"confirmed_inactive":true,"retry":true}`, "", 200)
			}
			r.expectInput(t, "gone", "cancelled")
			r.expectInput(t, "worked", "cancelled")
			r.expectInput(t, "current", "queued")
		})
	}
}

func TestCheckpointKeepsHandledRetiredFeedbackButCancelsUnprocessedRetiredFeedback(t *testing.T) {
	r := startRetirementRun(t)
	r.withdrawFeedback(t)
	r.expectInput(t, "gone", "revoked")
	fixture(t, r.db, `UPDATE pending_events SET state='claimed' WHERE id=?`, r.inputs["gone"])
	token, err := os.ReadFile(filepath.Join(r.root, "token"))
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := fmt.Sprintf(`{"summary":"Read one note and left two unprocessed","unprocessed":[%q,%q]}`, r.inputs["gone"], r.inputs["current"])
	request(t, r.router, "POST", "/checkpoint", checkpoint, string(token), 200)
	if err := os.WriteFile(filepath.Join(r.root, "done"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return request(t, r.router, "GET", "/runs/"+r.run, "", "", 200)["status"] == "finished"
	})
	r.stop()
	r.expectInput(t, "gone", "cancelled")
	r.expectInput(t, "worked", "handled")
	r.expectInput(t, "current", "queued")
}

func TestRetiredObservationMigrationRepairsOnlyUnsettledInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := platform.Open(path, execution.Migration)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	for _, id := range []string{"retired", "current"} {
		fixture(t, old, `INSERT INTO events(id,source_key,kind,artifact_id,retired,observed_at)
			VALUES (?,?,'artifact.feedback','A_old',?,?)`, id, id, id == "retired", pageTestTime)
		for _, state := range []string{"claimed", "parked", "queued", "handled", "expired"} {
			fixture(t, old, `INSERT INTO pending_events(id,event_id,scope,state,created_at,updated_at)
				VALUES (?,?,'work:W_old',?,?,?)`, id+"_"+state, id, state, pageTestTime, pageTestTime)
		}
	}
	fixture(t, old, `INSERT INTO runs(id,scope,role,status,created_at,updated_at)
		VALUES('R_old','work:W_old','worker','failed',?,?)`, pageTestTime, pageTestTime)
	fixture(t, old, `INSERT INTO run_inputs(run_id,pending_id) VALUES ('R_old','retired_claimed'),('R_old','retired_handled')`)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err := platform.Open(path, execution.Migration, execution.RetiredObservationMigration)
		if err != nil {
			t.Fatal(err)
		}
		for id, wanted := range map[string]string{
			"retired_claimed": "revoked", "retired_queued": "cancelled", "retired_parked": "cancelled",
			"retired_handled": "handled", "retired_expired": "expired",
			"current_claimed": "claimed", "current_parked": "parked", "current_queued": "queued",
		} {
			var got string
			if err := db.QueryRowContext(t.Context(), "SELECT state FROM pending_events WHERE id=?", id).Scan(&got); err != nil || got != wanted {
				t.Fatalf("migration altered the wrong input %s: got %q, want %q, error=%v", id, got, wanted, err)
			}
		}
		var assigned int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM run_inputs WHERE run_id='R_old'").Scan(&assigned); err != nil || assigned != 2 {
			t.Fatalf("migration changed the fixed batch: %d, %v", assigned, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
