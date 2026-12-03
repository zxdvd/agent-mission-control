-- +goose Up
-- Older abandoned attempts without receipts have no proof of rejection.
ALTER TABLE feishu_digests ADD COLUMN confirmed_rejection INTEGER NOT NULL DEFAULT 0;
CREATE INDEX feishu_digest_unknown_receipts ON feishu_digests(binding_id)
  WHERE abandoned AND first_attempt_at<>'' AND message_id='' AND NOT confirmed_rejection;

-- Both a pending key and a captured reply target look up the same source by ID.
CREATE VIEW feishu_digest_chat(source,revision,work_id,priority,label,detail) AS
  SELECT t.id,t.attempt,t.work_id,
    CASE WHEN t.state='failed' OR t.decision='clarify' OR d.state='pending' THEN 0 ELSE 1 END,
    CASE WHEN t.state='failed' THEN 'Manager 对话失败' WHEN d.state='pending' THEN 'Manager 等你确认' WHEN t.decision='clarify' THEN 'Manager 等你回复' ELSE 'Manager 回复' END,
    CASE WHEN t.state='failed' THEN t.error_message ELSE t.reply END
  FROM manager_chat_turns t LEFT JOIN manager_chat_domain_receipts d ON d.turn_id=t.id
  WHERE NOT EXISTS (SELECT 1 FROM feishu_inbox i WHERE i.turn_id=t.id) AND d.consumed_by IS NULL AND t.state IN ('answered','failed','dispatched');

CREATE VIEW feishu_digest_attention(source,revision,work_id,priority,label,detail) AS
  SELECT a.id,a.revision,CASE WHEN a.target_type='work' THEN a.target_id ELSE '' END,
    0,'待决定',a.question
  FROM attentions a WHERE a.state='open';

CREATE VIEW feishu_digest_run(source,revision,work_id,priority,label,detail) AS
  SELECT r.id,r.attempt,r.target,
    CASE WHEN r.status='finished' AND NOT r.needs_review THEN 1 ELSE 0 END,
    CASE WHEN r.needs_review OR r.status='unknown' THEN '执行待核对' WHEN r.status='failed' THEN '执行失败' ELSE '执行结果' END,
    CASE WHEN r.status='finished' AND json_valid(r.checkpoint) THEN COALESCE(json_extract(r.checkpoint,'$.summary'),'') ELSE r.error END
  FROM runs r WHERE r.target_kind='work' AND (r.needs_review OR r.status IN ('unknown','failed') OR (r.status='finished'
      AND NOT EXISTS(SELECT 1 FROM pending_events e WHERE (e.id=r.handoff_pending OR (r.handoff_schedule<>'' AND e.schedule_id=r.handoff_schedule)) AND e.state IN ('queued','claimed','parked'))
      AND NOT EXISTS(SELECT 1 FROM schedules s WHERE s.id=r.handoff_schedule AND s.state='active' AND s.next_due_at<>'')));

CREATE VIEW feishu_digest_update(source,revision,work_id,priority,label,detail) AS
  SELECT u.id,1,CASE WHEN u.target_type='work' THEN u.target_id ELSE '' END,
    1,CASE WHEN u.kind='result' THEN '交付结果' ELSE '重要更新' END,u.summary
  FROM updates u WHERE u.kind IN ('result','highlight');

CREATE VIEW feishu_digest_work(source,revision,work_id,priority,label,detail) AS
  SELECT w.id,w.revision,w.id,CASE WHEN w.status='done' THEN 1 ELSE 0 END,
    CASE WHEN w.status='done' THEN '工作已完成' ELSE '工作受阻' END,CASE WHEN w.status='done' THEN '' ELSE w.health_reason END
  FROM work_items w WHERE ((w.health='blocked' AND w.status='open') OR w.status='done');

CREATE VIEW feishu_digest_sources(kind,source,revision,work_id,priority,label,detail) AS
  SELECT 'chat',f.* FROM feishu_digest_chat f
  UNION ALL
  SELECT 'attention',f.* FROM feishu_digest_attention f
  UNION ALL
  SELECT 'run',f.* FROM feishu_digest_run f
  UNION ALL
  SELECT 'update',f.* FROM feishu_digest_update f
  UNION ALL
  SELECT 'work',f.* FROM feishu_digest_work f;

DROP VIEW feishu_digest_facts;
CREATE VIEW feishu_digest_facts(binding_id,seq,kind,source,revision,work_id,priority,label,detail) AS
  SELECT p.binding_id,p.seq,p.kind,f.* FROM feishu_digest_pending p
  CROSS JOIN feishu_digest_chat f WHERE p.kind='chat' AND f.source=p.source
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,f.* FROM feishu_digest_pending p
  CROSS JOIN feishu_digest_attention f WHERE p.kind='attention' AND f.source=p.source
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,f.* FROM feishu_digest_pending p
  CROSS JOIN feishu_digest_run f WHERE p.kind='run' AND f.source=p.source
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,f.* FROM feishu_digest_pending p
  CROSS JOIN feishu_digest_update f WHERE p.kind='update' AND f.source=p.source
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,f.* FROM feishu_digest_pending p
  CROSS JOIN feishu_digest_work f WHERE p.kind='work' AND f.source=p.source;
