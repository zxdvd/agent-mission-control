package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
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

func recordDraftAcceptance(t *testing.T, db *sql.DB, work, observedAt, verdict, details string) {
	t.Helper()
	router := chi.NewRouter()
	ledger.Register(router, db)
	body := fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"environment":"canary","observed_at":%q,"summary":"Acceptance check","verdict":%q,"details":%s}`, work, observedAt, verdict, details)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/verifications", strings.NewReader(body)))
	if response.Code != http.StatusCreated {
		t.Fatalf("record acceptance: %d %s", response.Code, response.Body.String())
	}
}

func TestFollowupSkipsOnlyCurrentHandoffs(t *testing.T) {
	db := draftDB(t)
	draftProject(t, db, "M_a")
	for _, work := range []string{"W_assigned", "W_free", "W_history", "W_resolved", "W_updated"} {
		draftWork(t, db, "M_a", work)
	}
	const before = "2026-01-01T09:00:00Z"
	const handoff = `{"next_owner":"human","next_action":"Check the two missing receipts"}`
	recordDraftAcceptance(t, db, "W_assigned", before, "pending", handoff)
	recordDraftAcceptance(t, db, "W_history", before, "passed", `{}`)
	recordDraftAcceptance(t, db, "W_resolved", before, "pending", handoff)
	recordDraftAcceptance(t, db, "W_resolved", "2026-01-02T09:00:00Z", "passed", `{}`)
	recordDraftAcceptance(t, db, "W_updated", before, "pending", handoff)
	draftExec(t, db, `INSERT INTO updates(id,target_type,target_id,kind,summary,evidence_refs,actor,run_id,created_at)
		VALUES('U_done','work','W_updated','progress','Both receipts checked','[]','owner','','2026-01-02T09:00:00Z')`)
	draftExec(t, db, `UPDATE missions SET followup_mode='draft'`)
	var called []string
	for range 5 {
		if err := followupOnce(t.Context(), db, func(_ context.Context, in ReasoningInput) (Decision, error) {
			var facts struct{ Title string }
			if err := json.Unmarshal(in.Facts, &facts); err != nil {
				t.Fatal(err)
			}
			called = append(called, facts.Title)
			return Decision{Kind: ReplyDecision, Reply: "draft", Instruction: "next"}, nil
		}); err != nil {
			t.Fatal(err)
		}
		draftExec(t, db, `UPDATE missions SET followup_after=''`)
	}
	if !slices.Equal(called, []string{"W_free", "W_history", "W_resolved", "W_updated"}) {
		t.Fatalf("model called for %v", called)
	}
	if got := draftText(t, db, `SELECT count(*) FROM updates WHERE actor='manager-followup' AND kind='finding' AND target_id<>'W_assigned'`); got != "4" {
		t.Fatalf("drafts saved: %s", got)
	}
	if got := draftText(t, db, `SELECT count(*) FROM work_items WHERE id='W_assigned' AND revision=1 AND continuation_md=''`); got != "1" {
		t.Fatal("work with a current human handoff was edited")
	}
}

func TestFollowupDiscardsDraftWhenAcceptanceAddsHandoff(t *testing.T) {
	db := draftDB(t)
	draftProject(t, db, "M_a")
	draftWork(t, db, "M_a", "W_a")
	draftExec(t, db, `UPDATE missions SET followup_mode='draft'`)
	called := false
	err := followupOnce(t.Context(), db, func(context.Context, ReasoningInput) (Decision, error) {
		called = true
		// A verification can change the work card's next action without editing the Work revision.
		recordDraftAcceptance(t, db, "W_a", "2026-01-01T09:00:00Z", "pending", `{"next_owner":"human","next_action":"Review the two receipts"}`)
		return Decision{Kind: ReplyDecision, Reply: "obsolete draft", Instruction: "obsolete next"}, nil
	})
	if err != nil || !called {
		t.Fatalf("model called=%v: %v", called, err)
	}
	if got := draftText(t, db, `SELECT count(*) FROM updates WHERE actor='manager-followup'`); got != "0" {
		t.Fatalf("drafts saved after handoff: %s", got)
	}
	if got := draftText(t, db, `SELECT count(*) FROM work_items WHERE revision=1 AND continuation_md=''`); got != "1" {
		t.Fatal("a competing continuation was saved")
	}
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
	if err := followupOnce(t.Context(), db, generate); err != nil || len(seen) != 0 {
		t.Fatalf("default projects must not call the model: called for %v, error %v", seen, err)
	}
	draftExec(t, db, `UPDATE missions SET followup_mode='draft' WHERE id<>'M_2'`)
	draftExec(t, db, `UPDATE missions SET status='paused' WHERE id='M_3'`)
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

func TestProjectGroupRoundTripPreservesDraftEligibility(t *testing.T) {
	db := draftDB(t)
	draftProject(t, db, "M_draft")
	draftWork(t, db, "M_draft", "W_unassigned")
	draftExec(t, db, `UPDATE missions SET followup_mode='draft' WHERE id='M_draft'`)
	draftExec(t, db, mission.ProjectWorkGroupsMigration)
	draftExec(t, db, mission.GroupPlanMigration)
	router := chi.NewRouter()
	mission.Register(router, db)
	call := func(method, path, body string, status int) string {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
		var result struct{ ID string }
		if response.Code != status || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.ID == "" {
			t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
		}
		return result.ID
	}
	groups := "/missions/M_draft/work-groups"
	major := call("POST", groups, `{"title":"试点"}`, 201)
	minor := call("POST", groups, fmt.Sprintf(`{"title":"记录","parent_id":%q}`, major), 201)
	candidate := func() projectDraft {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		// Exercise the selector used for both discovery and the pre-save check.
		found, err := eligibleDraft(t.Context(), tx, "M_draft", "")
		if err != nil || found.work != "W_unassigned" {
			t.Fatalf("discovery: %+v %v", found, err)
		}
		byID, err := eligibleDraft(t.Context(), tx, found.project, found.work)
		if err != nil || byID != found {
			t.Fatalf("pre-save: %+v %v", byID, err)
		}
		return found
	}
	before := candidate()
	for _, dest := range []struct{ body, id string }{
		{fmt.Sprintf(`{"group_id":%q}`, minor), minor}, {`{"path":[]}`, ""},
	} {
		call("PATCH", "/work/W_unassigned/group", dest.body, 200)
		if got := draftText(t, db, `SELECT coalesce((SELECT group_id FROM work_group_memberships WHERE work_id='W_unassigned'),'')`); got != dest.id {
			t.Fatalf("membership: %q", got)
		}
		if candidate() != before {
			t.Fatal("grouping changed the eligible Work, revision or draft material")
		}
	}
	if got := draftText(t, db, `SELECT (SELECT count(*) FROM runs)+(SELECT count(*) FROM updates)+(SELECT count(*) FROM pending_events)`); got != "0" {
		t.Fatal("moving the card produced work or a draft")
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

func TestProjectDraftPreservesFinishedChecksAndManualStarts(t *testing.T) {
	db := draftDB(t)
	draftProject(t, db, "M_scope")
	for _, id := range []string{"W_checked", "W_started", "W_unknown", "W_new", "W_submitted", "W_audit", "W_failed"} {
		draftWork(t, db, "M_scope", id)
	}
	draftExec(t, db, "UPDATE missions SET followup_mode='draft'")
	record := func(id, profile string) {
		draftExec(t, db, `INSERT INTO runs(id,target_kind,target,scope,role,profile,status,checkpoint,created_at,updated_at)
		 VALUES(?,'work',?,'work:'||?,'worker',?,'finished','{"summary":"检查结束"}','','')`, "R_"+id, id, id, profile)
	}
	record("W_checked", platform.MergeCheckProfile)
	record("W_unknown", "codex")
	for _, id := range []string{"W_audit", "W_failed"} {
		record(id, "codex")
		draftExec(t, db, `UPDATE runs SET checkpoint='{"summary":"Audit complete","work_followup":"none"}' WHERE target=?`, id)
	}
	draftExec(t, db, `UPDATE runs SET status='failed' WHERE target='W_failed'`)
	draftExec(t, db, "UPDATE work_items SET phase='review',continuation_md='评审通过后验证发布' WHERE id='W_submitted'")
	draftExec(t, db, "INSERT INTO activity(kind,object_id,summary,created_at) VALUES('work.started','W_started','开始','2026-01-01')")
	var called []string
	for range 5 {
		err := followupOnce(t.Context(), db, func(_ context.Context, input ReasoningInput) (Decision, error) {
			var material struct{ Title string }
			if err := json.Unmarshal(input.Facts, &material); err != nil {
				t.Fatal(err)
			}
			called = append(called, material.Title)
			if material.Title == "W_new" {
				record("W_new", platform.MergeCheckProfile)
			}
			return Decision{Kind: ReplyDecision, Reply: "准备好的材料", Instruction: "核对样本"}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		draftExec(t, db, "UPDATE missions SET followup_after=''")
	}
	if !slices.Equal(called, []string{"W_failed", "W_new", "W_unknown"}) {
		t.Fatalf("model calls: %v", called)
	}
	if saved := draftText(t, db, "SELECT group_concat(target_id) FROM (SELECT target_id FROM updates WHERE actor='manager-followup' ORDER BY target_id)"); saved != "W_failed,W_unknown" {
		t.Fatalf("drafts saved on %s", saved)
	}
}
