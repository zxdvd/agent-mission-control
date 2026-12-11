package platform

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
)

type deskWork struct {
	ExecutionReport   json.RawMessage `json:"execution_report,omitempty"`
	CreatedAt         string          `json:"created_at"`
	Progress          string          `json:"progress,omitempty"`
	LastRun           string          `json:"last_run,omitempty"`
	ForeignRun        bool            `json:"foreign_run,omitempty"`
	Band              string          `json:"band,omitempty"`
	ID                string          `json:"id"`
	Title             string          `json:"title"`
	MissionID         string          `json:"mission_id"`
	MissionTitle      string          `json:"mission_title"`
	Continuation      string          `json:"continuation"`
	State             string          `json:"state"`
	Reason            string          `json:"reason"`
	NextDueAt         string          `json:"next_due_at"`
	RunError          string          `json:"run_error,omitempty"`
	BlockedReason     string          `json:"blocked_reason,omitempty"`
	AttentionQuestion string          `json:"attention_question,omitempty"`
	NextStep          *WorkNextStep   `json:"next_step,omitempty"`
	MergeWait         json.RawMessage `json:"merge_wait,omitempty"`
}

type deskFocus struct {
	ID         string `json:"id"`
	PlanID     string `json:"plan_id"`
	Title      string `json:"title"`
	Outcome    string `json:"expected_outcome"`
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
	WorkStatus string `json:"work_status,omitempty"`
}

type deskOps struct {
	Active        int    `json:"active"`
	Queued        int    `json:"queued"`
	WaitingInputs int    `json:"waiting_inputs"`
	Reconcile     int    `json:"reconcile"`
	LastDispatch  string `json:"last_dispatch_at"`
	NextDueAt     string `json:"next_due_at"`
}

type DeskProjectOwner struct {
	ProjectID    string `json:"project_id"`
	ProjectTitle string `json:"project_title"`
	Phase        string `json:"phase"`
	WaitingOn    string `json:"waiting_on,omitempty"`
	NextReviewAt string `json:"next_review_at,omitempty"`
	Condition    string `json:"condition,omitempty"`
}

type DeskProjectOwnerReader func(*http.Request, *sql.Tx, int) ([]DeskProjectOwner, error)

// The overview rollup and execution lists use these same populations.
const (
	RunInProgressSQL         = `status IN ('starting','running')`
	CancellationPendingError = "cancellation requested. Verify that the execution stopped"
	RunReconcileSQL          = `(needs_review OR status='unknown' OR (manual_hold AND error='` + CancellationPendingError + `'))`
)

// PlanWindowSQL classifies both explicitly scoped plans and older plans without a recognized scope.
const PlanWindowSQL = `CASE WHEN scope IN ('week','month','half') THEN scope
	WHEN julianday(period_end)-julianday(period_start)<7 THEN 'week'
	WHEN julianday(period_end)-julianday(period_start)<31 THEN 'month' ELSE 'half' END`

type deskPage struct {
	OrderVersion   string             `json:"order_version"`
	Items          []deskWork         `json:"items"`
	Saved          []deskWork         `json:"saved,omitempty"`
	Resume         []deskResume       `json:"resume"`
	Counts         map[string]int     `json:"counts"`
	Focus          []deskFocus        `json:"focus"`
	FocusCount     int                `json:"focus_count"`
	FocusOffset    int                `json:"focus_offset"`
	AttentionCount int                `json:"attention_count"`
	Operations     deskOps            `json:"operations"`
	ProjectOwners  []DeskProjectOwner `json:"project_owners,omitempty"`
	NextOffset     int                `json:"next_offset,omitempty"`
}

