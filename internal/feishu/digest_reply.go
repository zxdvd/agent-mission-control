package feishu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

// More than one item requires an explicit ordinal. An ambiguous reply never
// falls through to the group's ordinary Manager Run.
func selectDigestItem(items []digestItem, text string) (digestItem, string, bool) {
	text = strings.TrimSpace(text)
	if pos := strings.IndexFunc(text, unicode.IsSpace); pos >= 0 {
		number, rest := text[:pos], text[pos:]
		n, err := strconv.Atoi(number)
		if err == nil && (len(items) > 1 || n == 1) {
			rest = strings.TrimSpace(rest)
			if n < 1 || n > len(items) || rest == "" {
				return digestItem{}, "", false
			}
			return items[n-1], rest, true
		}
	}
	if len(items) == 1 && text != "" {
		return items[0], text, true
	}
	return digestItem{}, "", false
}

func (b *Bridge) receiveDigestReply(ctx context.Context, tx *sql.Tx, current binding, msg IncomingMessage, now string) (bool, error) {
	var raw string
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT d.items,b.id=? AND b.digest_since=d.generation
		FROM feishu_digests d JOIN feishu_bindings b ON d.binding_id=b.id
		WHERE b.app_id=? AND b.chat_id=? AND d.message_id<>'' AND d.message_id IN (?,?)
		ORDER BY (d.message_id=?) DESC LIMIT 1`, current.ID, b.appID, msg.ChatID, msg.ParentID, msg.RootID, msg.ParentID).Scan(&raw, &active)
	var unknown bool
	if errors.Is(err, sql.ErrNoRows) {
		// Feishu may have shown a card before its receipt reached SQLite. Retry the
		// incoming quote while that receipt can still arrive.
		var inFlight bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feishu_digests
   WHERE binding_id=? AND first_attempt_at<>'' AND message_id='' AND NOT abandoned),
   EXISTS(SELECT 1 FROM feishu_digests d JOIN feishu_bindings b ON b.id=d.binding_id
   WHERE b.app_id=? AND b.chat_id=? AND d.abandoned AND d.first_attempt_at<>'' AND d.message_id='' AND NOT d.confirmed_rejection)`, current.ID, b.appID, msg.ChatID).Scan(&inFlight, &unknown)
		if err != nil {
			return false, err
		}
		if inFlight {
			return false, errors.New("awaiting Feishu card receipt")
		}
		if !unknown {
			return false, nil
		}
		// A known ordinary parent is still safe to delegate. For an unrecognized
		// parent in this chat we cannot infer the provider's message ID from a UUID.
		parent := msg.ParentID
		if parent == "" {
			parent = msg.RootID
		}
		var known bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feishu_inbox i JOIN feishu_bindings b ON b.id=i.binding_id
   WHERE b.app_id=? AND b.chat_id=? AND i.message_id=?)
   OR EXISTS(SELECT 1 FROM feishu_outbox o JOIN feishu_inbox i USING(app_id,message_id) JOIN feishu_bindings b ON b.id=i.binding_id
   WHERE b.app_id=? AND b.chat_id=? AND o.reply_id=? AND o.sent_at<>'')`, b.appID, msg.ChatID, parent, b.appID, msg.ChatID, parent).Scan(&known)
		if err != nil || known {
			return false, err
		}
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO feishu_inbox(app_id,message_id,binding_id,received_at) VALUES(?,?,?,?)", b.appID, msg.ID, current.ID, now); err != nil {
		return true, err
	}
	reply := func(text string) (bool, error) { return true, b.addReply(ctx, tx, msg.ID, "result", text, now) }
	if unknown {
		return reply("无法核对此引用的原消息。请在工作台处理原事项。如需新派工，请直接发一条消息。")
	}
	if !active {
		return reply("此卡片的提醒绑定已停用，请使用当前群的新卡片。")
	}
	var items []digestItem
	if err = json.Unmarshal([]byte(raw), &items); err != nil {
		return true, err
	}
	item, text, ok := selectDigestItem(items, msg.Text)
	if !ok {
		return reply("请重新引用原卡片，发送事项编号、空格和回复，例如「2 继续跟进」。")
	}
	if item.Kind == "attention" {
		if text == "决定" {
			return reply("请在「决定」后写下答案。")
		}
		if answer, ok := strings.CutPrefix(text, "决定 "); ok {
			answer = strings.TrimSpace(answer)
			if answer == "" {
				return reply("请在「决定」后写下答案。")
			}
			done, err := mission.AnswerOpenQuestion(ctx, tx, item.Source, item.Revision, answer)
			if err != nil {
				return true, err
			}
			if !done {
				return reply("这个问题已经变更或处理，请查看工作台的最新记录。")
			}
			return reply("已将决定记入原问题：" + item.Source)
		}
	}
	if utf8.RuneCountInString(text) > 7600 || strings.ContainsRune(text, 0) {
		return reply("请将这条回复缩短至 7600 字以内，并移除空字符。")
	}
	request := managerchat.Request{}
	if item.Kind == "chat" {
		var saved string
		var attempt int64
		err := tx.QueryRowContext(ctx, "SELECT request_json,attempt FROM manager_chat_turns WHERE id=?", item.Source).Scan(&saved, &attempt)
		if err != nil {
			return true, err
		}
		if attempt != item.Revision {
			return reply("这轮对话已重试，请引用最新回复。")
		}
		if err = json.Unmarshal([]byte(saved), &request); err != nil {
			return true, err
		}
		request.Independent = false
		request.ConfirmTurnID = ""
		request.Focus = nil
		request.ReplyToTurn = item.Source
	} else {
		request.Focus = &managerchat.Reference{Kind: item.Kind, ID: item.Source}
		if item.Work != "" {
			request.Focus = &managerchat.Reference{Kind: "work", ID: item.Work}
		}
		text = "关于" + item.Label + "（" + item.Source + "）的回复：" + text
	}
	request.RequestID = "feishu:" + keyDigest(b.appID+"\x00"+msg.ID)
	request.Text = text
	if _, err = managerchat.EnqueueGroupReply(ctx, tx, request); err != nil {
		return true, err
	}
	return reply("已将回复记入网页 Manager Chat。")
}
