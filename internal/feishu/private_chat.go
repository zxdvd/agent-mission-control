package feishu

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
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
	turn, err := managerchat.EnqueuePrivate(ctx, tx, request)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE feishu_inbox SET turn_id=? WHERE app_id=? AND message_id=?", turn.ID, b.appID, msg.ID)
	return err
}

// The private turn and its authorized destination were bound in receivePrivate.
const activePrivateOrigin = ` FROM feishu_inbox i JOIN feishu_bindings b ON b.id=i.binding_id AND b.app_id=i.app_id
 WHERE i.turn_id=? AND i.app_id=? AND b.chat_type='p2p' AND b.enabled AND b.unbound_at='' AND i.delivery_revoked_at=''`

func (b *Bridge) AllowsReply(ctx context.Context, q managerchat.OriginReader, turn string) (bool, error) {
	if !b.enabled() {
		return false, nil
	}
	var ok bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+activePrivateOrigin+")", turn, b.appID).Scan(&ok)
	return ok, err
}

func (b *Bridge) QueueReply(ctx context.Context, tx *sql.Tx, turn, text string) error {
	var original string
	if err := tx.QueryRowContext(ctx, "SELECT i.message_id"+activePrivateOrigin, turn, b.appID).Scan(&original); err != nil {
		return err
	}
	return b.addReply(ctx, tx, original, "chat", text, stamp(time.Now()))
}

func (b *Bridge) DeliverReply(ctx context.Context, turn string) (string, error) {
	// Compete for this row with the ordinary sender under its existing send lock.
	if _, err := b.deliverTurnReply(ctx, turn); err != nil {
		return "", err
	}
	var sent, abandoned bool
	err := b.db.QueryRowContext(ctx, `SELECT o.sent_at<>'' AND o.reply_id<>'',o.abandoned_at<>'' OR i.delivery_revoked_at<>'' OR NOT b.enabled OR b.unbound_at<>''
 FROM feishu_outbox o JOIN feishu_inbox i USING(app_id,message_id) JOIN feishu_bindings b ON b.id=i.binding_id
 WHERE o.kind='chat' AND i.turn_id=? AND i.app_id=?`, turn, b.appID).Scan(&sent, &abandoned)
	if err != nil {
		return "", err
	}
	if sent {
		return "sent", nil
	}
	if abandoned {
		return "unconfirmed", nil
	}
	return "queued", nil
}