func overviewDesk(w http.ResponseWriter, r *http.Request, db *sql.DB, readOwners DeskProjectOwnerReader) {
	q := r.URL.Query()
	limit, err := pageLimit(q.Get("limit"), 8)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_limit", err.Error())
		return
	}
	offset, valid := deskOffset(q.Get("offset"))
	if !valid {
		Error(w, http.StatusBadRequest, "invalid_offset", "offset must be zero or a positive integer")
		return
	}
	focusOffset, valid := deskOffset(q.Get("focus_offset"))
	if !valid {
		Error(w, http.StatusBadRequest, "invalid_offset", "focus_offset must be zero or a positive integer")
		return
	}
	state := q.Get("state")
	switch state {
	case "", "all":
		state = "all"
	case "current", "running", "waiting", "queued", "reconcile", "other", "no_followup":
	default:
		Error(w, http.StatusBadRequest, "invalid_state", "invalid work desk state")
		return
	}
	result, err := readDesk(r, db, state, limit, offset, focusOffset, q.Get("state") == "" && offset == 0, readOwners)
	if err != nil {
		slog.ErrorContext(r.Context(), "read work desk", "error", err)
		Error(w, http.StatusInternalServerError, "overview_unavailable", "could not read work desk")
		return
	}
	JSON(w, http.StatusOK, result)
}

func deskOffset(raw string) (int, bool) {
	if raw == "" {
		return 0, true
	}
	offset, err := strconv.Atoi(raw)
	return offset, err == nil && offset >= 0
}

