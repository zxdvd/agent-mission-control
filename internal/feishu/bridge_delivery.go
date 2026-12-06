package feishu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

// Start owns the transport worker and the local durable reply loop. It does not
// invoke a model or depend on a model being available.
func (b *Bridge) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if !b.enabled() {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		wireDone := b.transport.Start(child, b.Receive)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for child.Err() == nil {
			if err := b.deliver(child); err != nil && child.Err() == nil {
				slog.Warn("Feishu reply queue unavailable")
			}
			if err := b.deliverDigest(child, time.Now()); err != nil && child.Err() == nil {
				slog.Warn("Feishu digest queue unavailable")
			}
			select {
			case <-child.Done():
				if wireDone != nil {
					<-wireDone
				}
				return
			case <-ticker.C:
			}
		}
		if wireDone != nil && child.Err() != nil {
			<-wireDone
		}
	}()
	return done
}

func (b *Bridge) addReply(ctx context.Context, tx *sql.Tx, original, kind, text, now string) error {
	uuid := keyDigest("feishu-reply\x00" + b.appID + "\x00" + original + "\x00" + kind)[:32]
	_, err := tx.ExecContext(ctx, `INSERT INTO feishu_outbox(app_id,message_id,kind,uuid,text,next_attempt_at)
        VALUES(?,?,?,?,?,?) ON CONFLICT(app_id,message_id,kind) DO NOTHING`, b.appID, original, kind, uuid, text, now)
	return err
}

// Keep the original message/address and outbox UUID. Only accepted private
// stages change which fixed Worker input supplies that message's result.
const deliveryInputs = `WITH delivery_inputs AS (
 SELECT i.app_id,i.message_id,i.turn_id,i.received_at,b.chat_type,0 AS item_count,'' AS suffix,
   b.chat_type='p2p' AND EXISTS(SELECT 1 FROM manager_work_result_stages s WHERE s.original_turn=i.turn_id) AS staged,
   CASE WHEN sender.id IS NULL THEN i.pending_id ELSE stage_input.id END AS pending_id
 FROM feishu_inbox i JOIN feishu_bindings b ON b.id=i.binding_id
 LEFT JOIN manager_chat_turns sender ON sender.id=(
   SELECT t.id FROM manager_work_result_stages s JOIN manager_chat_turns t ON t.id=s.consumed_by AND t.work_id=s.work
   WHERE b.chat_type='p2p' AND s.original_turn=i.turn_id AND s.delivery_stage='' AND t.state='dispatched' ORDER BY t.sequence DESC LIMIT 1)
 LEFT JOIN events e ON e.source_key='manager-chat:'||sender.id AND e.kind='manager_chat.work'
 LEFT JOIN pending_events stage_input ON stage_input.event_id=e.id AND stage_input.scope='work:'||sender.work_id
 WHERE i.app_id=? AND b.enabled AND b.unbound_at='' AND i.delivery_revoked_at=''
 AND NOT EXISTS(SELECT 1 FROM manager_chat_turns multi WHERE multi.id=i.turn_id AND multi.decision='delegate_work')
) `

// Each committed assignment follows only its own card's consumed stage. Count
// before looking up the pending input so a missing link cannot yield a partial result.
const independentDeliveryInputs = `WITH delivery_inputs AS (
 SELECT i.app_id,i.message_id,i.turn_id,i.received_at,b.chat_type,
 count(*) OVER(PARTITION BY i.app_id,i.message_id) AS item_count,'' AS suffix,
 EXISTS(SELECT 1 FROM manager_work_result_stages s WHERE s.original_turn=t.id AND s.work=d.work_id) AS staged,
 (SELECT p.id FROM manager_chat_result_dispatches next JOIN manager_chat_turns sender ON sender.id=next.sender
  JOIN events e ON e.source_key=next.source_key JOIN pending_events p ON p.event_id=e.id AND p.target=d.work_id
  WHERE next.original_turn=t.id AND next.work_id=d.work_id AND next.delivery_stage='' ORDER BY sender.sequence DESC LIMIT 1) AS pending_id
 FROM manager_chat_turns t JOIN feishu_inbox i ON i.turn_id=t.id
 JOIN feishu_bindings b ON b.id=i.binding_id AND b.chat_type='p2p'
 JOIN manager_chat_user_dispatches d ON d.original_turn=t.id
 WHERE t.decision='delegate_work' AND i.app_id=? AND b.enabled AND b.unbound_at='' AND i.delivery_revoked_at=''
 AND NOT EXISTS(SELECT 1 FROM feishu_outbox o WHERE o.app_id=i.app_id AND o.message_id=i.message_id AND o.kind='result')
) `

