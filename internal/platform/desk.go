package platform

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"strconv"
)

type deskWork struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	MissionID    string `json:"mission_id"`
	MissionTitle string `json:"mission_title"`
	Continuation string `json:"continuation"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
	NextDueAt    string `json:"next_due_at"`
	RunError     string `json:"run_error,omitempty"`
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
	Active       int    `json:"active"`
	Queued       int    `json:"queued"`
	Reconcile    int    `json:"reconcile"`
	LastDispatch string `json:"last_dispatch_at"`
	NextDueAt    string `json:"next_due_at"`
}

type deskPage struct {
	Items          []deskWork     `json:"items"`
	Resume         []deskResume   `json:"resume"`
	Counts         map[string]int `json:"counts"`
	Focus          []deskFocus    `json:"focus"`
	FocusCount     int            `json:"focus_count"`
	AttentionCount int            `json:"attention_count"`
	Operations     deskOps        `json:"operations"`
	NextOffset     int            `json:"next_offset,omitempty"`
}

func overviewDesk(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	q := r.URL.Query()
	limit, err := pageLimit(q.Get("limit"), 8)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_limit", err.Error())
		return
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 {
			Error(w, http.StatusBadRequest, "invalid_offset", "offset must be zero or a positive integer")
			return
		}
	}
	state := q.Get("state")
	switch state {
	case "", "all":
		state = "all"
	case "running", "waiting", "queued", "reconcile", "other":
	default:
		Error(w, http.StatusBadRequest, "invalid_state", "invalid work desk state")
		return
	}
	result, err := readDesk(r.Context(), db, state, limit, offset, q.Get("state") == "" && offset == 0)
	if err != nil {
		slog.ErrorContext(r.Context(), "read work desk", "error", err)
		Error(w, http.StatusInternalServerError, "overview_unavailable", "could not read work desk")
		return
	}
	JSON(w, http.StatusOK, result)
}

func readDesk(ctx context.Context, db *sql.DB, state string, limit, offset int, includeResume bool) (deskPage, error) {
	result := deskPage{
		Items: []deskWork{}, Focus: []deskFocus{}, Resume: []deskResume{},
		Counts: map[string]int{"all": 0, "running": 0, "waiting": 0, "queued": 0, "reconcile": 0, "other": 0},
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, WorkOperationalSQL+`SELECT state, count(*) FROM categorized WHERE business_status='open' GROUP BY state`)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var category string
		var n int
		if err := rows.Scan(&category, &n); err != nil {
			rows.Close()
			return result, err
		}
		result.Counts[category] = n
		result.Counts["all"] += n
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, WorkOperationalSQL+`
		SELECT id, title, mission_id, mission_title, continuation, state, reason, next_due_at, run_error
		FROM categorized WHERE business_status='open' AND (? = 'all' OR state = ?)
		ORDER BY CASE state WHEN 'reconcile' THEN 0 WHEN 'queued' THEN 1 WHEN 'other' THEN 2 WHEN 'waiting' THEN 3 ELSE 4 END,
			updated_at DESC, id DESC LIMIT ? OFFSET ?`, state, state, limit, offset)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var row deskWork
		if err := rows.Scan(&row.ID, &row.Title, &row.MissionID, &row.MissionTitle, &row.Continuation,
			&row.State, &row.Reason, &row.NextDueAt, &row.RunError); err != nil {
			rows.Close()
			return result, err
		}
		result.Items = append(result.Items, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	if len(result.Items) > 0 && offset+len(result.Items) < result.Counts[state] {
		result.NextOffset = offset + len(result.Items)
	}
	if err := readDeskSide(ctx, tx, &result); err != nil {
		return result, err
	}
	if includeResume {
		result.Resume, err = readDeskResume(ctx, tx)
		if err != nil {
			return result, err
		}
	}
	return result, tx.Commit()
}

// WorkOperationalSQL derives the current execution state independently of business status.
const WorkOperationalSQL = `WITH facts AS (
	SELECT w.id, w.title, w.status AS business_status, w.mission_id, coalesce(m.title,'') AS mission_title,
		substr(w.continuation_md,1,240) AS continuation, w.updated_at,
		coalesce((SELECT min(nullif(s.next_due_at,'')) FROM schedules s
			WHERE s.target_kind='work' AND s.target=w.id AND s.state='active'),'') AS next_due_at,
		EXISTS(SELECT 1 FROM schedules s WHERE s.target_kind='work' AND s.target=w.id AND s.state='active') AS scheduled,
		EXISTS(SELECT 1 FROM attentions a WHERE a.target_type='work' AND a.target_id=w.id AND a.state='open') AS attention,
		EXISTS(SELECT 1 FROM artifacts a WHERE a.primary_followup_kind='work' AND a.primary_followup_ref=w.id
			AND a.management_mode='managed' AND a.hidden=0) AS managed,
		EXISTS(SELECT 1 FROM pending_events p WHERE p.target_kind='work' AND p.target=w.id AND p.state IN ('queued','parked')) AS pending,
		COALESCE(r.status,'') AS run_status, COALESCE(r.needs_review,0) AS needs_review,
		COALESCE(substr(r.error,1,300),'') AS run_error
	FROM work_items w LEFT JOIN missions m ON m.id=w.mission_id
	LEFT JOIN runs r ON r.id=(
		SELECT q.id FROM runs q WHERE q.target_kind='work' AND q.target=w.id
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
		ELSE 'unarranged' END AS reason
	FROM facts
), categorized AS (
	SELECT *, CASE reason
		WHEN 'run' THEN 'running' WHEN 'reconcile' THEN 'reconcile'
		WHEN 'queued_run' THEN 'queued' WHEN 'pending' THEN 'queued'
		WHEN 'schedule' THEN 'waiting' WHEN 'attention' THEN 'waiting' WHEN 'external' THEN 'waiting'
		ELSE 'other' END AS state
	FROM reasoned
) `

func readDeskSide(ctx context.Context, tx *sql.Tx, result *deskPage) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.plan_id, substr(coalesce(nullif(e.title,''), w.title, m.title, e.target_id),1,240),
			substr(e.expected_outcome,1,240), e.target_type, e.target_id, coalesce(w.status,''), count(*) OVER()
		FROM plan_entries e JOIN plans p ON p.id=e.plan_id
		LEFT JOIN work_items w ON e.target_type='work' AND w.id=e.target_id
		LEFT JOIN missions m ON e.target_type='mission' AND m.id=e.target_id
		WHERE e.status='committed' AND p.status='active' AND date('now') BETWEEN p.period_start AND p.period_end
			AND julianday(p.period_end)-julianday(p.period_start)=6
		ORDER BY e.focus_order,e.created_at,e.id LIMIT 3`)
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
	return tx.QueryRowContext(ctx, `
		SELECT
			(SELECT count(*) FROM attentions WHERE state='open'),
			(SELECT count(*) FROM runs WHERE status IN ('starting','running')),
			(SELECT count(*) FROM runs WHERE status='queued') + (
				SELECT count(DISTINCT CASE WHEN p.preferred_run='' THEN 'pending:' || p.id ELSE 'run:' || p.preferred_run END)
				FROM pending_events p WHERE p.state IN ('queued','parked') AND NOT EXISTS (
					SELECT 1 FROM runs q WHERE q.id=p.preferred_run AND q.status='queued'
				)
			),
			(SELECT count(*) FROM runs WHERE status='unknown' OR needs_review),
			coalesce((SELECT max(last_dispatch_at) FROM schedules WHERE role='manager'),''),
			coalesce((SELECT min(nullif(next_due_at,'')) FROM schedules WHERE role='manager' AND state='active'),'')
	`).Scan(&result.AttentionCount, &result.Operations.Active, &result.Operations.Queued, &result.Operations.Reconcile,
		&result.Operations.LastDispatch, &result.Operations.NextDueAt)
}
