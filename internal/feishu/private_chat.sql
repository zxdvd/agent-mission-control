-- +goose Up
ALTER TABLE feishu_inbox ADD COLUMN turn_id TEXT REFERENCES manager_chat_turns(id);
CREATE UNIQUE INDEX feishu_inbox_turn ON feishu_inbox(turn_id) WHERE turn_id IS NOT NULL;

-- A delegated turn has both a conversation reply and a later execution result.
-- Keep the UUID and retry state of every existing delivery, including in-flight sends.
ALTER TABLE feishu_outbox RENAME TO feishu_outbox_old;
CREATE TABLE feishu_outbox (
    app_id TEXT NOT NULL, message_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('pair','terminal','result','chat','chat_error')),
    uuid TEXT NOT NULL UNIQUE, text TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at TEXT NOT NULL,
    first_attempt_at TEXT NOT NULL DEFAULT '', sent_at TEXT NOT NULL DEFAULT '',
    abandoned_at TEXT NOT NULL DEFAULT '', reply_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(app_id,message_id,kind),
    FOREIGN KEY(app_id,message_id) REFERENCES feishu_inbox(app_id,message_id)
);
INSERT INTO feishu_outbox SELECT * FROM feishu_outbox_old;
DROP TABLE feishu_outbox_old;
CREATE INDEX feishu_outbox_due ON feishu_outbox(app_id,next_attempt_at) WHERE sent_at='' AND abandoned_at='';

DROP TRIGGER feishu_chat_notice;
-- +goose StatementBegin
CREATE TRIGGER feishu_chat_notice AFTER UPDATE OF state ON manager_chat_turns
WHEN NEW.state IN ('answered','failed','dispatched') AND NEW.state<>OLD.state
  AND NOT EXISTS (SELECT 1 FROM feishu_inbox WHERE turn_id=NEW.id)
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'chat',NEW.id FROM feishu_digest_group;
END;
-- +goose StatementEnd

-- The conversation commits its decision, optional Work/Run and the outgoing
-- reply together. A worker's fixed input keeps the legacy checkpoint delivery.
-- +goose StatementBegin
CREATE TRIGGER feishu_private_chat_reply AFTER UPDATE OF state ON manager_chat_turns
WHEN NEW.state IN ('answered','dispatched','failed') AND NEW.state<>OLD.state
  AND EXISTS (SELECT 1 FROM feishu_inbox WHERE turn_id=NEW.id AND delivery_revoked_at='')
BEGIN
  UPDATE feishu_inbox SET pending_id=(
    SELECT p.id FROM events e JOIN pending_events p ON p.event_id=e.id
    WHERE e.source_key='manager-chat:'||NEW.id ORDER BY p.created_at,p.id LIMIT 1
  ) WHERE turn_id=NEW.id AND NEW.run_id<>'' AND delivery_revoked_at='';
  INSERT INTO feishu_outbox(app_id,message_id,kind,uuid,text,next_attempt_at)
    SELECT i.app_id,i.message_id,CASE WHEN NEW.state='failed' THEN 'chat_error' ELSE 'chat' END,
      lower(hex(randomblob(16))),
      CASE WHEN NEW.state='failed' THEN 'Manager 暂时无法回复，请在网页 Manager Chat 查看或重试。'||NEW.error_message ELSE NEW.reply END
        || CASE WHEN NEW.work_id<>'' THEN char(10)||'Work '||NEW.work_id ELSE '' END
        || CASE WHEN NEW.run_id<>'' THEN char(10)||'Run '||NEW.run_id ELSE '' END,
      NEW.updated_at
    FROM feishu_inbox i JOIN feishu_bindings b ON b.id=i.binding_id
    WHERE i.turn_id=NEW.id AND b.enabled AND b.unbound_at='' AND i.delivery_revoked_at=''
    ON CONFLICT(app_id,message_id,kind) DO NOTHING;
END;
-- +goose StatementEnd
