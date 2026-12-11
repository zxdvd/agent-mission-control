-- +goose Up
DROP VIEW feishu_digest_work;
-- Use the activity that established the current visible fact. A Work edit in
-- either direction does not carry the origin of an unrelated earlier edit.
-- Negative revisions distinguish exact occurrences from legacy Work revisions.
CREATE VIEW feishu_digest_work(source,revision,work_id,priority,label,detail) AS
 SELECT w.id,coalesce(-transition.id,w.revision),w.id,CASE WHEN w.status='done' THEN 1 ELSE 0 END,
   CASE WHEN w.status='done' THEN '工作已完成' ELSE '工作受阻' END,
   CASE WHEN w.status='done' THEN '' ELSE w.health_reason END
 FROM work_items w LEFT JOIN activity transition ON transition.id=(
   SELECT a.id FROM activity a WHERE a.object_id=w.id AND (
     (w.status='done' AND a.kind='work.completed') OR
     (w.status='open' AND w.health='blocked' AND w.health_updated_at<>'' AND a.created_at=w.health_updated_at
       AND a.kind IN ('work.created','work.updated','work.completed'))
   ) ORDER BY a.id DESC LIMIT 1
 )
 WHERE ((w.health='blocked' AND w.status='open') OR w.status='done')
 AND NOT EXISTS(SELECT 1 FROM feishu_digest_private p WHERE p.actor=transition.actor);
