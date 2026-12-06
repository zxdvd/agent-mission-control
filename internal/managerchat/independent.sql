-- +goose Up
-- Reuse the committed action receipt. Each array position owns the input created
-- in that same transaction. Single delegations keep their original event key.
CREATE INDEX manager_chat_independent_turns ON manager_chat_turns(id) WHERE decision='delegate_work';
CREATE VIEW manager_chat_user_dispatches AS
 SELECT t.id AS original_turn,t.work_id,t.run_id,'manager-chat:'||t.id AS source_key
 FROM manager_chat_turns t
 WHERE t.run_id<>'' AND (t.state='dispatched' OR (t.state='answered' AND t.disposition='waiting_previous_attempt'))
 AND json_extract(t.request_json,'$.origin') IN ('web','private')
 UNION ALL
 SELECT t.id,j.value->>'work_id',j.value->>'run_id','manager-chat:'||t.id||'/'||(j.key+1)
 FROM manager_chat_turns t JOIN manager_chat_domain_receipts d ON d.turn_id=t.id AND d.state='finished'
 JOIN json_each(d.action_json,'$.assignments') j
 WHERE t.state='dispatched' AND t.decision='delegate_work' AND (j.value->>'run_id') IS NOT NULL
 AND json_extract(t.request_json,'$.origin') IN ('web','private');

CREATE VIEW manager_chat_result_dispatches AS
 SELECT d.*,d.original_turn AS sender FROM manager_chat_user_dispatches d
 UNION ALL
 SELECT d.original_turn,d.work_id,t.run_id,'manager-chat:'||t.id,t.id
 FROM manager_chat_user_dispatches d JOIN manager_work_result_stages s ON s.original_turn=d.original_turn AND s.work=d.work_id
 JOIN manager_chat_turns t ON t.id=s.consumed_by AND t.work_id=d.work_id AND t.state='dispatched'
 AND t.request_id GLOB 'global-work-result/*' AND t.decision='continue_work';

DROP VIEW manager_current_work_result;
CREATE VIEW manager_current_work_result AS
 SELECT result.source_key,t.id AS original_turn,t.request_json AS original,prompt.session_id,w.id AS work,w.revision,r.id AS run
 FROM events result
 JOIN pending_events p ON p.id=json_extract(result.payload,'$.input')
 JOIN events src ON src.id=p.event_id
 JOIN manager_chat_result_dispatches d ON d.source_key=src.source_key AND d.work_id=p.target AND d.run_id=json_extract(result.payload,'$.run')
 JOIN manager_chat_turns t ON t.id=d.original_turn
 JOIN manager_chat_acp_prompts prompt ON prompt.turn_id=t.id
 JOIN manager_chat_acp_prompts sent ON sent.turn_id=d.sender AND sent.session_id=prompt.session_id
 JOIN manager_chat_acp_session binding ON binding.singleton=1 AND binding.session_id=prompt.session_id
 JOIN runs r ON r.id=d.run_id
 JOIN run_inputs owned ON owned.run_id=r.id AND owned.pending_id=p.id
 JOIN work_items w ON w.id=d.work_id AND w.id=r.target
 JOIN continuations c ON c.scope=p.scope AND c.run_id=r.id AND c.updated_at=w.updated_at
 WHERE result.kind='manager_chat.work_result' AND NOT result.retired AND result.source_key='global-work-result/'||p.id
 AND src.kind IN ('manager_chat.work','manager_chat.revision') AND NOT src.retired
