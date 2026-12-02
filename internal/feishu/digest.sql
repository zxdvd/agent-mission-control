-- +goose Up
ALTER TABLE feishu_bindings ADD COLUMN digest_since TEXT NOT NULL DEFAULT '';
ALTER TABLE feishu_bindings ADD COLUMN digest_due TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX feishu_one_digest_group ON feishu_bindings((1)) WHERE digest_since<>'';
CREATE VIEW feishu_digest_group AS SELECT id FROM feishu_bindings
  WHERE digest_since<>'' AND enabled AND unbound_at='' AND chat_type='group';

-- A pending key is cheap to capture in the source transaction. Read its current
-- facts when the window closes so resolved questions and superseded states drop out.
CREATE TABLE feishu_digest_pending (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  binding_id TEXT NOT NULL REFERENCES feishu_bindings(id),
  kind TEXT NOT NULL,
  source TEXT NOT NULL,
  UNIQUE(binding_id,kind,source)
);
CREATE TABLE feishu_digests (
  uuid TEXT PRIMARY KEY, binding_id TEXT NOT NULL REFERENCES feishu_bindings(id),
  generation TEXT NOT NULL, items TEXT NOT NULL, next_attempt_at TEXT NOT NULL,
  first_attempt_at TEXT NOT NULL DEFAULT '', attempts INTEGER NOT NULL DEFAULT 0,
  message_id TEXT NOT NULL DEFAULT '', abandoned INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX feishu_digest_receipt ON feishu_digests(binding_id,message_id) WHERE message_id<>'';
CREATE INDEX feishu_digest_due ON feishu_digests(binding_id,next_attempt_at) WHERE message_id='' AND NOT abandoned;

-- +goose StatementBegin
CREATE TRIGGER feishu_chat_notice AFTER UPDATE OF state ON manager_chat_turns
WHEN NEW.state IN ('answered','failed','dispatched') AND NEW.state<>OLD.state
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'chat',NEW.id FROM feishu_digest_group;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER feishu_attention_notice AFTER INSERT ON activity
WHEN NEW.kind IN ('attention.opened','attention.updated','attention.reopened')
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'attention',NEW.object_id FROM feishu_digest_group;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER feishu_run_notice AFTER UPDATE OF status,needs_review ON runs
WHEN NEW.target_kind='work' AND (NEW.needs_review OR NEW.status IN ('unknown','failed','finished'))
 AND (OLD.status<>NEW.status OR OLD.needs_review<>NEW.needs_review)
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'run',NEW.id FROM feishu_digest_group;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER feishu_update_notice AFTER INSERT ON updates
WHEN NEW.kind IN ('result','highlight')
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'update',NEW.id FROM feishu_digest_group;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER feishu_work_notice AFTER INSERT ON work_items
WHEN NEW.health='blocked' OR NEW.status='done'
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'work',NEW.id FROM feishu_digest_group;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER feishu_work_changed AFTER UPDATE OF health,health_reason,status ON work_items
WHEN (NEW.health='blocked' AND (NEW.health<>OLD.health OR NEW.health_reason<>OLD.health_reason))
  OR (NEW.status='done' AND OLD.status<>'done')
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'work',NEW.id FROM feishu_digest_group;
END;
-- +goose StatementEnd

CREATE VIEW feishu_digest_facts(binding_id,seq,kind,source,revision,work_id,priority,label,detail) AS
  SELECT p.binding_id,p.seq,p.kind,t.id,t.attempt,t.work_id,
    CASE WHEN t.state='failed' OR t.decision='clarify' OR d.state='pending' THEN 0 ELSE 1 END,
    CASE WHEN t.state='failed' THEN 'Manager 对话失败' WHEN d.state='pending' THEN 'Manager 等你确认' WHEN t.decision='clarify' THEN 'Manager 等你回复' ELSE 'Manager 回复' END,
    CASE WHEN t.state='failed' THEN t.error_message ELSE t.reply END
  FROM feishu_digest_pending p JOIN manager_chat_turns t ON t.id=p.source LEFT JOIN manager_chat_domain_receipts d ON d.turn_id=t.id
  WHERE p.kind='chat' AND d.consumed_by IS NULL AND t.state IN ('answered','failed','dispatched')
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,a.id,a.revision,CASE WHEN a.target_type='work' THEN a.target_id ELSE '' END,
    0,'待决定',a.question
  FROM feishu_digest_pending p JOIN attentions a ON a.id=p.source WHERE p.kind='attention' AND a.state='open'
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,r.id,r.attempt,r.target,
    CASE WHEN r.status='finished' AND NOT r.needs_review THEN 1 ELSE 0 END,
    CASE WHEN r.needs_review OR r.status='unknown' THEN '执行待核对' WHEN r.status='failed' THEN '执行失败' ELSE '执行结果' END,
    CASE WHEN r.status='finished' AND json_valid(r.checkpoint) THEN COALESCE(json_extract(r.checkpoint,'$.summary'),'') ELSE r.error END
  FROM feishu_digest_pending p JOIN runs r ON r.id=p.source WHERE p.kind='run'
    AND (r.needs_review OR r.status IN ('unknown','failed') OR (r.status='finished'
      AND NOT EXISTS(SELECT 1 FROM pending_events e WHERE (e.id=r.handoff_pending OR (r.handoff_schedule<>'' AND e.schedule_id=r.handoff_schedule)) AND e.state IN ('queued','claimed','parked'))
      AND NOT EXISTS(SELECT 1 FROM schedules s WHERE s.id=r.handoff_schedule AND s.state='active' AND s.next_due_at<>'')))
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,u.id,1,CASE WHEN u.target_type='work' THEN u.target_id ELSE '' END,
    1,CASE WHEN u.kind='result' THEN '交付结果' ELSE '重要更新' END,u.summary
  FROM feishu_digest_pending p JOIN updates u ON u.id=p.source WHERE p.kind='update'
  UNION ALL
  SELECT p.binding_id,p.seq,p.kind,w.id,w.revision,w.id,CASE WHEN w.status='done' THEN 1 ELSE 0 END,
    CASE WHEN w.status='done' THEN '工作已完成' ELSE '工作受阻' END,CASE WHEN w.status='done' THEN '' ELSE w.health_reason END
  FROM feishu_digest_pending p JOIN work_items w ON w.id=p.source WHERE p.kind='work' AND ((w.health='blocked' AND w.status='open') OR w.status='done');
