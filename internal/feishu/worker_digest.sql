-- +goose Up
-- A Worker can report its components on different Work cards across digest windows.
CREATE INDEX feishu_worker_result_run ON updates(run_id,created_at,id) WHERE kind='result';
CREATE VIEW feishu_worker_results AS
 SELECT u.id,u.run_id,u.summary,u.created_at FROM updates u JOIN runs r ON r.id=u.run_id
 WHERE u.kind='result' AND u.actor=r.id AND r.role='worker'
   AND r.target_kind='work' AND u.target_type='work';

DROP VIEW feishu_digest_update;
CREATE VIEW feishu_digest_update(source,revision,work_id,priority,label,detail) AS
 SELECT u.id,1,CASE WHEN u.target_type='work' THEN u.target_id ELSE '' END,
   1,CASE WHEN u.kind='result' THEN '交付结果' ELSE '重要更新' END,u.summary
 FROM updates u WHERE u.kind IN ('result','highlight')
   AND NOT EXISTS(SELECT 1 FROM feishu_worker_results part WHERE part.id=u.id);

DROP TRIGGER feishu_update_notice;
-- +goose StatementBegin
CREATE TRIGGER feishu_update_notice AFTER INSERT ON updates
WHEN NEW.kind IN ('result','highlight')
BEGIN
 INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source)
 SELECT id,'update',NEW.id FROM feishu_digest_group
 WHERE EXISTS(SELECT 1 FROM feishu_digest_update WHERE source=NEW.id);
END;
-- +goose StatementEnd
