package feishu

import (
	"context"
	"database/sql"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

// OriginalRunReplies follows the dispatch to its original inbox message. A
// later attempt on the same Work may handle the input, so these receipts
// describe replies to the message. A separately resumed stage has its own
// receipt, attributed only to the Run whose result was queued for delivery.
func OriginalRunReplies(ctx context.Context, tx *sql.Tx, requestingTurn, runID string) ([]managerchat.RunReplyReceipt, error) {
	rows, err := tx.QueryContext(ctx, `WITH original AS (
		SELECT i.app_id,i.message_id,i.binding_id,'' AS suffix FROM manager_chat_turns t
		JOIN feishu_inbox i ON i.turn_id=t.id WHERE t.run_id=?1
        UNION
        SELECT i.app_id,i.message_id,i.binding_id,'' FROM manager_chat_result_dispatches d
        JOIN manager_chat_turns t ON t.id=d.original_turn AND t.decision='delegate_work'
        JOIN feishu_inbox i ON i.turn_id=t.id WHERE d.run_id=?1 AND d.delivery_stage=''
        UNION
        SELECT i.app_id,i.message_id,i.binding_id,substr(o.kind,instr(o.kind,'/'))
        FROM feishu_outbox o JOIN feishu_inbox i USING(app_id,message_id) WHERE o.stage_run=?1
        UNION ALL
		SELECT i.app_id,i.message_id,i.binding_id,'' FROM dispatch_requests d
		JOIN events e ON e.source_key='channel.message:'||d.request_id
		JOIN pending_events p ON p.event_id=e.id JOIN feishu_inbox i ON i.pending_id=p.id
		WHERE d.run_id=?1 AND i.turn_id IS NULL
	)
	SELECT CASE WHEN original.suffix='' THEN o.kind ELSE substr(o.kind,1,instr(o.kind,'/')-1) END,o.sent_at,o.reply_id<>'' FROM original
	JOIN feishu_outbox o ON o.app_id=original.app_id AND o.message_id=original.message_id
	JOIN manager_chat_turns viewer ON viewer.id=?2
	LEFT JOIN feishu_inbox source ON source.turn_id=viewer.id
	LEFT JOIN feishu_bindings b ON b.id=source.binding_id
	WHERE (original.suffix='' OR o.stage_run=?1) AND (o.kind='result'||original.suffix OR o.kind='terminal'||original.suffix OR (original.suffix='' AND o.kind='chat')) AND (source.turn_id IS NULL OR
		(source.binding_id=original.binding_id AND source.delivery_revoked_at='' AND b.enabled AND b.unbound_at=''))
	ORDER BY o.kind`, runID, requestingTurn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var receipts []managerchat.RunReplyReceipt
	for rows.Next() {
		var receipt managerchat.RunReplyReceipt
		if err := rows.Scan(&receipt.Kind, &receipt.SentAt, &receipt.HasReplyID); err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}
