package feishu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const digestInterval = 5 * time.Minute
const digestLimit = 8

// This snapshot fixes both the displayed order and the destination of later replies.
type digestItem struct {
	Kind, Source, Work, Title, Label, Detail string
	Display                                  string `json:",omitempty"`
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
		content := item.Display
		if content == "" {
			// Older attempts must reproduce their original card and numbering.
			content = item.Label
			if item.Title != "" {
				content += " · " + item.Title
			}
			content += "\n" + item.Detail
		}
		text := fmt.Sprintf("%d. %s", i+1, content)
		detail := line(text)
		if item.Display != "" {
			if linked := linkedCardText(text); linked != "" {
				detail["text"] = element{"tag": "lark_md", "content": linked}
			}
		}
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
	if len(items) == 1 && len(results) == 1 && (items[0].Display != "" || len([]rune(items[0].Detail)) <= 120) {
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

// A queue replay can arrive after a mixed card was retired with no receipt.
// Only the same fact in this binding generation is covered by that attempt.
func attemptedWithoutReceipt(ctx context.Context, tx *sql.Tx, binding, generation string, item digestItem) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT 1 FROM feishu_digests d, json_each(d.items) j
  WHERE d.binding_id=? AND d.generation=? AND d.abandoned AND d.first_attempt_at<>'' AND d.message_id='' AND NOT d.confirmed_rejection
   AND j.value->>'$.Kind'=? AND j.value->>'$.Source'=? AND j.value->>'$.Revision'=?
   AND j.value->>'$.Work'=? AND j.value->>'$.Label'=? AND j.value->>'$.Detail'=?)`,
		binding, generation, item.Kind, item.Source, item.Revision, item.Work, item.Label, item.Detail).Scan(&exists)
	return exists, err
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
		if err := i.capture(ctx, tx, binding, true); err != nil {
			return err
		}
		covered, err := attemptedWithoutReceipt(ctx, tx, binding, generation, i)
		if err != nil {
			return err
		}
		if !covered {
			items = append(items, i)
		}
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
	}
	for _, seq := range keys {
		if _, err = tx.ExecContext(ctx, "DELETE FROM feishu_digest_pending WHERE seq=?", seq); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE feishu_bindings SET digest_due=? WHERE id=?", stamp(at.Add(digestInterval)), binding)
	return err
}

type digestAttempt struct {
	uuid, binding, chat, card string
}

// Once before the first send, keep distinct component outcomes under the terminal
// receipt. They remain one numbered reply target, even across digest windows.
func (item *digestItem) capture(ctx context.Context, tx *sql.Tx, binding string, render bool) error {
	if render {
		text := item.Detail
		var cwd string
		if item.Kind == "run" && item.Priority == 1 {
			var parts, next string
			err := tx.QueryRowContext(ctx, `SELECT coalesce((
    SELECT group_concat('• '||summary,char(10)) FROM (
      SELECT summary FROM feishu_worker_results WHERE run_id=r.id AND trim(summary)<>'' AND instr(?,trim(summary))=0
        AND created_at>=(SELECT digest_since FROM feishu_bindings WHERE id=?)
        AND (r.attempt<=1 OR (coalesce(r.started_at,'')<>'' AND created_at>=r.started_at))
        AND (coalesce(r.ended_at,'')='' OR created_at<=r.ended_at)
      GROUP BY summary ORDER BY min(created_at),min(id) LIMIT 3)
    ),''),coalesce(CASE WHEN json_valid(r.checkpoint) THEN json_extract(r.checkpoint,'$.next') END,''),r.cwd FROM runs r WHERE r.id=?`, text, binding, item.Source).Scan(&parts, &next, &cwd)
			if err != nil {
				return err
			}
			if parts != "" {
				text += "\n" + parts
			}
			text = withDeliveryNext(text, next)
		}
		item.Display = item.Label
		if title := managerchat.DeliveryExcerpt(item.Title, cwd, 72); title != "" {
			item.Display += " · " + title
		}
		if detail := managerchat.DeliveryExcerpt(text, cwd, 480); detail != "" {
			item.Display += "\n" + detail
		}
	}
	// Canonical excerpts also identify facts already attempted before this format existed.
	item.Detail = managerchat.NotificationExcerpt(item.Detail, 320)
	item.Title = managerchat.NotificationExcerpt(item.Title, 72)
	return nil
}

// currentDigestItems refreshes an unused snapshot. After an attempt, retain
// only entries whose original payload and reply target are still valid.
func currentDigestItems(ctx context.Context, tx *sql.Tx, binding string, items []digestItem, attempted bool) ([]digestItem, error) {
	valid := make([]digestItem, 0, len(items))
	for _, item := range items {
		current := item
		err := tx.QueryRowContext(ctx, `SELECT f.revision,f.work_id,COALESCE(w.title,''),f.priority,f.label,f.detail
			FROM feishu_digest_sources f LEFT JOIN work_items w ON w.id=f.work_id WHERE f.kind=? AND f.source=?`, item.Kind, item.Source).Scan(&current.Revision, &current.Work, &current.Title, &current.Priority, &current.Label, &current.Detail)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// The rendered copy is frozen with the original UUID and reply targets.
		if err := current.capture(ctx, tx, binding, !attempted); err != nil {
			return nil, err
		}
		if attempted {
			if current.Kind == "attention" && current.Revision != item.Revision {
				// An artifact merge can advance an open question without a new queue event.
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO feishu_digest_pending(binding_id,kind,source) VALUES(?,?,?)`, binding, item.Kind, item.Source); err != nil {
					return nil, err
				}
				continue
			}
			// Display title edits and unrelated Work revisions leave the reply target intact.
			current.Title = item.Title
			// Negative Work revisions identify an attributed activity occurrence.
			// Only legacy Work facts compare without a revision check.
			if item.Kind == "work" && item.Revision > 0 && current.Revision > 0 {
				current.Revision = item.Revision
			}
			if current != item {
				continue
			}
		}
		valid = append(valid, current)
		// An occurrence of this same current fact is already covered by the snapshot.
		if _, err := tx.ExecContext(ctx, `DELETE FROM feishu_digest_pending WHERE binding_id=? AND kind=? AND source=?`, binding, item.Kind, item.Source); err != nil {
			return nil, err
		}
	}
	return valid, nil
}