func readDesk(r *http.Request, db *sql.DB, state string, limit, offset, focusOffset int, includeResume bool, readOwners DeskProjectOwnerReader) (deskPage, error) {
	ctx := r.Context()
	result := deskPage{
		Items: []deskWork{}, Focus: []deskFocus{}, Resume: []deskResume{},
		Counts: map[string]int{"current": 0, "all": 0, "running": 0, "waiting": 0, "queued": 0, "reconcile": 0, "other": 0, "no_followup": 0},
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	// Counts, the membership version and the page all come from one ordered scan.
	// Only the requested page is retained and enriched with Work evidence below.
	order := sha256.New()
	rows, err := tx.QueryContext(ctx, deskOrderSQL+`
  SELECT id, title, mission_id, mission_title, continuation, state,
   CASE WHEN band='human' THEN 'attention'
    WHEN band='running' AND manual_start<>'' AND reason<>'run' THEN 'manual'
    WHEN reason='run' AND run_status='starting' THEN 'starting'
    WHEN band='scheduled' AND reason='unarranged' THEN 'plan' ELSE reason END,
   next_due_at, run_error, band, created_at,
   id IN (SELECT id FROM idle_work WHERE no_followup),
   CASE WHEN ? AND band='' AND reason='unarranged' THEN NOT EXISTS (
     SELECT 1 FROM runs q WHERE q.scope='work:'||desk_order.id AND q.target_kind='work' AND q.target=desk_order.id
       AND `+RunLocationSQL("q")+`='') ELSE 0 END
   FROM desk_order ORDER BY `+deskSortSQL, includeResume)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var row deskWork
		var noFollowup, saved bool
		if err := rows.Scan(&row.ID, &row.Title, &row.MissionID, &row.MissionTitle, &row.Continuation,
			&row.State, &row.Reason, &row.NextDueAt, &row.RunError, &row.Band, &row.CreatedAt, &noFollowup, &saved); err != nil {
			rows.Close()
			return result, err
		}
		if noFollowup {
			row.State, row.Reason = "no_followup", "no_followup"
		} else if saved && len(result.Saved) < 3 {
			result.Saved = append(result.Saved, row)
		}
		result.Counts[row.State]++
		result.Counts["all"]++
		if row.Band != "" {
			result.Counts["current"]++
		}
		if state != "all" && state != row.State && !(state == "current" && row.Band != "") {
			continue
		}
		io.WriteString(order, row.ID+":"+row.Band+"\n")
		if result.Counts[state] > offset && len(result.Items) < limit {
			result.Items = append(result.Items, row)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	result.OrderVersion = hex.EncodeToString(order.Sum(nil))
	if len(result.Items) > 0 && offset+len(result.Items) < result.Counts[state] {
		result.NextOffset = offset + len(result.Items)
	}
	if err := readDeskRowFacts(ctx, tx, result.Items, result.Saved); err != nil {
		return result, err
	}
	for i := range result.Items {
		row := &result.Items[i]
		if row.Reason == "unarranged" || row.Reason == "run" {
			row.NextStep, err = ReadWorkNextStep(ctx, tx, row.ID, row.Continuation)
			if err != nil {
				return result, err
			}
		}
	}
	if err := readDeskFocus(ctx, tx, &result, focusOffset); err != nil {
		return result, err
	}
	if err := readDeskCounters(ctx, tx, &result); err != nil {
		return result, err
	}
	if includeResume {
		result.Resume, err = readDeskResume(ctx, tx)
		if err != nil {
			return result, err
		}
		if readOwners != nil {
			result.ProjectOwners, err = readOwners(r, tx, limit)
			if err != nil {
				return result, err
			}
		}
	}
	return result, tx.Commit()
}

// ManualStartSQL reads an explicit start on Work w until it leaves open status.
const ManualStartSQL = `coalesce((SELECT CASE WHEN kind='work.started' THEN created_at END FROM activity
 WHERE object_id=w.id AND kind IN ('work.started','work.start_ended') ORDER BY id DESC LIMIT 1),'')`

// WorkOperationalSQL derives the current execution state independently of business status.
var WorkOperationalSQL = `WITH facts AS (
	SELECT w.id, w.title, w.status AS business_status, w.mission_id, coalesce(m.title,'') AS mission_title,
		substr(w.continuation_md,1,240) AS continuation, w.updated_at, w.created_at,
		` + ManualStartSQL + ` AS manual_start,
		coalesce(nullif(r.started_at,''),r.created_at,'') AS run_since,
		coalesce((SELECT min(nullif(s.next_due_at,'')) FROM schedules s
			WHERE s.target_kind='work' AND s.target=w.id AND s.state='active'),'') AS next_due_at,
		EXISTS(SELECT 1 FROM schedules s WHERE s.target_kind='work' AND s.target=w.id AND s.state='active') AS scheduled,
		EXISTS(SELECT 1 FROM attentions a WHERE a.target_type='work' AND a.target_id=w.id AND a.state='open') AS attention,
		EXISTS(SELECT 1 FROM artifacts a WHERE a.primary_followup_kind='work' AND a.primary_followup_ref=w.id
			AND a.management_mode='managed' AND a.hidden=0) AS managed,
		EXISTS(SELECT 1 FROM pending_events p WHERE p.target_kind='work' AND p.target=w.id AND p.state='queued' AND ` + LocalPendingSQL + `) AS pending,
		EXISTS(SELECT 1 FROM pending_events p WHERE p.target_kind='work' AND p.target=w.id AND p.state='parked' AND ` + LocalPendingSQL + `) AS parked,
		COALESCE(r.status,'') AS run_status, COALESCE(r.needs_review,0) AS needs_review,
		COALESCE(substr(r.error,1,300),'') AS run_error
	FROM work_items w LEFT JOIN missions m ON m.id=w.mission_id
	LEFT JOIN runs r ON r.id=(
		SELECT q.id FROM runs q WHERE q.target_kind='work' AND q.target=w.id AND ` + RunLocationSQL("q") + `=''
			AND (q.status IN ('starting','running','unknown','queued') OR q.needs_review)
		ORDER BY CASE WHEN q.status IN ('starting','running') THEN 0 WHEN q.status='unknown' OR q.needs_review THEN 1 ELSE 2 END,
			q.updated_at DESC,q.id DESC LIMIT 1
	)
), reasoned AS (
	SELECT *, CASE
		WHEN run_status IN ('starting','running') THEN 'run'
		WHEN run_status='unknown' OR needs_review THEN 'reconcile'
		WHEN run_status='queued' THEN 'queued_run'
		WHEN pending THEN 'pending'
		WHEN scheduled THEN 'schedule'
		WHEN attention THEN 'attention'
		WHEN managed THEN 'external'
		WHEN parked THEN 'parked'
		ELSE 'unarranged' END AS reason
	FROM facts
), categorized AS (
	SELECT *, CASE reason
		WHEN 'run' THEN 'running' WHEN 'reconcile' THEN 'reconcile'
		WHEN 'queued_run' THEN 'queued' WHEN 'pending' THEN 'queued'
		WHEN 'schedule' THEN 'waiting' WHEN 'attention' THEN 'waiting' WHEN 'external' THEN 'waiting' WHEN 'parked' THEN 'waiting'
		ELSE 'other' END AS state
	FROM reasoned
) `

const committedPlanWorkSQL = `SELECT e.target_id FROM plan_entries e JOIN plans p ON p.id=e.plan_id WHERE e.target_type='work'
    AND e.status='committed' AND p.status='active'
    AND date('now') BETWEEN p.period_start AND p.period_end`

// Only recorded obligations, execution and arrangements belong on the current desk.
var deskOrderSQL = WorkCandidateSQL + `, open_work AS MATERIALIZED (
 SELECT * FROM categorized WHERE business_status='open'
), desk_order AS MATERIALIZED (
 SELECT open_work.*, CASE
  WHEN attention THEN 'human'
  WHEN manual_start<>'' OR reason='run' THEN 'running'
  WHEN state='queued' OR reason IN ('schedule','external') OR open_work.id IN (
   ` + committedPlanWorkSQL + `) THEN 'scheduled'
  WHEN report.run_id='' AND report.kind<>'execution_delivered' AND reason='unarranged'
   AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.scope='work:'||open_work.id AND r.updated_at>=report.created_at) THEN 'reported'
  ELSE '' END AS band FROM open_work LEFT JOIN updates report ON report.id=` + latestReportSQL("open_work.id", "u.id") + `
) `

const deskSortSQL = `CASE band WHEN 'human' THEN 0 WHEN 'running' THEN 1 WHEN 'reported' THEN 2 WHEN 'scheduled' THEN 3 ELSE 4 END,
 created_at DESC, id DESC`

// Resolve only displayed rows, including the small saved-card preview, in one read.
func readDeskRowFacts(ctx context.Context, tx *sql.Tx, pages ...[]deskWork) error {
	var ids []string
	byID := map[string][]*deskWork{}
	for _, page := range pages {
		for i := range page {
			row := &page[i]
			if len(byID[row.ID]) == 0 {
				ids = append(ids, row.ID)
			}
			byID[row.ID] = append(byID[row.ID], row)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	keys, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT k.value,`+ExecutionReportSQL("k.value")+`,coalesce((SELECT substr(u.summary,1,240) FROM updates u
	  WHERE u.target_type='work' AND u.target_id=k.value AND (`+WorkConclusionSQL+` OR u.kind IN ('fact','progress','decision','highlight'))
	  ORDER BY u.created_at DESC,u.id DESC LIMIT 1),''),coalesce(r.status,''),
	  coalesce((SELECT substr(a.question,1,240) FROM attentions a
	  WHERE a.target_type='work' AND a.target_id=k.value AND a.state='open'
	  ORDER BY a.created_at DESC,a.id DESC LIMIT 1),''),
	  r.id IS NOT NULL AND `+RunLocationSQL("r")+`<>'', CASE WHEN w.health='blocked' THEN substr(w.health_reason,1,240) ELSE '' END,
	  (SELECT json_object('kind',a.kind,'title',substr(a.title,1,240),'count',count(*) OVER ())
	   FROM schedules s JOIN artifacts a ON a.id=s.timing_spec
	   WHERE s.target_kind='work' AND s.target=k.value AND s.state='active' AND NOT a.hidden AND a.management_mode='tracked'
	     AND ((s.timing_kind='gitlab_merged' AND a.kind='gitlab_mr') OR (s.timing_kind='gerrit_merged' AND a.kind='gerrit_change'))
	     AND EXISTS(SELECT 1 FROM artifact_links l WHERE l.work_id=k.value AND l.artifact_id=a.id)
	   ORDER BY s.created_at,s.id LIMIT 1)
	  FROM json_each(?) k JOIN work_items w ON w.id=k.value LEFT JOIN runs r ON r.id=(SELECT q.id FROM runs q WHERE q.scope='work:'||k.value
	  AND q.target_kind='work' AND q.target=k.value ORDER BY q.created_at DESC,q.id DESC LIMIT 1)`, string(keys))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, progress, status, question, blockedReason string
		var report, mergeWait []byte
		var foreign bool
		if err := rows.Scan(&id, &report, &progress, &status, &question, &foreign, &blockedReason, &mergeWait); err != nil {
			return err
		}
		for _, row := range byID[id] {
			row.ExecutionReport = report
			row.Progress, row.LastRun, row.ForeignRun = progress, status, foreign
			row.AttentionQuestion = question
			if row.Reason == "parked" {
				row.BlockedReason = blockedReason
			}
			if row.Reason == "schedule" {
				row.MergeWait = mergeWait
			}
		}
	}
	return rows.Err()
}

func readDeskFocus(ctx context.Context, tx *sql.Tx, result *deskPage, offset int) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.plan_id, substr(coalesce(nullif(e.title,''), w.title, m.title, e.target_id),1,240),
			substr(e.expected_outcome,1,240), e.target_type, e.target_id, coalesce(w.status,''), count(*) OVER()
		FROM plan_entries e JOIN plans p ON p.id=e.plan_id
		LEFT JOIN work_items w ON e.target_type='work' AND w.id=e.target_id
		LEFT JOIN missions m ON e.target_type='mission' AND m.id=e.target_id
		WHERE e.status='committed' AND p.status='active' AND date('now') BETWEEN p.period_start AND p.period_end
			AND (`+PlanWindowSQL+`)='week'
		ORDER BY e.focus_order,e.created_at,e.id LIMIT 3 OFFSET ?`, offset)
	if err != nil {
		return err
	}
	for rows.Next() {
		var row deskFocus
		if err := rows.Scan(&row.ID, &row.PlanID, &row.Title, &row.Outcome, &row.TargetType,
			&row.TargetID, &row.WorkStatus, &result.FocusCount); err != nil {
			rows.Close()
			return err
		}
		result.Focus = append(result.Focus, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(result.Focus) == 0 && offset > 0 {
		return readDeskFocus(ctx, tx, result, 0)
	}
	result.FocusOffset = offset
	return nil
}

func readDeskCounters(ctx context.Context, tx *sql.Tx, result *deskPage) error {
	return tx.QueryRowContext(ctx, `
		SELECT
			(SELECT count(*) FROM attentions WHERE state='open'),
			(SELECT count(*) FROM runs WHERE `+RunLocationSQL("runs")+`='' AND `+RunInProgressSQL+`),
			(SELECT count(*) FROM runs WHERE `+RunLocationSQL("runs")+`='' AND status='queued') + (
				SELECT count(DISTINCT CASE WHEN p.preferred_run='' THEN 'pending:' || p.id ELSE 'run:' || p.preferred_run END)
				FROM pending_events p WHERE `+LocalPendingSQL+` AND p.state IN ('queued','parked') AND NOT EXISTS (
					SELECT 1 FROM runs q WHERE q.id=p.preferred_run AND q.status='queued'
				)
			),
			(SELECT count(*) FROM pending_events p WHERE `+LocalPendingSQL+` AND state='queued'),
			(SELECT count(*) FROM runs WHERE `+RunLocationSQL("runs")+`='' AND `+RunReconcileSQL+`),
			coalesce((SELECT max(last_dispatch_at) FROM schedules WHERE role='manager'),''),
			coalesce((SELECT min(nullif(next_due_at,'')) FROM schedules WHERE role='manager' AND state='active'),'')
	`).Scan(&result.AttentionCount, &result.Operations.Active, &result.Operations.Queued, &result.Operations.WaitingInputs, &result.Operations.Reconcile,
		&result.Operations.LastDispatch, &result.Operations.NextDueAt)
}
