package managerchat

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// UnreadMigration records per-item receipts in the operator's workspace.
const UnreadMigration = `-- +goose Up
CREATE TABLE manager_chat_read_receipts (id TEXT PRIMARY KEY);
CREATE INDEX manager_chat_work_turn_idx ON manager_chat_turns(work_id, sequence DESC) WHERE work_id<>'';
INSERT INTO manager_chat_read_receipts(id)
	SELECT 'run_finished.'||r.id||'.'||r.attempt FROM runs r
	WHERE r.status='finished' AND r.target_kind='work' AND r.role='worker'
	AND EXISTS (SELECT 1 FROM manager_chat_turns t WHERE t.work_id<>'' AND t.work_id=r.target);
`

type unreadItem struct {
	ID       string `json:"id"`
	TurnID   string `json:"turn_id"`
	Kind     string `json:"kind"`
	ObjectID string `json:"object_id,omitempty"`
}

const unreadCandidates = `WITH latest_work_turns AS (
	SELECT work_id, MAX(sequence) AS sequence FROM manager_chat_turns WHERE work_id<>'' AND ` + detailWorkSQL + `='' GROUP BY work_id
), linked_work AS (
	SELECT t.id, t.sequence, t.work_id, t.blocking_run_id, (
		SELECT r.id FROM runs r WHERE r.scope='work:'||t.work_id AND r.target_kind='work' AND r.target=t.work_id AND r.role='worker'
		AND r.profile<>'` + platform.MergeCheckProfile + `'
		ORDER BY r.created_at DESC,(r.id=t.run_id) DESC,r.id DESC LIMIT 1
	) AS current_run_id
	FROM latest_work_turns l JOIN manager_chat_turns t ON t.sequence=l.sequence
), open_questions AS (
	SELECT a.id, a.target_id, a.created_at, (
		SELECT MAX(id) FROM activity WHERE object_id=a.id AND kind='attention.reopened'
	) AS reopened_id FROM attentions a WHERE a.state='open' AND a.target_type='work'
), unread_candidates AS (
	SELECT 'attention.'||a.id||'.'||COALESCE(a.reopened_id,0) AS id,
		t.id AS turn_id, 'attention' AS kind, a.id AS object_id,
		COALESCE((SELECT created_at FROM activity WHERE id=a.reopened_id),a.created_at) AS happened_at, t.sequence
	FROM open_questions a JOIN linked_work t ON t.work_id=a.target_id
	UNION ALL
	SELECT 'run_review.'||r.id||'.'||r.attempt, t.id,'run_review',r.id,r.updated_at,t.sequence
	FROM linked_work t JOIN runs r ON r.id=t.current_run_id OR r.id=t.blocking_run_id
	WHERE r.needs_review OR r.status='unknown'
	UNION ALL
	SELECT 'run_finished.'||r.id||'.'||r.attempt, t.id,'run_finished',r.id,COALESCE(NULLIF(r.ended_at,''),r.updated_at),t.sequence
	FROM linked_work t JOIN runs r ON r.id=t.current_run_id
	WHERE r.status='finished' AND NOT r.needs_review
	AND NOT EXISTS (SELECT 1 FROM schedules s WHERE s.id=r.handoff_schedule AND s.state='active' AND s.next_due_at<>'')
	AND NOT EXISTS (SELECT 1 FROM pending_events p WHERE p.id=r.handoff_pending AND p.state IN ('queued','claimed','parked'))
	AND NOT EXISTS (SELECT 1 FROM pending_events p WHERE r.handoff_schedule<>'' AND p.schedule_id=r.handoff_schedule AND p.state IN ('queued','claimed','parked'))
	AND NOT EXISTS (SELECT 1 FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id WHERE i.run_id=r.id AND p.state='queued')
	UNION ALL
	SELECT 'clarify.'||t.id||'.'||t.attempt, t.id,'clarify','',t.updated_at,t.sequence
	FROM manager_chat_turns t
	WHERE t.sequence=(SELECT MAX(sequence) FROM manager_chat_turns WHERE ` + detailWorkSQL + `='') AND t.state='answered' AND t.decision='clarify'
	UNION ALL
	SELECT 'chat_failed.'||t.id||'.'||t.attempt, t.id,'chat_failed','',t.updated_at,t.sequence
	FROM manager_chat_turns t
	WHERE t.sequence=(SELECT MAX(sequence) FROM manager_chat_turns WHERE ` + detailWorkSQL + `='') AND t.state='failed'
) `

func (s *Service) unread(w http.ResponseWriter, r *http.Request) {
	var item unreadItem
	err := s.db.QueryRowContext(r.Context(), unreadCandidates+`
		SELECT c.id,c.turn_id,c.kind,c.object_id FROM unread_candidates c
		WHERE NOT EXISTS(SELECT 1 FROM manager_chat_read_receipts receipt WHERE receipt.id=c.id)
		ORDER BY julianday(c.happened_at) DESC,c.sequence DESC,c.id DESC LIMIT 1`).
		Scan(&item.ID, &item.TurnID, &item.Kind, &item.ObjectID)
	response := struct {
		Item *unreadItem `json:"item"`
	}{}
	if err == nil {
		response.Item = &item
	} else if !errors.Is(err, sql.ErrNoRows) {
		chatError(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, response)
}

func (s *Service) readUnread(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !requestIDPattern.MatchString(id) {
		platform.Error(w, http.StatusBadRequest, "invalid_unread_id", "Chat unread item ID is invalid.")
		return
	}
	_, err := s.db.ExecContext(r.Context(), unreadCandidates+`
		INSERT OR IGNORE INTO manager_chat_read_receipts(id) SELECT id FROM unread_candidates WHERE id=?`, id)
	if err != nil {
		chatError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
