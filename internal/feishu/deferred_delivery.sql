-- +goose Up
-- A separately resumed stage owns a receipt on the same inbound message.
-- Preserve in-flight UUIDs, provider replies and retry windows during upgrade.
CREATE TEMP TABLE saved_private_replies AS SELECT * FROM feishu_outbox;
DROP TABLE feishu_outbox;
CREATE TABLE feishu_outbox (
    app_id TEXT NOT NULL, message_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('pair','terminal','result','chat','chat_error') OR kind GLOB 'result/stage_*' OR kind GLOB 'terminal/stage_*'),
    uuid TEXT NOT NULL UNIQUE, text TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at TEXT NOT NULL,
    first_attempt_at TEXT NOT NULL DEFAULT '', sent_at TEXT NOT NULL DEFAULT '',
    abandoned_at TEXT NOT NULL DEFAULT '', reply_id TEXT NOT NULL DEFAULT '',
    stage_run TEXT REFERENCES runs(id),
    PRIMARY KEY(app_id,message_id,kind),
    FOREIGN KEY(app_id,message_id) REFERENCES feishu_inbox(app_id,message_id)
);
INSERT INTO feishu_outbox SELECT saved_private_replies.*,NULL FROM saved_private_replies;
DROP TABLE saved_private_replies;
CREATE INDEX feishu_outbox_due ON feishu_outbox(app_id,next_attempt_at) WHERE sent_at='' AND abandoned_at='';
CREATE INDEX feishu_outbox_stage_run ON feishu_outbox(stage_run) WHERE stage_run IS NOT NULL;
-- +goose StatementBegin
CREATE TRIGGER feishu_skip_second_chat_reply BEFORE INSERT ON feishu_outbox
WHEN NEW.kind='chat_error' AND EXISTS (
  SELECT 1 FROM feishu_outbox o JOIN feishu_inbox i USING(app_id,message_id)
  JOIN manager_chat_turns t ON t.id=i.turn_id
  WHERE o.app_id=NEW.app_id AND o.message_id=NEW.message_id AND o.kind='chat' AND t.display_reply<>''
)
BEGIN
  SELECT RAISE(IGNORE);
END;
-- +goose StatementEnd
