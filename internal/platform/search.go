package platform

import (
	"database/sql"
	"encoding/base64"
	"log/slog"
	"net/http"
	"slices"
	"strings"
)

var searchKinds = []string{"mission", "plan", "work", "artifact", "verification", "run", "schedule", "attention", "update"}

func search(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	query := r.URL.Query()
	limit, err := pageLimit(query.Get("limit"), 30)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_limit", err.Error())
		return
	}
	kind := query.Get("kind")
	if kind != "" && !slices.Contains(searchKinds, kind) {
		Error(w, http.StatusBadRequest, "invalid_kind", "kind must be one of "+strings.Join(searchKinds, ", "))
		return
	}
	var lastKind, lastID string
	if cursor := query.Get("cursor"); cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		var ok bool
		lastKind, lastID, ok = strings.Cut(string(decoded), "\x00")
		if err != nil || !ok || !slices.Contains(searchKinds, lastKind) || lastID == "" {
			Error(w, http.StatusBadRequest, "invalid_cursor", "search cursor is invalid")
			return
		}
	}
	term := strings.TrimSpace(query.Get("q"))
	if len(term) > 512 {
		Error(w, http.StatusBadRequest, "invalid_query", "q exceeds 512 bytes")
		return
	}
	pattern := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(term) + "%"
	rows, err := db.QueryContext(r.Context(), searchQuery, kind, kind, lastKind, lastID, pattern, pattern, pattern, limit+1)
	if err != nil {
		slog.ErrorContext(r.Context(), "search objects", "error", err)
		Error(w, http.StatusInternalServerError, "search_unavailable", "could not search objects")
		return
	}
	defer rows.Close()
	items := make([]objectSummary, 0)
	for rows.Next() {
		var object objectSummary
		if err := rows.Scan(&object.Kind, &object.ID, &object.Title, &object.Status, &object.Summary, &object.Time); err != nil {
			Error(w, http.StatusInternalServerError, "search_unavailable", "could not search objects")
			return
		}
		items = append(items, object)
	}
	if err := rows.Err(); err != nil {
		Error(w, http.StatusInternalServerError, "search_unavailable", "could not search objects")
		return
	}
	var next string
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.Kind + "\x00" + last.ID))
	}
	JSON(w, http.StatusOK, page[objectSummary]{Items: items, NextCursor: next})
}

const searchQuery = `WITH objects(kind, id, title, status, summary, time) AS (
  SELECT 'mission', id, title, status, objective, updated_at FROM missions
  UNION ALL SELECT 'plan', id, title, status, summary_md, updated_at FROM plans
  UNION ALL SELECT 'work', id, title, status, outcome, updated_at FROM work_items
  UNION ALL SELECT 'artifact', id, title, sync_status, uri, updated_at FROM artifacts
  UNION ALL SELECT 'verification', id, subject_uri, verdict, summary, created_at FROM verifications
  UNION ALL SELECT 'run', id, target, status, role, updated_at FROM runs
  UNION ALL SELECT 'schedule', id, target, state, prompt, next_due_at FROM schedules
  UNION ALL SELECT 'attention', id, question, state, context, updated_at FROM attentions
  UNION ALL SELECT 'update', id, summary, kind, '', created_at FROM updates
)
SELECT kind, id, COALESCE(substr(title, 1, 240), ''), COALESCE(status, ''),
  COALESCE(substr(summary, 1, 240), ''), COALESCE(time, '')
FROM objects WHERE (? = '' OR kind = ?) AND (kind, id) > (?, ?)
  AND (id LIKE ? ESCAPE '\' OR title LIKE ? ESCAPE '\' OR summary LIKE ? ESCAPE '\')
ORDER BY kind, id LIMIT ?`
