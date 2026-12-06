package managerchat

import (
	"context"
	"slices"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// This projection is keyed by the immutable schedule occurrence. A revision
// change, cancellation or handover invalidates both a queued and an in-flight review.
const OriginReviewMigration = `-- +goose Up
CREATE VIEW manager_current_scheduled_review AS
 SELECT due.source_key, t.id AS original_turn,t.request_json AS original,p.session_id,
  w.id AS work,w.revision,'' AS run
 FROM events due
 JOIN schedules s ON s.id=json_extract(due.payload,'$.schedule_id')
 JOIN events arm ON arm.source_key='origin-review:'||s.id AND arm.kind='manager_chat.review_armed'
 JOIN manager_chat_turns t ON t.id=json_extract(arm.payload,'$.turn')
 JOIN manager_chat_acp_prompts p ON p.turn_id=t.id
 JOIN manager_chat_acp_session b ON b.singleton=1 AND b.session_id=p.session_id
 JOIN work_items w ON w.id=json_extract(arm.payload,'$.work') AND s.target_kind='work' AND s.target=w.id
 WHERE due.kind='manager_chat.review_due' AND NOT due.retired AND NOT arm.retired
 AND due.source_key='global-schedule/schedule:'||s.id||':'||s.revision||':'||json_extract(due.payload,'$.planned_at')
 AND s.state='completed' AND s.revision=json_extract(due.payload,'$.revision')
 AND json_extract(t.request_json,'$.origin') IN ('web','private') AND coalesce(json_extract(t.request_json,'$.detail_work_id'),'')=''
 AND w.status='open' AND coalesce(w.mission_id,'')=json_extract(arm.payload,'$.project')
 AND NOT EXISTS(SELECT 1 FROM activity a WHERE a.object_id=w.id AND a.kind IN ('work.started','work.completed') AND a.created_at>arm.observed_at)
 AND ` + platform.ManualStartSQL + `='' AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.target_kind='work' AND r.target=w.id AND r.manual_hold);
-- +goose StatementBegin
CREATE TRIGGER manager_scheduled_review_inbox AFTER INSERT ON events WHEN NEW.kind='manager_chat.review_due'
BEGIN
 INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 SELECT 'MC_'||substr(NEW.id,3),NEW.source_key,json_object('request_id',NEW.source_key,'text',message),
 message,'queued',NEW.observed_at,NEW.observed_at
 FROM (SELECT '约定复查 Work '||work||' 的时间已到。' AS message FROM manager_current_scheduled_review WHERE source_key=NEW.source_key);
END;
-- +goose StatementEnd
`

func (s *Service) explicitReviewWork(ctx context.Context, r Request, turn, work string) (bool, error) {
	if !s.config.GlobalACP || r.DetailWorkID != "" || (r.origin != "web" && r.origin != "private") {
		return false, nil
	}
	if r.origin == "private" {
		if s.config.PrivateReplies == nil {
			return false, nil
		}
		ok, err := s.config.PrivateReplies.AllowsReply(ctx, s.db, turn)
		if err != nil || !ok {
			return false, err
		}
	}
	target := Reference{Kind: "work", ID: work}
	if r.Focus != nil && *r.Focus == target {
		return true, nil
	}
	refs, err := readMessageReferences(ctx, s.db, r.Text)
	return slices.Contains(refs.Found, target), err
}
