-- +goose Up
ALTER TABLE manager_work_result_stages ADD COLUMN allow_later INTEGER NOT NULL DEFAULT 0;
ALTER TABLE manager_work_result_stages ADD COLUMN retained_by TEXT REFERENCES manager_chat_turns(id);
ALTER TABLE manager_work_result_stages ADD COLUMN retained_revision INTEGER;
ALTER TABLE manager_work_result_stages ADD COLUMN resumed_by TEXT REFERENCES manager_chat_turns(id);
ALTER TABLE manager_work_result_stages ADD COLUMN resumed_run TEXT REFERENCES runs(id);
-- Empty for an uninterrupted chain. After a later pickup, its stable stage id
-- identifies the new delivery; immediate descendants inherit it.
ALTER TABLE manager_work_result_stages ADD COLUMN delivery_stage TEXT NOT NULL DEFAULT '';
CREATE INDEX manager_retained_stages ON manager_work_result_stages(retained_by) WHERE retained_by IS NOT NULL AND resumed_by IS NULL;
CREATE INDEX manager_resumed_stage_origins ON manager_work_result_stages(original_turn) WHERE resumed_by IS NOT NULL;
CREATE INDEX manager_stage_origin_delivery ON manager_work_result_stages(original_turn,work,delivery_stage);

DROP VIEW manager_chat_result_dispatches;
CREATE VIEW manager_chat_result_dispatches AS
 SELECT d.*,d.original_turn AS sender,'' AS delivery_stage FROM manager_chat_user_dispatches d
 UNION ALL
 SELECT d.original_turn,d.work_id,t.run_id,'manager-chat:'||t.id,t.id,s.delivery_stage
 FROM manager_chat_user_dispatches d JOIN manager_work_result_stages s ON s.original_turn=d.original_turn AND s.work=d.work_id
 JOIN manager_chat_turns t ON t.id=s.consumed_by AND t.work_id=d.work_id AND t.state='dispatched'
 AND t.request_id GLOB 'global-work-result/*' AND t.decision='continue_work'
 UNION ALL
 SELECT s.original_turn,s.work,s.resumed_run,'manager-chat:'||s.id,s.resumed_by,s.id
 FROM manager_work_result_stages s WHERE s.resumed_run IS NOT NULL;

CREATE VIEW manager_available_deferred_stages AS
 SELECT s.id,s.original_turn,s.work,s.instruction,s.require_prior_session,f.run,f.session_id,
        json_extract(f.original,'$.origin') AS origin
 FROM manager_work_result_stages s INDEXED BY manager_retained_stages CROSS JOIN manager_chat_turns retained ON retained.id=s.retained_by
 JOIN manager_current_work_result f ON f.source_key=retained.request_id AND f.original_turn=s.original_turn
   AND f.work=s.work AND f.revision=s.retained_revision
 WHERE s.allow_later AND s.retained_by IS NOT NULL AND s.resumed_by IS NULL AND s.consumed_by IS NULL
 AND retained.state='answered' AND retained.decision='reply';

-- Only the last actual dispatch in each uninterrupted segment supplies its receipt.
CREATE VIEW manager_deferred_delivery_inputs AS
 SELECT root.original_turn,root.work AS work_id,root.id AS delivery_stage,p.id AS pending_id
 FROM manager_work_result_stages root
 JOIN events src ON src.source_key='manager-chat:'||coalesce((
    SELECT s.consumed_by FROM manager_work_result_stages s JOIN manager_chat_turns t ON t.id=s.consumed_by
    WHERE s.original_turn=root.original_turn AND s.work=root.work AND s.delivery_stage=root.id AND t.state='dispatched'
    ORDER BY t.sequence DESC LIMIT 1),root.id)
 JOIN pending_events p ON p.event_id=src.id AND p.target=root.work AND p.scope='work:'||root.work
 WHERE root.resumed_by IS NOT NULL;
