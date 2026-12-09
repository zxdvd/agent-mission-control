package managerchat

import "github.com/zxdvd/agent-mission-control/internal/execution"

// The terminal event is written only from processEnded. Verify its actual input,
// accepted item and originating ACP binding both at enqueue and consumption.
const AssignmentFailureMigration = `-- +goose Up
CREATE VIEW manager_current_assignment_failure AS
 SELECT f.source_key,t.id AS original_turn,t.request_json AS original,b.session_id,w.id AS work,w.revision,r.id AS run
 FROM events f
 JOIN pending_events p ON p.id=json_extract(f.payload,'$.input') AND p.state='claimed'
 JOIN events src ON src.id=p.event_id AND NOT src.retired AND src.kind IN ('manager_chat.work','manager_chat.revision')
 JOIN manager_requested_assignment_returns a ON a.original_turn=json_extract(f.payload,'$.original_turn') AND a.source_key=src.source_key AND a.work=p.target AND a.run=json_extract(f.payload,'$.run')
 JOIN manager_chat_turns t ON t.id=a.original_turn
 JOIN manager_chat_acp_prompts origin ON origin.turn_id=t.id
 JOIN manager_chat_acp_session b ON b.singleton=1 AND b.session_id=origin.session_id
 JOIN run_inputs owned ON owned.pending_id=p.id AND owned.run_id=a.run
 JOIN runs r ON r.id=owned.run_id AND r.role='worker' AND r.target_kind='work' AND r.target=p.target
 JOIN work_items w ON w.id=a.work AND p.target_kind='work' AND r.scope=p.scope AND p.scope='work:'||w.id
 WHERE f.kind='manager_chat.work_result' AND NOT f.retired
 AND f.source_key='` + execution.GlobalAssignmentFailurePrefix + `'||p.id||'/'||r.id||'/'||r.attempt
 AND r.status='failed' AND NOT r.manual_hold AND r.attempt=json_extract(f.payload,'$.attempt')
 AND r.ended_at<>'' AND r.ended_at=json_extract(f.payload,'$.failure.ended_at');

-- +goose StatementBegin
CREATE TRIGGER manager_failed_assignment_inbox AFTER INSERT ON events
WHEN NEW.kind='manager_chat.work_result' AND NEW.source_key GLOB '` + execution.GlobalAssignmentFailurePrefix + `*'
BEGIN
 INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 SELECT 'MC_'||substr(NEW.id,3),NEW.source_key,json_object('request_id',NEW.source_key,'text',message),
 message,'queued',NEW.observed_at,NEW.observed_at
 FROM (SELECT '原委托 Work '||work||' 的 Worker '||run||' 已结束，本次执行失败。' AS message
       FROM manager_current_assignment_failure WHERE source_key=NEW.source_key);
END;
-- +goose StatementEnd
`