// claimDigest validates the frozen reply targets and records the attempt together.
// A change committed after this boundary cannot recall an in-flight request.
func claimDigest(ctx context.Context, tx *sql.Tx, app string, at time.Time) (*digestAttempt, error) {
	var send digestAttempt
	var raw, first string
	var attempts int
	err := tx.QueryRowContext(ctx, `SELECT d.uuid,b.chat_id,d.items,d.first_attempt_at,d.attempts,b.id FROM feishu_digests d
		JOIN feishu_bindings b ON b.id=d.binding_id AND b.digest_since=d.generation
		WHERE b.app_id=? AND b.id IN (SELECT id FROM feishu_digest_group) AND d.message_id='' AND NOT d.abandoned AND d.next_attempt_at<=?
		ORDER BY d.next_attempt_at LIMIT 1`, app, stamp(at)).Scan(&send.uuid, &send.chat, &raw, &first, &attempts, &send.binding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []digestItem
	if err = json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	valid, err := currentDigestItems(ctx, tx, send.binding, items, first != "")
	if err != nil {
		return nil, err
	}
	if len(valid) == 0 || first != "" && (len(valid) != len(items) || first <= stamp(at.Add(-replyWindow))) {
		// A transport error can mean that the original card is already visible.
		// Preserve its UUID and numbering. Only a transport receipt proves delivery.
		_, err = tx.ExecContext(ctx, "UPDATE feishu_digests SET abandoned=1 WHERE uuid=?", send.uuid)
		return nil, err
	}
	if first == "" && !slices.Equal(valid, items) {
		data, err := json.Marshal(valid)
		if err != nil {
			return nil, err
		}
		raw = string(data)
	}
	send.card, err = digestCard(valid)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE feishu_digests SET items=?,attempts=attempts+1,next_attempt_at=?,
		first_attempt_at=CASE WHEN first_attempt_at='' THEN ? ELSE first_attempt_at END WHERE uuid=?`, raw, stamp(at.Add(time.Second<<min(attempts, 8))), stamp(at), send.uuid)
	return &send, err
}

func (b *Bridge) deliverDigest(ctx context.Context, at time.Time) error {
	b.delivery.Lock()
	defer b.delivery.Unlock()
	send, err := inTx(ctx, b.db, func(tx *sql.Tx) (*digestAttempt, error) {
		if err := prepareDigest(ctx, tx, b.appID, at); err != nil {
			return nil, err
		}
		return claimDigest(ctx, tx, b.appID, at)
	})
	if err != nil || send == nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	message, sendErr := b.transport.SendCard(call, send.chat, send.card, send.uuid)
	if sendErr != nil || message == "" {
		if permanentDeliveryError(sendErr) {
			_, err = b.db.ExecContext(ctx, "UPDATE feishu_digests SET abandoned=1,confirmed_rejection=(attempts=1) WHERE uuid=?", send.uuid)
		}
		return err
	}
	commit, finish := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer finish()
	_, err = inTx(commit, b.db, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(commit, "UPDATE feishu_digests SET message_id=? WHERE uuid=?", message, send.uuid); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(commit, "UPDATE feishu_bindings SET digest_due=? WHERE id=?", stamp(at.Add(digestInterval)), send.binding)
		return struct{}{}, err
	})
	return err
}
