package platform

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
)

type objectSummary struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
	Time    string `json:"updated_at,omitempty"`
}

var overviewGroups = []string{"missions", "plans", "focus", "work", "artifacts", "runs", "schedules", "attentions", "highlights"}

// Overview provides a bounded summary of current responsibilities and execution.
func Overview(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	limit, err := pageLimit(r.URL.Query().Get("limit"), 10)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_limit", err.Error())
		return
	}
	data, err := readOverview(r.Context(), db, limit)
	if err != nil {
		slog.ErrorContext(r.Context(), "read overview", "error", err)
		Error(w, http.StatusInternalServerError, "overview_unavailable", "could not read overview")
		return
	}
	JSON(w, http.StatusOK, data)
}

func readOverview(ctx context.Context, db *sql.DB, limit int) (map[string]any, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	counts := make(map[string]int, len(overviewGroups))
	groups := make(map[string][]objectSummary, len(overviewGroups))
	for _, name := range overviewGroups {
		counts[name] = 0
		groups[name] = make([]objectSummary, 0)
	}
	rows, err := tx.QueryContext(ctx, overviewQuery, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item objectSummary
		var group string
		var total int
		err := rows.Scan(&group, &item.Kind, &item.ID, &item.Title, &item.Status, &item.Summary, &item.Time, &total)
		if err != nil {
			return nil, err
		}
		counts[group] = total
		groups[group] = append(groups[group], item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	recent, err := tx.QueryContext(ctx, `SELECT id, kind, object_id, summary, actor, created_at FROM activity ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer recent.Close()
	activity, err := readActivityRows(recent, false)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	result := make(map[string]any, len(groups)+2)
	for name, items := range groups {
		result[name] = items
	}
	result["counts"] = counts
	result["activity"] = activity
	return result, nil
}

var overviewQuery = `WITH objects(group_name, kind, id, title, status, summary, time, sort_order) AS (
  SELECT 'missions', 'mission', id, title, status, objective, updated_at, 0 FROM missions WHERE status IN ('open', 'active')
  UNION ALL SELECT 'plans', 'plan', id, title, status, summary_md, updated_at, 0 FROM plans
    WHERE status = 'active' AND date('now') BETWEEN period_start AND period_end
  UNION ALL SELECT 'focus', 'plan_entry', e.id, e.title, e.status, e.expected_outcome, e.updated_at, e.focus_order
    FROM plan_entries e JOIN plans p ON e.plan_id = p.id
    WHERE e.status = 'committed' AND p.status = 'active' AND date('now') BETWEEN p.period_start AND p.period_end
  UNION ALL SELECT 'work', 'work', id, title, status, outcome, updated_at, 0 FROM work_items WHERE status IN ('backlog', 'open', 'paused')
  UNION ALL SELECT 'artifacts', 'artifact', id, title, sync_status, uri, updated_at, 0 FROM artifacts a
    WHERE hidden = 0 AND (` + SCMEffectiveMergeSQL("a") + `) NOT IN ('merged', 'closed', 'abandoned')
  UNION ALL SELECT 'runs', 'run', id, target, status, role, updated_at, 0 FROM runs
    WHERE ` + RunLocationSQL("runs") + `='' AND status IN ('queued', 'starting', 'running', 'unknown')
  UNION ALL SELECT 'schedules', 'schedule', id, target, state, prompt, next_due_at, 0 FROM schedules WHERE state = 'active'
  UNION ALL SELECT 'attentions', 'attention', id, question, state, context, updated_at, 0 FROM attentions WHERE state = 'open'
  UNION ALL SELECT 'highlights', 'update', id, summary, kind, '', created_at, 0 FROM updates WHERE kind IN ('highlight','result')
  UNION ALL SELECT 'highlights','work',object_id,summary,'done','',created_at,0 FROM activity WHERE ` + WorkCompletionSQL + `
), ranked AS (
  SELECT group_name, kind, id, title, status, summary, time,
    COUNT(*) OVER (PARTITION BY group_name) AS total,
    ROW_NUMBER() OVER (PARTITION BY group_name ORDER BY sort_order,
      CASE WHEN group_name = 'schedules' THEN julianday(time) END ASC,
      CASE WHEN group_name != 'schedules' THEN julianday(time) END DESC, id DESC) AS position
  FROM objects
)
SELECT group_name, kind, id, COALESCE(substr(title, 1, 240), ''), COALESCE(status, ''),
  COALESCE(substr(summary, 1, 240), ''), COALESCE(time, ''), total
FROM ranked WHERE position <= ? ORDER BY group_name, position`
