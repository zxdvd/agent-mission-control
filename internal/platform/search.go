package platform

import (
	"database/sql"
	"encoding/base64"
	"log/slog"
	"net/http"
	"regexp"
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
	rows, err := db.QueryContext(r.Context(), searchQuery, sql.Named("kind", kind), sql.Named("lastKind", lastKind),
		sql.Named("lastID", lastID), sql.Named("pattern", pattern), sql.Named("term", term),
		sql.Named("iid", GitLabMRQueryIID(term)), sql.Named("reference", WorkIdentifierQuery(term)), sql.Named("lim", limit+1))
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

var gitLabMRMarker = regexp.MustCompile(`^!0*([1-9][0-9]*)$`)

// GitLabMRQueryIID recognizes a complete, repository-unqualified GitLab MR marker.
func GitLabMRQueryIID(term string) string {
	if match := gitLabMRMarker.FindStringSubmatch(strings.TrimSpace(term)); match != nil {
		return match[1]
	}
	return ""
}

// GitLabMRMatchSQL matches the provider's project-scoped IID, or the normalized
// MR URL for records awaiting provider identity. Both placeholders bind the same IID.
func GitLabMRMatchSQL(parameter string) string {
	return `a.kind='gitlab_mr' AND CASE WHEN a.canonical_key GLOB 'gitlab:*'
		THEN a.canonical_key GLOB ('gitlab:*!' || ` + parameter + `)
		ELSE a.uri GLOB ('*/-/merge_requests/' || ` + parameter + `) END`
}

// WorkSearchTextSQL includes the saved handoff and notes that commonly carry external ticket IDs.
const WorkSearchTextSQL = `w.title || ' ' || w.outcome || ' ' || w.context_md || ' ' || w.continuation_md || ' ' || w.acceptance_md || ' ' || w.health_reason || ' ' || w.phase || ' ' || w.id || ' ' || coalesce((SELECT group_concat(note,' ') FROM artifact_links WHERE work_id=w.id),'') || ' ' || coalesce((SELECT group_concat(summary,' ') FROM updates WHERE target_type='work' AND target_id=w.id),'') || ' ' || coalesce((SELECT title FROM missions WHERE id=w.mission_id),'')`

var searchQuery = `WITH objects(kind, id, title, status, summary, time) AS (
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
 , ranked AS (
  SELECT *, CASE WHEN id=:term COLLATE NOCASE THEN 0 WHEN kind IN ('mission','work') AND title=:term COLLATE NOCASE THEN 1
    WHEN kind='mission' THEN 2 WHEN kind='work' THEN 3 WHEN title=:term COLLATE NOCASE THEN 4 ELSE 5 END AS priority
  FROM objects WHERE (:kind='' OR kind=:kind)
)
SELECT kind, id, COALESCE(substr(title, 1, 240), ''), COALESCE(status, ''),
  COALESCE(substr(summary, 1, 240), ''), COALESCE(time, '')
FROM ranked WHERE (:lastKind='' OR (priority,kind,id)>(coalesce((SELECT priority FROM ranked WHERE kind=:lastKind AND id=:lastID),5),:lastKind,:lastID))
  AND CASE WHEN :iid<>'' THEN kind='artifact' AND id IN (
    SELECT a.id FROM artifacts a WHERE ` + GitLabMRMatchSQL(":iid") + `
  ) ELSE (
    id=:term COLLATE NOCASE
    OR ((kind<>'work' OR :reference='') AND (id LIKE :pattern ESCAPE '\' OR title LIKE :pattern ESCAPE '\' OR summary LIKE :pattern ESCAPE '\'))
    OR (kind='work' AND EXISTS(SELECT 1 FROM work_items w WHERE w.id=ranked.id AND (
      (:reference='' AND (` + WorkSearchTextSQL + `) LIKE :pattern ESCAPE '\')
      OR (:reference<>'' AND ` + WorkIdentifierMatchSQL(":reference") + `)
    )))
  ) END
ORDER BY priority,kind,id LIMIT :lim`
