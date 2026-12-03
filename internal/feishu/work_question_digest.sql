-- +goose Up
DROP TRIGGER feishu_chat_notice;
DROP VIEW feishu_digest_chat;
CREATE VIEW feishu_digest_chat(source,revision,work_id,priority,label,detail) AS
  SELECT t.id,t.attempt,t.work_id,
    CASE WHEN t.state='failed' OR t.decision='clarify' OR d.state='pending' THEN 0 ELSE 1 END,
    CASE WHEN t.state='failed' THEN 'Manager 对话失败' WHEN d.state='pending' THEN 'Manager 等你确认' WHEN t.decision='clarify' THEN 'Manager 等你回复' ELSE 'Manager 回复' END,
    CASE WHEN t.state='failed' THEN t.error_message ELSE t.reply END
  FROM manager_chat_turns t LEFT JOIN manager_chat_domain_receipts d ON d.turn_id=t.id
  WHERE NOT EXISTS (SELECT 1 FROM feishu_inbox i WHERE i.turn_id=t.id) AND d.consumed_by IS NULL AND t.state IN ('answered','failed','dispatched')
    AND NOT (
      t.state='answered' AND t.decision='reply'
      AND COALESCE(json_extract(t.request_json,'$.detail_work_id'),'')<>''
      AND COALESCE(json_extract(t.request_json,'$.allow_dispatch'),0)=0
      AND t.run_id='' AND t.blocking_run_id='' AND t.disposition='' AND d.turn_id IS NULL
    );

-- Pending capture and pre-send revalidation use the same chat eligibility.
-- +goose StatementBegin
CREATE TRIGGER feishu_chat_notice AFTER UPDATE OF state ON manager_chat_turns
WHEN NEW.state<>OLD.state
BEGIN
  INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
    SELECT id,'chat',NEW.id FROM feishu_digest_group
    WHERE EXISTS (SELECT 1 FROM feishu_digest_chat WHERE source=NEW.id);
END;
-- +goose StatementEnd