const deferredDeliveryInputs = `WITH delivery_inputs AS (
 SELECT i.app_id,i.message_id,i.turn_id,i.received_at,b.chat_type,0 AS item_count,'/'||d.delivery_stage AS suffix,
 1 AS staged,d.pending_id
 FROM manager_deferred_delivery_inputs d JOIN feishu_inbox i ON i.turn_id=d.original_turn
 JOIN feishu_bindings b ON b.id=i.binding_id AND b.chat_type='p2p'
 WHERE i.app_id=? AND b.enabled AND b.unbound_at='' AND i.delivery_revoked_at=''
) `

type deliveryPart struct {
	suffix                    string
	original, kind, text, run string
	count                     int
}

func (b *Bridge) collect(ctx context.Context) error {
	_, err := inTx(ctx, b.db, func(tx *sql.Tx) (struct{}, error) {
		// Keep the existing scan limit for single replies. An independent message
		// must see every admitted item before it can occupy its one result slot.
		for _, query := range []struct{ source, limit string }{{deliveryInputs, " LIMIT 30"}, {independentDeliveryInputs, ""}, {deferredDeliveryInputs, ""}} {
			results, err := b.settledParts(ctx, tx, query.source, query.limit)
			if err != nil {
				return struct{}{}, err
			}
			notices, err := b.terminalParts(ctx, tx, query.source, query.limit)
			if err != nil {
				return struct{}{}, err
			}
			type destination struct{ original, suffix string }
			byMessage := map[destination][]deliveryPart{}
			for _, p := range append(results, notices...) {
				key := destination{p.original, p.suffix}
				byMessage[key] = append(byMessage[key], p)
			}
			now := stamp(time.Now())
			for dest, parts := range byMessage {
				if n := parts[0].count; n != 0 && len(parts) != n {
					continue
				}
				var lines []string
				kind := "result"
				for _, p := range parts {
					lines = append(lines, p.text)
					if p.kind == "terminal" {
						kind = "terminal"
					}
				}
				body := strings.Join(lines, "\n\n")
				if dest.suffix != "" {
					body = "后续阶段 · " + body
				}
				if err := b.addReply(ctx, tx, dest.original, kind+dest.suffix, limitReply(body), now); err != nil {
					return struct{}{}, err
				}
				if dest.suffix != "" {
					// The outbox row and the Run that actually supplied it commit together.
					// An earlier receipt on this same message cannot confirm this delivery.
					if _, err := tx.ExecContext(ctx, "UPDATE feishu_outbox SET stage_run=? WHERE app_id=? AND message_id=? AND kind=? AND stage_run IS NULL", parts[0].run, b.appID, dest.original, kind+dest.suffix); err != nil {
						return struct{}{}, err
					}
				}
				if kind == "result" {
					if _, err := tx.ExecContext(ctx, "UPDATE feishu_outbox SET abandoned_at=? WHERE app_id=? AND message_id=? AND kind=? AND sent_at='' AND abandoned_at=''", now, b.appID, dest.original, "terminal"+dest.suffix); err != nil {
						return struct{}{}, err
					}
				}
			}
		}
		return struct{}{}, nil
	})
	return err
}

