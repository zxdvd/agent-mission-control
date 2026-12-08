-- +goose Up
-- A persisted model selection can have come from an earlier native session.
-- Only the input caller establishes its origin. Treat an unclaimed preferred
-- Run conservatively even if the input has since been withdrawn.
DROP VIEW feishu_digest_input_actors;
DROP VIEW feishu_digest_run_inputs;
CREATE VIEW feishu_digest_run_inputs(run_id,pending_id) AS
 SELECT run_id,pending_id FROM run_inputs
 UNION ALL
 SELECT p.preferred_run,p.id FROM pending_events p
 WHERE p.preferred_run<>''
 AND NOT EXISTS(SELECT 1 FROM run_inputs i WHERE i.pending_id=p.id);

CREATE VIEW feishu_digest_input_actors(id,actor) AS
 SELECT p.id,coalesce(a.value,
   json_extract(e.payload,'$.manager_return.parent_run_id'),
   (SELECT q.actor FROM activity q WHERE q.kind='run.queued' AND e.source_key='manual:'||q.object_id
     AND q.object_id=substr(e.source_key,8) LIMIT 1),
   CASE WHEN json_extract(nullif(p.model_selection,''),'$.source') IN ('role_default','explicit','explicit_model','inherited_lock')
        THEN json_extract(nullif(p.model_selection,''),'$.selected_by_run_id') END,'unattributed-manual')
 FROM pending_events p JOIN events e ON e.id=p.event_id
 LEFT JOIN json_each(e.payload,'$.input_actors') a
 WHERE e.kind='manual'
 UNION ALL
 SELECT p.id,coalesce('manager-chat:'||d.original_turn,e.source_key)
 FROM pending_events p JOIN events e ON e.id=p.event_id
 LEFT JOIN manager_chat_result_dispatches d ON d.source_key=e.source_key AND d.work_id=p.target
 WHERE e.kind IN ('manager_chat.work','manager_chat.revision')
 UNION ALL
 SELECT p.id,json_extract(e.payload,'$.parent_run_id') FROM pending_events p
 JOIN events e ON e.id=p.event_id WHERE e.kind='manager.delegation_result'
 UNION ALL
 SELECT p.id,json_extract(e.payload,'$.child_run_id') FROM pending_events p
 JOIN events e ON e.id=p.event_id WHERE e.kind='manager.delegation_result'
 UNION ALL
 SELECT p.id,q.actor FROM pending_events p JOIN activity q ON q.object_id=p.schedule_id
 WHERE p.schedule_id<>'' AND q.kind='schedule.created'
 UNION ALL
 SELECT p.id,r.id FROM pending_events p JOIN runs r ON r.handoff_schedule=p.schedule_id
 WHERE p.schedule_id<>'';
