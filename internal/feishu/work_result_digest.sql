-- +goose Up
-- Keep private delegated results with their origin, including a later stage
-- whose immediate dispatch turn is a background receipt with no private inbox row.
CREATE INDEX manager_chat_dispatched_run ON manager_chat_turns(run_id) WHERE run_id<>'';
CREATE VIEW feishu_staged_manager_runs AS
 SELECT sender.run_id, t.id AS original_turn FROM manager_chat_turns sender
 LEFT JOIN manager_work_result_stages stage ON stage.consumed_by=sender.id
 JOIN manager_chat_turns t ON t.id=coalesce(stage.original_turn,sender.id)
 WHERE sender.run_id<>'' AND EXISTS(SELECT 1 FROM manager_work_result_stages s WHERE s.original_turn=t.id);

CREATE VIEW feishu_private_staged_runs AS
 SELECT r.run_id FROM feishu_staged_manager_runs r JOIN feishu_inbox i ON i.turn_id=r.original_turn
 JOIN feishu_bindings b ON b.id=i.binding_id AND b.chat_type='p2p';

-- A background result turn is an internal consumer of the Worker receipt.
-- Public Work results still have their regular Run entry in an enabled digest.
-- +goose StatementBegin
CREATE TRIGGER feishu_skip_manager_result_digest BEFORE INSERT ON feishu_digest_pending
WHEN (NEW.kind='chat' AND EXISTS (
 SELECT 1 FROM manager_chat_turns t JOIN events e ON e.source_key=t.request_id AND e.kind='manager_chat.work_result'
 JOIN feishu_staged_manager_runs r ON r.run_id=json_extract(e.payload,'$.run') WHERE t.id=NEW.source))
 OR (NEW.kind='run' AND EXISTS (SELECT 1 FROM feishu_private_staged_runs WHERE run_id=NEW.source))
 OR (NEW.kind='update' AND EXISTS (SELECT 1 FROM updates u JOIN feishu_private_staged_runs r ON r.run_id=u.run_id WHERE u.id=NEW.source))
BEGIN
 SELECT RAISE(IGNORE);
END;
-- +goose StatementEnd
