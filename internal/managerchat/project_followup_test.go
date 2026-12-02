package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func draftDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := platform.Open(filepath.Join(t.TempDir(), "drafts.db"), ledger.Migration, mission.Migration, execution.Migration, mission.ProjectFollowupMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func draftExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func draftProject(t *testing.T, db *sql.DB, project string) {
	t.Helper()
	draftExec(t, db, `INSERT INTO missions(id,kind,title,objective,success_criteria,context_md,status,value,priority,target_date,health,revision,created_at,updated_at)
		VALUES(?,'project',?,'','',?,'open','',0,'','',1,'','')`, project, project, "context of "+project)
}

func draftWork(t *testing.T, db *sql.DB, project, id string) {
	t.Helper()
	draftExec(t, db, `INSERT INTO work_items(id,title,mission_id,status,context_md,created_at,updated_at) VALUES(?,?,?,'open',?,'','')`, id, id, project, "material of "+id)
}

func draftText(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	var text string
	if err := db.QueryRowContext(t.Context(), query).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestFollowupAcrossImportedProjects(t *testing.T) {
	db := draftDB(t)
	for p := range 4 {
		project := fmt.Sprintf("M_%d", p)
		draftProject(t, db, project)
		for w := range 10 {
			draftWork(t, db, project, fmt.Sprintf("W_%d%d", p, w))
		}
	}
	draftExec(t, db, `UPDATE missions SET followup_mode='draft' WHERE id<>'M_2'`)
	draftExec(t, db, `UPDATE missions SET status='paused' WHERE id='M_3'`)
	draftExec(t, db, `UPDATE work_items SET continuation_md='human handoff' WHERE id='W_00'`)
	draftExec(t, db, `UPDATE work_items SET status='paused' WHERE id='W_01'`)
	draftExec(t, db, `UPDATE work_items SET health='blocked' WHERE id='W_02'`)
	draftExec(t, db, `INSERT INTO work_dependencies(work_id,target) VALUES('W_03','W_00')`)
	draftExec(t, db, `INSERT INTO schedules(id,target_kind,target,role,timing_kind,timing_spec,timezone,state,created_at,updated_at)
		VALUES('S_1','work','W_04','worker','once','','UTC','active','','')`)
	draftExec(t, db, `INSERT INTO runs(id,target_kind,target,scope,role,status,manual_hold,created_at,updated_at)
		VALUES('R_1','work','W_05','work:W_05','worker','failed',1,'','')`)
	draftExec(t, db, `INSERT INTO updates(id,target_type,target_id,kind,summary,evidence_refs,actor,run_id,created_at)
		VALUES('U_1','work','W_06','fact','The pilot has two suppliers','[]','owner','','')`)
	seen := map[string]bool{}
	generate := func(_ context.Context, input ReasoningInput) (Decision, error) {
		var material struct {
			Project, Title, Context string
			Notes                   []struct{ Summary string } `json:"recent_updates"`
		}
		if err := json.Unmarshal(input.Facts, &material); err != nil {
			t.Fatal(err)
		}
		id := material.Title
		if id[:2] != "W_" || material.Project != "M_"+id[2:3] || material.Context != "material of "+id || seen[id] || len(input.History) > 0 {
			t.Fatalf("unexpected input %+v", input)
		}
		if id == "W_06" && (len(material.Notes) != 1 || material.Notes[0].Summary != "The pilot has two suppliers") {
			t.Fatalf("missing saved evidence: %s", input.Facts)
		}
		seen[id] = true
		return Decision{Kind: ReplyDecision, Reply: "Draft for " + id, Instruction: "Next step for " + id}, nil
	}
	for range 25 {
		if err := followupOnce(t.Context(), db, generate); err != nil {
			t.Fatal(err)
		}
		// Move the clock for all projects together, preserving their relative due order.
		draftExec(t, db, `UPDATE missions SET followup_after=datetime(followup_after,'-61 seconds') WHERE followup_after<>''`)
	}
	if len(seen) != 14 {
		t.Fatalf("eligible works drafted: %v", seen)
	}
	if v := draftText(t, db, `SELECT count(*) FROM updates WHERE actor='manager-followup'`); v != "14" {
		t.Fatal(v)
	}
	if v := draftText(t, db, `SELECT count(*) FROM work_items WHERE status='open' AND continuation_md='Next step for '||id AND revision=2`); v != "14" {
		t.Fatal(v)
	}
	if v := draftText(t, db, `SELECT count(*) FROM runs`); v != "1" {
		t.Fatal(v)
	}
	if v := draftText(t, db, `SELECT continuation_md FROM work_items WHERE id='W_00'`); v != "human handoff" {
		t.Fatal(v)
	}
	draftExec(t, db, `UPDATE work_items SET continuation_md='' WHERE id='W_06'`)
	draftExec(t, db, `UPDATE missions SET followup_after='' WHERE id='M_0'`)
	if err := followupOnce(t.Context(), db, generate); err != nil {
		t.Fatal(err)
	}
}

func TestFollowupRevalidatesBeforeSaving(t *testing.T) {
	for _, change := range []string{
		`UPDATE missions SET followup_mode='off',revision=revision+1`,
		`UPDATE missions SET status='paused',revision=revision+1`,
		`UPDATE work_items SET continuation_md='owner next',revision=revision+1`,
		`INSERT INTO updates(id,target_type,target_id,kind,summary,evidence_refs,actor,run_id,created_at)
			VALUES('U_2','work','W_a','fact','new fact','[]','owner','','')`,
		`INSERT INTO schedules(id,target_kind,target,role,timing_kind,timing_spec,timezone,state,created_at,updated_at)
			VALUES('S_new','work','W_a','worker','once','','UTC','active','','')`,
	} {
		t.Run(strings.Fields(change)[1], func(t *testing.T) {
			db := draftDB(t)
			draftProject(t, db, "M_a")
			draftWork(t, db, "M_a", "W_a")
			draftExec(t, db, `UPDATE missions SET followup_mode='draft'`)
			called := false
			err := followupOnce(t.Context(), db, func(context.Context, ReasoningInput) (Decision, error) {
				called = true
				draftExec(t, db, change)
				return Decision{Kind: ReplyDecision, Reply: "obsolete draft", Instruction: "obsolete next"}, nil
			})
			if err != nil || !called {
				t.Fatalf("model called=%v: %v", called, err)
			}
			if got := draftText(t, db, `SELECT count(*) FROM updates WHERE actor='manager-followup'`); got != "0" {
				t.Fatal(got)
			}
			if got := draftText(t, db, `SELECT continuation_md FROM work_items`); got == "obsolete next" {
				t.Fatal(got)
			}
		})
	}
}

func TestFollowupRejectsActionsAndBacksOff(t *testing.T) {
	db := draftDB(t)
	draftProject(t, db, "M_a")
	draftWork(t, db, "M_a", "W_a")
	draftWork(t, db, "M_a", "W_b")
	draftExec(t, db, `UPDATE missions SET followup_mode='draft'`)
	var calls int
	generate := func(context.Context, ReasoningInput) (Decision, error) {
		calls++
		return Decision{Kind: ContinueWorkDecision, Reply: "run it", Instruction: "perform an external action"}, nil
	}
	for range 2 {
		if err := followupOnce(t.Context(), db, generate); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || draftText(t, db, `SELECT count(*) FROM runs`) != "0" || draftText(t, db, `SELECT count(*) FROM updates`) != "0" || draftText(t, db, `SELECT followup_error FROM missions`) == "" {
		t.Fatal("unexpected effects or retry")
	}
	draftExec(t, db, `UPDATE missions SET followup_after=''`)
	if err := followupOnce(t.Context(), db, func(context.Context, ReasoningInput) (Decision, error) {
		return Decision{Kind: ReplyDecision, Reply: "recovered", Instruction: "next"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if v := draftText(t, db, `SELECT followup_last_work||followup_error FROM missions`); v != "W_b" {
		t.Fatal(v)
	}
}
