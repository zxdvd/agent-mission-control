package feishu

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

// Authorize and deduplicate in Receive's transaction, then let the ordinary
// Manager chat worker decide whether any execution is needed.
func (b *Bridge) receivePrivate(ctx context.Context, tx *sql.Tx, binding binding, msg IncomingMessage, now string) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO feishu_inbox(app_id,message_id,binding_id,received_at) VALUES(?,?,?,?)", b.appID, msg.ID, binding.ID, now); err != nil {
		return err
	}
	text := strings.TrimSpace(msg.Text)
	if utf8.RuneCountInString(text) > 8000 || strings.ContainsRune(text, 0) {
		return b.addReply(ctx, tx, msg.ID, "chat_error", "请将消息缩短至 8000 字以内，并移除空字符。", now)
	}
	request := managerchat.Request{RequestID: "feishu:" + keyDigest(b.appID+"\x00"+msg.ID), Text: text, WorkerProfile: binding.Profile, CWD: binding.CWD}
	if msg.ParentID != "" || msg.RootID != "" {
		// A quoted private reply retains its turn even after intervening web messages.
		err := tx.QueryRowContext(ctx, `SELECT i.turn_id FROM feishu_inbox i
            LEFT JOIN feishu_outbox o ON o.app_id=i.app_id AND o.message_id=i.message_id AND o.reply_id<>''
            WHERE i.binding_id=? AND i.turn_id IS NOT NULL AND
              (i.message_id IN (?,?) OR o.reply_id IN (?,?))
            ORDER BY (i.message_id=? OR coalesce(o.reply_id,'')=nullif(?,'')) DESC LIMIT 1`,
			binding.ID, msg.ParentID, msg.RootID, msg.ParentID, msg.RootID, msg.ParentID, msg.ParentID).Scan(&request.ReplyToTurn)
		if errors.Is(err, sql.ErrNoRows) {
			// A Feishu reply can be quoted before its remote message ID is committed.
			var sending bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feishu_outbox o JOIN feishu_inbox i
                ON i.app_id=o.app_id AND i.message_id=o.message_id WHERE i.binding_id=? AND i.turn_id IS NOT NULL
                AND o.first_attempt_at<>'' AND o.sent_at='' AND o.abandoned_at='')`, binding.ID).Scan(&sending)
			if sending && err == nil {
				return errors.New("awaiting Feishu private reply receipt")
			}
		}
		if err != nil {
			return err
		}
	}
	turn, err := managerchat.Enqueue(ctx, tx, request)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE feishu_inbox SET turn_id=? WHERE app_id=? AND message_id=?", turn.ID, b.appID, msg.ID)
	return err
}
