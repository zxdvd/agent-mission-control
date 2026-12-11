-- +goose Up
DROP VIEW feishu_digest_attention;
CREATE VIEW feishu_digest_attention(source,revision,work_id,priority,label,detail) AS
 SELECT a.id,a.revision,CASE WHEN a.target_type='work' THEN a.target_id ELSE '' END,
   0,'待决定',a.question
 FROM attentions a WHERE a.state='open'
 AND a.actor NOT IN (SELECT actor FROM feishu_digest_private)
 AND NOT EXISTS(SELECT 1 FROM activity x WHERE x.object_id=a.id
   AND x.kind IN ('attention.opened','attention.updated','attention.reopened')
   AND x.actor IN (SELECT actor FROM feishu_digest_private));
