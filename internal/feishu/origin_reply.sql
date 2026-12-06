-- +goose Up
-- An early Web reply belongs only to the original conversation.
DROP VIEW feishu_digest_chat;
CREATE VIEW feishu_digest_chat(source,revision,work_id,priority,label,detail) AS
  SELECT t.id,t.attempt,t.work_id,
    CASE WHEN t.state='failed' OR t.decision='clarify' OR d.state='pending' THEN 0 ELSE 1 END,
    CASE WHEN t.state='failed' THEN 'Manager 对话失败' WHEN d.state='pending' THEN 'Manager 等你确认' WHEN t.decision='clarify' THEN 'Manager 等你回复' ELSE 'Manager 回复' END,
    CASE WHEN t.state='failed' THEN t.error_message ELSE t.reply END
  FROM manager_chat_turns t LEFT JOIN manager_chat_domain_receipts d ON d.turn_id=t.id
  WHERE NOT (t.display_reply<>'' AND json_extract(t.request_json,'$.origin') IS 'web')
    AND NOT EXISTS (SELECT 1 FROM feishu_inbox i WHERE i.turn_id=t.id) AND d.consumed_by IS NULL AND t.state IN ('answered','failed','dispatched')
    AND NOT (
      t.state='answered' AND t.decision='reply'
      AND COALESCE(json_extract(t.request_json,'$.detail_work_id'),'')<>''
      AND COALESCE(json_extract(t.request_json,'$.allow_dispatch'),0)=0
      AND t.run_id='' AND t.blocking_run_id='' AND t.disposition='' AND d.turn_id IS NULL
    );

-- The original private reply remains deliverable even if later work in this turn fails.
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
