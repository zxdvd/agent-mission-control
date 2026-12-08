-- +goose Up
-- The accepted input, rather than the active Run returned at dispatch, owns
-- provenance. A reused or mixed Run inherits every input it actually receives.
CREATE VIEW feishu_digest_run_inputs(run_id,pending_id) AS
 SELECT run_id,pending_id FROM run_inputs
 UNION ALL
 SELECT p.preferred_run,p.id FROM pending_events p
 WHERE p.preferred_run<>'' AND p.state IN ('queued','claimed','parked')
 AND NOT EXISTS(SELECT 1 FROM run_inputs i WHERE i.pending_id=p.id);

CREATE VIEW feishu_digest_input_actors(id,actor) AS
 SELECT p.id,coalesce(a.value,
   json_extract(e.payload,'$.manager_return.parent_run_id'),
   json_extract(nullif(p.model_selection,''),'$.selected_by_run_id'),
   (SELECT q.actor FROM activity q WHERE q.kind='run.queued' AND 'manual:'||q.object_id=e.source_key
     AND q.object_id=substr(e.source_key,8) LIMIT 1),'unattributed-manual')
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

-- Internal result turns also act on behalf of their triggering input. All
-- edges are durable IDs. Neither Work membership nor a shared session is an edge.
CREATE VIEW feishu_digest_origin_edges(child,parent) AS
 SELECT i.run_id,a.actor FROM feishu_digest_run_inputs i JOIN feishu_digest_input_actors a ON a.id=i.pending_id
 UNION ALL
 SELECT 'manager-chat:'||t.id,'manager-chat:'||json_extract(t.request_json,'$.reply_to_turn') FROM manager_chat_turns t
 WHERE json_extract(t.request_json,'$.reply_to_turn') IS NOT NULL
 UNION ALL
 SELECT 'manager-chat:'||t.id,json_extract(e.payload,'$.run') FROM manager_chat_turns t
 JOIN events e ON e.source_key=t.request_id WHERE e.kind='manager_chat.work_result'
 UNION ALL
 SELECT 'manager-chat:'||t.id,json_extract(e.payload,'$.run_id') FROM manager_chat_turns t
 JOIN events e ON e.source_key=t.request_id WHERE e.kind='manager.project_failed'
 UNION ALL
 SELECT 'manager-chat:'||t.id,'manager-chat:'||json_extract(arm.payload,'$.turn') FROM manager_chat_turns t
 JOIN events due ON due.source_key=t.request_id AND due.kind='manager_chat.review_due'
 JOIN events arm ON arm.source_key='origin-review:'||json_extract(due.payload,'$.schedule_id')
 WHERE arm.kind='manager_chat.review_armed';

CREATE VIEW feishu_digest_private(actor) AS
 WITH RECURSIVE private(actor) AS (
  SELECT 'unattributed-manual'
  UNION
  SELECT 'manager-chat:'||t.id FROM manager_chat_turns t
  WHERE json_extract(t.request_json,'$.origin')='web'
  OR (json_extract(t.request_json,'$.origin') IS NULL
      AND NOT EXISTS(SELECT 1 FROM feishu_inbox i WHERE i.turn_id=t.id)
      AND NOT EXISTS(SELECT 1 FROM events e WHERE e.source_key=t.request_id
          AND e.kind IN ('manager_chat.work_result','manager.project_failed','manager_chat.review_due')))
  UNION
  SELECT e.child FROM private p JOIN feishu_digest_origin_edges e ON e.parent=p.actor
 )
 SELECT actor FROM private;

DROP VIEW feishu_digest_chat;
CREATE VIEW feishu_digest_chat(source,revision,work_id,priority,label,detail) AS
 SELECT t.id,t.attempt,t.work_id,
   CASE WHEN t.state='failed' OR t.decision='clarify' OR d.state='pending' THEN 0 ELSE 1 END,
   CASE WHEN t.state='failed' THEN 'Manager 对话失败' WHEN d.state='pending' THEN 'Manager 等你确认' WHEN t.decision='clarify' THEN 'Manager 等你回复' ELSE 'Manager 回复' END,
   CASE WHEN t.state='failed' THEN t.error_message ELSE t.reply END
 FROM manager_chat_turns t LEFT JOIN manager_chat_domain_receipts d ON d.turn_id=t.id
 WHERE t.state IN ('answered','failed','dispatched') AND d.consumed_by IS NULL
 AND coalesce(json_extract(d.action_json,'$.name'),'') NOT IN ('get_group_plan','save_group_plan')
 AND NOT EXISTS(SELECT 1 FROM feishu_inbox i WHERE i.turn_id=t.id)
 AND 'manager-chat:'||t.id NOT IN (SELECT actor FROM feishu_digest_private);

DROP VIEW feishu_digest_run;
CREATE VIEW feishu_digest_run(source,revision,work_id,priority,label,detail) AS
 SELECT r.id,r.attempt,r.target,
   CASE WHEN r.status='finished' AND NOT r.needs_review THEN 1 ELSE 0 END,
   CASE WHEN r.needs_review OR r.status='unknown' THEN '执行待核对' WHEN r.status='failed' THEN '执行失败' ELSE '执行结果' END,
   CASE WHEN r.status='finished' AND json_valid(r.checkpoint) THEN coalesce(json_extract(r.checkpoint,'$.summary'),'') ELSE r.error END
 FROM runs r WHERE r.target_kind='work' AND (r.needs_review OR r.status IN ('unknown','failed') OR (r.status='finished'
   AND NOT EXISTS(SELECT 1 FROM pending_events e WHERE (e.id=r.handoff_pending OR (r.handoff_schedule<>'' AND e.schedule_id=r.handoff_schedule)) AND e.state IN ('queued','claimed','parked'))
   AND NOT EXISTS(SELECT 1 FROM schedules s WHERE s.id=r.handoff_schedule AND s.state='active' AND s.next_due_at<>'')))
 AND r.id NOT IN (SELECT actor FROM feishu_digest_private);

DROP VIEW feishu_digest_update;
CREATE VIEW feishu_digest_update(source,revision,work_id,priority,label,detail) AS
 SELECT u.id,1,CASE WHEN u.target_type='work' THEN u.target_id ELSE '' END,
   1,CASE WHEN u.kind='result' THEN '交付结果' ELSE '重要更新' END,u.summary
 FROM updates u WHERE u.kind IN ('result','highlight')
 AND NOT EXISTS(SELECT 1 FROM feishu_worker_results part WHERE part.id=u.id)
 AND NOT EXISTS(SELECT 1 FROM feishu_digest_private p WHERE p.actor IN (u.actor,u.run_id));
