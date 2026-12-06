package execution

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const originManager = "origin_manager"

// A time edit can change when this review fires. It cannot change who will review
// which Work, select a runner, or turn the one-time delegation into a recurrence.
func prepareOriginReview(ctx context.Context, tx *sql.Tx, s *Schedule, c scheduleChange, created bool, now time.Time) (bool, error) {
	if (c.ReviewBy != nil && (*c.ReviewBy != originManager || !created)) || c.Every != nil || c.Cron != nil ||
		c.WhenGitLabMerged != nil || c.WhenGerritMerged != nil || c.Skill != nil || c.Prompt != nil ||
		c.Role != nil || c.Profile != nil || c.SessionID != nil || c.CWD != nil || c.ProjectID != nil ||
		c.Model != nil || c.ModelPreset != nil || c.ModelEffort != nil || c.ModelRole != nil || c.ModelLocked != nil || c.ModelReason != nil {
		return false, invalid("an origin Manager review accepts a Work and one at/after time")
	}
	if !created && (c.Target != nil && *c.Target != s.Target || c.TargetKind != nil && *c.TargetKind != s.TargetKind) {
		return false, invalid("an origin review belongs to its original Work")
	}
	if !created && c.modelAuthority.runID != "" {
		return false, conflict("an execution cannot change an origin Manager review")
	}
	wasCompleted := s.State == "completed"
	changed, err := applyScheduleChange(s, c, now)
	if err != nil {
		return false, err
	}
	if s.TargetKind != "work" || s.Target == "" || (s.TimingKind != "at" && s.TimingKind != "after") {
		return false, invalid("specify the original Work and one at/after time")
	}
	if wasCompleted && s.State == "completed" && s.NextDueAt != "" {
		s.State = "active"
	}
	s.ReviewBy = originManager
	// Ordinary operator controls can pause, cancel or move an existing time.
	// A chat action that arms a time must still come from a real user turn
	// in the same native session. A background receipt is not such a turn.
	armsTime := c.At != nil || c.After != nil || c.Timezone != nil || (c.State != nil && *c.State == "active")
	if !created && (!armsTime || platform.Actor(ctx) == "") {
		return changed, nil
	}
	if c.RequestID == "" || platform.Actor(ctx) != "manager-chat:"+c.RequestID || c.modelAuthority.runID != "" {
		return false, conflict("an origin review requires the current global user conversation")
	}
	var project string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(w.mission_id,'') FROM manager_chat_turns t
	JOIN manager_chat_acp_prompts p ON p.turn_id=t.id
	JOIN manager_chat_acp_session b ON b.session_id=p.session_id AND b.singleton=1
	JOIN work_items w ON w.id=? AND w.status='open'
	WHERE t.id=? AND t.state='thinking' AND json_extract(t.request_json,'$.origin') IN ('web','private')
	AND coalesce(json_extract(t.request_json,'$.detail_work_id'),'')=''
	AND (? OR EXISTS(SELECT 1 FROM events arm JOIN manager_chat_acp_prompts original
	  ON original.turn_id=json_extract(arm.payload,'$.turn') AND original.session_id=p.session_id
	  WHERE arm.source_key='origin-review:'||?))`, s.Target, c.RequestID, created, s.ID).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return false, conflict("the original global conversation or Work is unavailable")
	}
	if err != nil {
		return false, err
	}
	if !created {
		return changed, nil
	}
	s.Role = "manager"
	_, _, err = insertEvent(ctx, tx, "origin-review:"+s.ID, "manager_chat.review_armed", "", marshal(map[string]string{"turn": c.RequestID, "work": s.Target, "project": project}), false, stamp(now))
	return true, err
}

// The due event and the completed schedule commit together. Its inbox trigger
// sees the completed occurrence. This branch never creates an execution input.
func fireOriginReview(ctx context.Context, tx *sql.Tx, s Schedule, key, now string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE schedules SET state='completed',next_due_at='',last_dispatch_at=?,updated_at=? WHERE id=? AND revision=?", now, now, s.ID, s.Revision); err != nil {
		return err
	}
	_, created, err := insertEvent(ctx, tx, "global-schedule/"+key, "manager_chat.review_due", "", marshal(map[string]any{"schedule_id": s.ID, "revision": s.Revision, "planned_at": s.NextDueAt}), false, now)
	if err != nil || !created {
		return err
	}
	return platform.Activity(ctx, tx, "schedule.due", s.ID, "Original Manager review time reached")
}
