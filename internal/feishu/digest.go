package feishu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const digestInterval = 5 * time.Minute
const digestLimit = 8

// This snapshot fixes both the displayed order and the destination of later replies.
type digestItem struct {
	Kind, Source, Work, Title, Label, Detail string
	Revision                                 int64
	Priority                                 int
}

func digestCard(items []digestItem) (string, error) {
	type element = map[string]any
	plain := func(text string) element { return element{"tag": "plain_text", "content": text} }
	line := func(text string) element { return element{"tag": "div", "text": plain(text)} }
	panel := func(title string, details []element) element {
		return element{"tag": "collapsible_panel", "expanded": false, "header": element{"title": plain(title)}, "elements": details}
	}
	var body, moreActions, results []element
	title := "工作台提醒"
	for i, item := range items {
		title := fmt.Sprintf("%d. %s", i+1, item.Label)
		if item.Title != "" {
			title += " · " + item.Title
		}
		detail := line(title + "\n" + item.Detail)
		if item.Priority == 0 {
			if len(body) < 2 {
				body = append(body, detail)
			} else {
				moreActions = append(moreActions, detail)
			}
		} else {
			results = append(results, detail)
		}
	}
	if len(moreActions) > 0 {
		body = append(body, panel(fmt.Sprintf("另外 %d 项待处理", len(moreActions)), moreActions))
	}
	if urgent := len(items) - len(results); urgent > 0 {
		title = fmt.Sprintf("工作台 · %d 项待处理", urgent)
	} else if len(items) == 1 {
		title = items[0].Label
	} else {
		title = fmt.Sprintf("工作台 · %d 条回复与结果", len(items))
	}
	if len(items) == 1 && len(results) == 1 && len([]rune(items[0].Detail)) <= 120 {
		body = append(body, results[0])
	} else if len(results) > 0 {
		body = append(body, panel(fmt.Sprintf("查看 %d 条回复与结果", len(results)), results))
	}
	hint := "引用这张卡片即可回复。"
	if len(items) > 1 {
		hint = "引用卡片并以编号开头，例如「2 继续跟进」。"
	}
	for _, item := range items {
		if item.Kind == "attention" {
			hint += " 用「决定 你的答案」记录决定。"
			break
		}
	}
	body = append(body, line(hint))
	card := element{"schema": "2.0", "header": element{"title": plain(title)},
		"body": element{"elements": body}}
	raw, err := json.Marshal(card)
	return string(raw), err
}

func prepareDigest(ctx context.Context, tx *sql.Tx, app string, at time.Time) error {
	var binding, generation string
	err := tx.QueryRowContext(ctx, `SELECT id,digest_since FROM feishu_bindings b WHERE app_id=? AND enabled AND unbound_at=''
		AND digest_since<>'' AND digest_due<=? AND NOT EXISTS(SELECT 1 FROM feishu_digests d WHERE d.binding_id=b.id AND d.message_id='' AND NOT d.abandoned)`, app, stamp(at)).Scan(&binding, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Empty or obsolete facts can be discarded without losing a newer transition:
	// source writers and this window advance in the same SQLite transaction.
	if _, err = tx.ExecContext(ctx, `DELETE FROM feishu_digest_pending WHERE binding_id=?
		AND seq NOT IN (SELECT seq FROM feishu_digest_facts WHERE binding_id=?)`, binding, binding); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.seq,f.kind,f.source,f.revision,f.work_id,COALESCE(w.title,''),f.priority,f.label,f.detail
		FROM feishu_digest_facts f LEFT JOIN work_items w ON w.id=f.work_id WHERE f.binding_id=?
		ORDER BY f.priority,f.seq LIMIT ?`, binding, digestLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	var items []digestItem
	var keys []int64
	for rows.Next() {
		var i digestItem
		var seq int64
		if err := rows.Scan(&seq, &i.Kind, &i.Source, &i.Revision, &i.Work, &i.Title, &i.Priority, &i.Label, &i.Detail); err != nil {
			return err
		}
		i.Detail = managerchat.NotificationExcerpt(i.Detail, 320)
		i.Title = managerchat.NotificationExcerpt(i.Title, 72)
		items = append(items, i)
		keys = append(keys, seq)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(items) > 0 {
		raw, err := json.Marshal(items)
		if err != nil {
			return err
		}
		id := keyDigest(platform.ID("FD"))[:32]
		if _, err = tx.ExecContext(ctx, `INSERT INTO feishu_digests(uuid,binding_id,generation,items,next_attempt_at) VALUES(?,?,?,?,?)`, id, binding, generation, string(raw), stamp(at)); err != nil {
			return err
		}
		for _, seq := range keys {
			if _, err = tx.ExecContext(ctx, "DELETE FROM feishu_digest_pending WHERE seq=?", seq); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE feishu_bindings SET digest_due=? WHERE id=?", stamp(at.Add(digestInterval)), binding)
	return err
}

func (b *Bridge) deliverDigest(ctx context.Context, at time.Time) error {
	b.delivery.Lock()
	defer b.delivery.Unlock()
	_, err := inTx(ctx, b.db, func(tx *sql.Tx) (struct{}, error) { return struct{}{}, prepareDigest(ctx, tx, b.appID, at) })
	if err != nil {
		return err
	}
	var uuid, chat, raw, first, binding string
	var attempts int
	err = b.db.QueryRowContext(ctx, `SELECT d.uuid,b.chat_id,d.items,d.first_attempt_at,d.attempts,b.id FROM feishu_digests d
		JOIN feishu_bindings b ON b.id=d.binding_id AND b.digest_since=d.generation
		WHERE b.app_id=? AND b.enabled AND b.unbound_at='' AND d.message_id='' AND NOT d.abandoned AND d.next_attempt_at<=?
		ORDER BY d.next_attempt_at LIMIT 1`, b.appID, stamp(at)).Scan(&uuid, &chat, &raw, &first, &attempts, &binding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if first != "" && first <= stamp(at.Add(-replyWindow)) {
		_, err = b.db.ExecContext(ctx, "UPDATE feishu_digests SET abandoned=1 WHERE uuid=?", uuid)
		return err
	}
	var items []digestItem
	if err = json.Unmarshal([]byte(raw), &items); err != nil {
		return err
	}
	card, err := digestCard(items)
	if err != nil {
		return err
	}
	_, err = b.db.ExecContext(ctx, `UPDATE feishu_digests SET attempts=attempts+1,next_attempt_at=?,
		first_attempt_at=CASE WHEN first_attempt_at='' THEN ? ELSE first_attempt_at END WHERE uuid=?`, stamp(at.Add(time.Second<<min(attempts, 8))), stamp(at), uuid)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	message, sendErr := b.transport.SendCard(call, chat, card, uuid)
	if sendErr != nil || message == "" {
		if permanentDeliveryError(sendErr) {
			_, err = b.db.ExecContext(ctx, "UPDATE feishu_digests SET abandoned=1 WHERE uuid=?", uuid)
		}
		return err
	}
	commit, finish := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer finish()
	_, err = inTx(commit, b.db, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(commit, "UPDATE feishu_digests SET message_id=? WHERE uuid=?", message, uuid); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(commit, "UPDATE feishu_bindings SET digest_due=? WHERE id=?", stamp(at.Add(digestInterval)), binding)
		return struct{}{}, err
	})
	return err
}