func (b *Bridge) settledParts(ctx context.Context, tx *sql.Tx, source, limit string) ([]deliveryPart, error) {
	rows, err := tx.QueryContext(ctx, source+`SELECT i.message_id,i.suffix,i.item_count,coalesce(r.id,''),r.checkpoint,
            CASE WHEN i.chat_type='p2p' AND i.turn_id IS NOT NULL AND r.role='worker' AND r.target_kind='work' THEN 1 ELSE 0 END,
            coalesce(r.cwd,''),coalesce(w.title,''),
            EXISTS(SELECT 1 FROM attentions a WHERE a.target_type='work' AND a.target_id=w.id AND a.state='open'),
            i.staged AND coalesce(w.status='paused',0),coalesce(wake.state,'')='failed',
            CASE WHEN wake.state='answered' AND wake.display_reply<>'' AND wake.run_id=''
              AND (wake.decision='reply' OR (wake.decision='update_work' AND wake.disposition='handoff_saved' AND wake.work_id=w.id))
              AND EXISTS(SELECT 1 FROM events e
                JOIN manager_chat_acp_prompts sent ON sent.turn_id=i.turn_id
                JOIN manager_chat_acp_prompts finished ON finished.turn_id=wake.id AND finished.session_id=sent.session_id
                WHERE e.source_key=wake.request_id AND e.kind='manager_chat.work_result' AND NOT e.retired
                  AND json_extract(e.payload,'$.input')=p.id AND json_extract(e.payload,'$.run')=r.id
                  AND json_extract(e.payload,'$.attempt')=r.attempt)
              THEN wake.display_reply ELSE '' END
            FROM delivery_inputs i
            JOIN pending_events p ON p.id=i.pending_id AND p.state='handled'
            LEFT JOIN runs r ON r.id=(SELECT x.run_id FROM run_inputs x JOIN runs settled ON settled.id=x.run_id
             WHERE x.pending_id=p.id AND settled.status='finished' AND settled.checkpoint<>''
               AND (i.suffix='' OR (settled.ended_at=p.updated_at AND settled.target=p.target AND settled.scope=p.scope))
               AND NOT EXISTS(SELECT 1 FROM json_each(settled.checkpoint,'$.unprocessed') WHERE value=p.id)
             ORDER BY settled.ended_at DESC LIMIT 1)
            LEFT JOIN work_items w ON w.id=r.target AND w.id=p.target AND i.chat_type='p2p'
            LEFT JOIN manager_chat_turns wake ON i.staged AND wake.request_id='global-work-result/'||p.id
            WHERE coalesce(wake.state,'') NOT IN ('queued','thinking')
              AND (i.item_count>0 OR NOT EXISTS(SELECT 1 FROM feishu_outbox o WHERE o.app_id=i.app_id AND o.message_id=i.message_id
                AND o.kind=(CASE WHEN wake.state='failed' THEN 'terminal' ELSE 'result' END)||i.suffix))
            ORDER BY i.received_at,i.message_id,p.id`+limit, b.appID)
	if err != nil {
		return nil, err
	}
	var ready []deliveryPart
	for rows.Next() {
		var original, suffix, run, cwd, title, managerReply string
		var count int
		var checkpoint sql.NullString
		var privateWorker, needsUser, paused, wakeFailed bool
		if err := rows.Scan(&original, &suffix, &count, &run, &checkpoint, &privateWorker, &cwd, &title, &needsUser, &paused, &wakeFailed, &managerReply); err != nil {
			rows.Close()
			return nil, err
		}
		if !checkpoint.Valid {
			continue
		}
		var cp struct {
			Summary string `json:"summary"`
			Next    string `json:"next"`
		}
		if err := json.Unmarshal([]byte(checkpoint.String), &cp); err != nil {
			rows.Close()
			return nil, err
		}
		if summary := strings.TrimSpace(cp.Summary); summary != "" {
			kind := "result"
			text := withDeliveryNext(summary, cp.Next)
			if privateWorker {
				text = privateWorkerResult(summary, managerReply, title, cwd, needsUser)
				if wakeFailed {
					kind = "terminal"
					text += "\nManager 续办失败，请查看原卡。"
				}
				if paused {
					text += "\n原工作已暂停。"
				}
			}
			ready = append(ready, deliveryPart{suffix, original, kind, limitReply(text), run, count})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return ready, nil
}

func (b *Bridge) terminalParts(ctx context.Context, tx *sql.Tx, source, limit string) ([]deliveryPart, error) {
	rows, err := tx.QueryContext(ctx, source+`SELECT i.message_id,i.suffix,i.item_count,p.target,r.id,r.status,r.needs_review,coalesce(w.status='paused',0)
		FROM delivery_inputs i
		JOIN pending_events p ON p.id=i.pending_id AND (p.state IN ('claimed','parked','cancelled') OR (i.staged AND p.state='queued'))
		JOIN runs r ON r.id=(
		    SELECT recent.id FROM runs recent
		    WHERE recent.id IN (SELECT x.run_id FROM run_inputs x WHERE x.pending_id=p.id
		                        UNION SELECT p.preferred_run WHERE p.preferred_run<>'')
		    ORDER BY recent.created_at DESC,recent.id LIMIT 1)
		LEFT JOIN work_items w ON i.staged AND w.id=p.target
		WHERE ((r.status IN ('failed','cancelled') AND r.ended_at<>'') OR (r.status='queued' AND w.status='paused'))
		  AND (i.item_count>0 OR NOT EXISTS(SELECT 1 FROM feishu_outbox o WHERE o.app_id=i.app_id AND o.message_id=i.message_id AND o.kind='terminal'||i.suffix))
		ORDER BY i.received_at,i.message_id,p.id`+limit, b.appID)
	if err != nil {
		return nil, err
	}
	var notices []deliveryPart
	for rows.Next() {
		var messageID, suffix, work, run, status string
		var count int
		var review, paused bool
		if err := rows.Scan(&messageID, &suffix, &count, &work, &run, &status, &review, &paused); err != nil {
			rows.Close()
			return nil, err
		}
		text := "执行未完成，可在 PMC 查看。"
		if status == "queued" && paused {
			text = "原工作已暂停，请在 PMC 查看。"
		} else if status == "cancelled" {
			text = "执行已取消。"
		} else if review {
			text = "执行需核对，请在 PMC 查看。"
		}
		if count > 0 {
			text = work + " — " + text
		}
		notices = append(notices, deliveryPart{suffix, messageID, "terminal", text, run, count})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return notices, nil
}

func limitReply(text string) string {
	const max = 20 << 10
	if len(text) <= max {
		return text
	}
	n := max
	for !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "\n…"
}

type outgoing struct {
	messageID, kind, uuid, text, first string
	cwd                                string
	attempts                           int
	delegation                         bool
}

func (b *Bridge) nextReply(ctx context.Context, now time.Time, turn string) (outgoing, error) {
	var reply outgoing
	var res outgoing
	err := b.db.QueryRowContext(ctx, `SELECT o.message_id,o.kind,o.uuid,o.text,o.first_attempt_at,o.attempts,
          coalesce(t.run_id<>'' OR (t.work_id<>'' AND t.disposition<>''),0),coalesce(r.cwd,'')
        FROM feishu_outbox o JOIN feishu_inbox i ON i.app_id=o.app_id AND i.message_id=o.message_id
        JOIN feishu_bindings b ON b.id=i.binding_id
        LEFT JOIN manager_chat_turns t ON t.id=i.turn_id LEFT JOIN runs r ON r.id=t.run_id
        WHERE o.app_id=? AND o.sent_at='' AND o.abandoned_at='' AND o.next_attempt_at<=?
          AND b.enabled AND b.unbound_at='' AND i.delivery_revoked_at=''
          AND (?='' OR (i.turn_id=? AND o.kind='chat' AND b.chat_type='p2p'))
          AND (o.kind IN ('pair','chat','chat_error') OR NOT EXISTS(SELECT 1 FROM feishu_outbox ack
            WHERE ack.app_id=o.app_id AND ack.message_id=o.message_id AND ack.kind='chat' AND ack.sent_at='' AND ack.abandoned_at=''))
        AND (instr(o.kind,'/')=0 OR NOT EXISTS(SELECT 1 FROM feishu_outbox initial
            WHERE initial.app_id=o.app_id AND initial.message_id=o.message_id AND initial.kind IN ('result','terminal')
            AND initial.sent_at='' AND initial.abandoned_at=''))
        ORDER BY o.next_attempt_at,o.message_id LIMIT 1`, b.appID, stamp(now), turn, turn).Scan(&res.messageID, &res.kind, &res.uuid, &res.text, &res.first, &res.attempts, &res.delegation, &res.cwd)
	if errors.Is(err, sql.ErrNoRows) {
		return reply, nil
	}
	return res, err
}

const replyWindow = 55 * time.Minute

func (b *Bridge) deliver(ctx context.Context) error {
	if err := b.collect(ctx); err != nil {
		return err
	}
	for range 10 {
		sent, err := b.deliverNext(ctx)
		if err != nil || !sent {
			return err
		}
	}
	return nil
}

func (b *Bridge) deliverNext(ctx context.Context) (bool, error) {
	return b.deliverTurnReply(ctx, "")
}

func (b *Bridge) deliverTurnReply(ctx context.Context, turn string) (bool, error) {
	b.delivery.Lock()
	defer b.delivery.Unlock()
	now := time.Now()
	r, err := b.nextReply(ctx, now, turn)
	if err != nil || r.messageID == "" {
		return false, err
	}
	if r.first != "" {
		first, err := time.Parse(timeLayout, r.first)
		if err != nil {
			return false, err
		}
		// The provider only deduplicates a UUID for one hour. Do not make
		// an uncertain send again after its deduplication window.
		if !now.Before(first.Add(replyWindow)) {
			_, err := b.db.ExecContext(ctx, "UPDATE feishu_outbox SET abandoned_at=? WHERE app_id=? AND message_id=? AND kind=?", stamp(now), b.appID, r.messageID, r.kind)
			return true, err
		}
	}
	if r.first == "" && (strings.HasPrefix(r.kind, "result") || strings.HasPrefix(r.kind, "terminal") || r.kind == "chat" && r.delegation) {
		r.text = limitReply(managerchat.DeliveryText(r.text, r.cwd))
	}
	delay := time.Second << min(r.attempts, 8)
	_, err = b.db.ExecContext(ctx, `UPDATE feishu_outbox SET attempts=attempts+1,text=?,next_attempt_at=?,
		first_attempt_at=CASE WHEN first_attempt_at='' THEN ? ELSE first_attempt_at END WHERE app_id=? AND message_id=? AND kind=?`,
		r.text, stamp(now.Add(delay)), stamp(now), b.appID, r.messageID, r.kind)
	if err != nil {
		return false, err
	}
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	id, err := b.transport.Reply(call, r.messageID, limitReply(r.text), r.uuid)
	if err != nil || id == "" {
		if permanentDeliveryError(err) {
			_, err := b.db.ExecContext(ctx, "UPDATE feishu_outbox SET abandoned_at=? WHERE app_id=? AND message_id=? AND kind=?", stamp(now), b.appID, r.messageID, r.kind)
			return true, err
		}
		return true, nil
	}
	// If shutdown arrives after an accepted reply, record acknowledgement
	// when possible. A restart still retries with the same provider UUID.
	commit, finish := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer finish()
	_, err = b.db.ExecContext(commit, "UPDATE feishu_outbox SET sent_at=?,reply_id=? WHERE app_id=? AND message_id=? AND kind=?", stamp(time.Now()), id, b.appID, r.messageID, r.kind)
	return true, err
}

func permanentDeliveryError(err error) bool {
	var rejected *FeishuAPIError
	if !errors.As(err, &rejected) {
		return false
	}
	switch rejected.HTTPStatus {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}
