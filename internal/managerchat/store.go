package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// Migration stores one ordered Web conversation with a durable receipt per
// operator message. Work and Run IDs point at the existing execution ledger.
const Migration = `-- +goose Up
CREATE TABLE manager_chat_turns (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    request_id TEXT NOT NULL UNIQUE,
    request_json TEXT NOT NULL,
    text TEXT NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('queued','thinking','answered','dispatched','failed')),
    attempt INTEGER NOT NULL DEFAULT 0,
    reply TEXT NOT NULL DEFAULT '',
    decision TEXT NOT NULL DEFAULT '',
    disposition TEXT NOT NULL DEFAULT '',
    focus_json TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    work_id TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    blocking_run_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX manager_chat_pending_idx ON manager_chat_turns(sequence) WHERE state IN ('queued','thinking');

ALTER TABLE run_contexts ADD COLUMN revoked INTEGER NOT NULL DEFAULT 0;
-- +goose StatementBegin
CREATE TRIGGER revoke_superseded_context AFTER UPDATE OF context_hash ON runs
WHEN OLD.context_hash<>'' AND NEW.context_hash=''
BEGIN
    UPDATE run_contexts SET revoked=1 WHERE hash=OLD.context_hash AND run_id=OLD.id;
END;
-- +goose StatementEnd
`

// ProjectReceiptMigration links Manager project actions to saved mission records.
const ProjectReceiptMigration = `-- +goose Up
ALTER TABLE manager_chat_turns ADD COLUMN project_id TEXT REFERENCES missions(id);
`

type scanner interface{ Scan(...any) error }

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const DisplayReplyMigration = `-- +goose Up
ALTER TABLE manager_chat_turns ADD COLUMN display_reply TEXT NOT NULL DEFAULT '';
`

// The conversation displays its committed origin reply or its Work-only clarification.
// t.reply still records the final decision or business receipt.
const conversationReply = `CASE WHEN t.display_reply<>'' AND (t.decision='clarify' OR json_extract(t.request_json,'$.origin') IN ('web','private')) THEN t.display_reply ELSE t.reply END`
const turnPrefix = `SELECT t.sequence,t.attempt,t.id,t.request_id,t.text,t.state,` + conversationReply + ","
const turnFields = turnPrefix + "''" + turnSuffix
const detailDisplayFields = turnPrefix + "t.display_reply" + turnSuffix

// A single domain dispatch uses the originating turn ID as its dispatch request ID.
// Reading that receipt also links previously answered Web messages.
const turnSuffix = `,t.reply_refs,t.decision,
    t.disposition,t.focus_json,t.error_code,t.error_message,COALESCE(p.id,''),COALESCE(p.title,''),t.work_id,COALESCE(r.id,t.run_id),t.blocking_run_id,
    COALESCE(w.title,''),COALESCE(w.status,''),COALESCE(r.status,''),
    CASE WHEN json_valid(r.checkpoint) THEN COALESCE(json_extract(r.checkpoint,'$.summary'),'') ELSE '' END,
    COALESCE(r.error,''),COALESCE(r.needs_review,0),t.created_at,t.updated_at,COALESCE(d.action_json,''),
    d.state='pending' AND d.consumed_by IS NULL
    FROM manager_chat_turns t LEFT JOIN missions p ON p.id=t.project_id AND p.kind='project'
    LEFT JOIN work_items w ON w.id=t.work_id
    LEFT JOIN manager_chat_domain_receipts d ON d.turn_id=t.id AND d.state<>'executing'
    LEFT JOIN runs r ON r.id=CASE WHEN t.run_id<>'' THEN t.run_id
        WHEN d.state='finished' AND json_extract(d.action_json,'$.name')='create_run'
          AND json_extract(d.action_json,'$.status')='completed'
          AND json_extract(t.request_json,'$.origin')='web' AND ` + detailWorkSQL + `=''
        THEN (SELECT run_id FROM dispatch_requests WHERE request_id=t.id) END
        AND (t.run_id<>'' OR r.target_kind='manager')`

func scanTurn(row scanner) (Turn, error) {
	var turn Turn
	var focus, code, message, action, replyRefs string
	var confirmationPending sql.NullBool
	err := row.Scan(&turn.Sequence, &turn.attempt, &turn.ID, &turn.RequestID, &turn.Text,
		&turn.State, &turn.Reply, &turn.DisplayReply, &replyRefs, &turn.Decision, &turn.Disposition, &focus, &code, &message, &turn.ProjectID, &turn.ProjectTitle,
		&turn.WorkID, &turn.RunID, &turn.BlockingRunID, &turn.WorkTitle, &turn.WorkStatus,
		&turn.RunStatus, &turn.RunSummary, &turn.RunError, &turn.RunNeedsReview, &turn.CreatedAt, &turn.UpdatedAt,
		&action, &confirmationPending)
	if err != nil {
		return turn, err
	}
	if err := json.Unmarshal([]byte(replyRefs), &turn.ReplyRefs); err != nil {
		return Turn{}, err
	}
	if code != "" {
		turn.Error = &Failure{Code: code, Message: message}
	}
	if action != "" {
		if err := json.Unmarshal([]byte(action), &turn.Action); err != nil {
			return turn, err
		}
		turn.Action.ConfirmationPending = confirmationPending.Bool
	}
	if focus != "" {
		err = json.Unmarshal([]byte(focus), &turn.Focus)
	}
	return turn, err
}

// Older conversation turns have no detail_work_id and retain the global scope.
const detailWorkSQL = `COALESCE(json_extract(request_json,'$.detail_work_id'),'')`

// Index the detail lookup without rewriting existing saved messages.
const DetailWorkMigration = `-- +goose Up
CREATE INDEX manager_chat_detail_sequence ON manager_chat_turns(` + detailWorkSQL + `, sequence DESC);
`

func listTurns(ctx context.Context, q reader, before int64, limit int, detailWork, fields string) ([]Turn, error) {
	rows, err := q.QueryContext(ctx, fields+` WHERE t.sequence<? AND `+detailWorkSQL+`=? ORDER BY t.sequence DESC LIMIT ?`, before, detailWork, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := make([]Turn, 0, limit)
	for rows.Next() {
		turn, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		turns = append(turns, turn)
	}
	return turns, rows.Err()
}

func turnByID(ctx context.Context, q reader, id string) (Turn, error) {
	return scanTurn(q.QueryRowContext(ctx, turnFields+` WHERE t.id=?`, id))
}

type conversationFocus struct {
	CurrentWorkID string     `json:"current_work_id,omitempty"`
	CurrentRunID  string     `json:"current_run_id,omitempty"`
	CurrentFocus  *Reference `json:"current_focus,omitempty"`
}

func activeFocus(ctx context.Context, q reader, before int64) (conversationFocus, error) {
	var focus conversationFocus
	err := q.QueryRowContext(ctx, `SELECT t.work_id, COALESCE((
		SELECT r.run_id FROM manager_chat_turns r
		WHERE r.sequence<=t.sequence AND `+detailWorkSQL+`='' AND r.work_id=t.work_id AND r.run_id<>'' ORDER BY r.sequence DESC LIMIT 1
	),'') FROM manager_chat_turns t WHERE t.sequence<? AND `+detailWorkSQL+`='' AND t.work_id<>'' ORDER BY t.sequence DESC LIMIT 1`,
		before).Scan(&focus.CurrentWorkID, &focus.CurrentRunID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return focus, err
	}
	var encoded string
	err = q.QueryRowContext(ctx, `SELECT focus_json FROM manager_chat_turns
		WHERE sequence<? AND `+detailWorkSQL+`='' AND focus_json<>'' ORDER BY sequence DESC LIMIT 1`, before).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return focus, nil
	}
	if err != nil {
		return focus, err
	}
	err = json.Unmarshal([]byte(encoded), &focus.CurrentFocus)
	if !retainsWorkContext(focus.CurrentFocus) {
		focus.CurrentWorkID, focus.CurrentRunID = "", ""
	}
	return focus, err
}

type conversationPage struct {
	conversationFocus
	Items      []Turn          `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
	Facts      json.RawMessage `json:"facts,omitempty"`
	FactsError *Failure        `json:"facts_error,omitempty"`
}

func loadPage(ctx context.Context, db *sql.DB, before int64, limit int, detailWork string, includeDisplay bool) (conversationPage, error) {
	return transaction(ctx, db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) (conversationPage, error) {
		fields := turnFields
		if includeDisplay && detailWork != "" {
			fields = detailDisplayFields
		}
		items, err := listTurns(ctx, tx, before, limit+1, detailWork, fields)
		if err != nil {
			return conversationPage{}, err
		}
		result := conversationPage{}
		if len(items) > limit {
			items = items[:limit]
			result.NextCursor = strconv.FormatInt(items[limit-1].Sequence, 10)
		}
		slices.Reverse(items)
		result.Items = items
		if detailWork != "" {
			for i := range items {
				items[i].Worker, err = readWorkerReceipt(ctx, tx, items[i])
				if err != nil {
					return result, err
				}
			}
			return result, nil
		}
		for i := range items {
			if err := attachSettledSummaries(ctx, tx, &items[i]); err != nil {
				return result, err
			}
		}
		result.conversationFocus, err = activeFocus(ctx, tx, math.MaxInt64)
		if !retainsWorkAssignment(result.CurrentFocus, result.CurrentWorkID) {
			result.CurrentWorkID, result.CurrentRunID = "", ""
		}
		return result, err
	})
}

func transaction[T any](ctx context.Context, db *sql.DB, options *sql.TxOptions, run func(*sql.Tx) (T, error)) (T, error) {
	var empty T
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	result, err := run(tx)
	if err != nil {
		return empty, err
	}
	if err := tx.Commit(); err != nil {
		return empty, err
	}
	return result, nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

var errRequestConflict = errors.New("request ID was already used for a different message")
var errCannotRetry = errors.New("only the most recent failed message can be retried")

func receive(ctx context.Context, db *sql.DB, request Request) (Turn, error) {
	request.origin = "web"
	return transaction(ctx, db, nil, func(tx *sql.Tx) (Turn, error) {
		t, err := Enqueue(ctx, tx, request)
		if err != nil || (request.StopDelegationRevision == 0 && request.WakeDelegationRevision == 0) || t.State != "queued" {
			return t, err
		}
		// A receipt control is an authenticated operator action. It bypasses ACP.
		if _, err = tx.ExecContext(ctx, "UPDATE manager_chat_turns SET state='thinking',attempt=1 WHERE id=?", t.ID); err != nil {
			return Turn{}, err
		}
		click := job{TurnID: t.ID, Request: request, Attempt: 1}
		if request.WakeDelegationRevision != 0 {
			err = wakeProjectOwnerTx(ctx, tx, click)
		} else {
			g := execution.ProjectDelegationReceipt{AcceptedTurn: request.ConfirmTurnID, Project: request.ProjectID, Revision: request.StopDelegationRevision}
			err = confirmProjectChangeTx(ctx, tx, click, projectChange{Grant: g, Mode: "stop"}, "")
		}
		if err != nil {
			return Turn{}, err
		}
		return turnByID(ctx, tx, t.ID)
	})
}

// EnqueuePrivate is called after verifying the Feishu private inbound binding.
func EnqueuePrivate(ctx context.Context, tx *sql.Tx, request Request) (Turn, error) {
	request.origin = "private"
	return Enqueue(ctx, tx, request)
}

// EnqueueGroupReply is called after the bridge verifies a quoted group receipt.
func EnqueueGroupReply(ctx context.Context, tx *sql.Tx, request Request) (Turn, error) {
	request.origin = "group"
	return Enqueue(ctx, tx, request)
}

// Enqueue stores a Web or Feishu turn atomically with the caller's input receipt.
func Enqueue(ctx context.Context, tx *sql.Tx, request Request) (Turn, error) {
	if err := validateRequest(request); err != nil {
		return Turn{}, err
	}
	if request.StopDelegationRevision != 0 && request.origin != "web" {
		return Turn{}, errors.New("stopping a delegation requires its Web receipt")
	}
	if request.WakeDelegationRevision != 0 && request.origin != "web" {
		return Turn{}, errors.New("waking a delegation requires its Web receipt")
	}
	if form := requestSecureForm(request); form != "" {
		if request.StopDelegationRevision != 0 {
			return Turn{}, errors.New("a secure form cannot also stop a delegation")
		}
		if request.WakeDelegationRevision != 0 {
			return Turn{}, errors.New("a secure form cannot also wake a delegation")
		}
		safe := localizedDomain(job{Request: request}, "Credential entry moved to its secure Web form.", "凭据已转由网页专用表单处理。")
		request = Request{origin: request.origin, RequestID: request.RequestID, DetailWorkID: request.DetailWorkID, Text: safe, secureForm: form}
	}
	if request.ReplyToTurn != "" {
		var id string
		if err := tx.QueryRowContext(ctx, "SELECT id FROM manager_chat_turns WHERE id=?", request.ReplyToTurn).Scan(&id); err != nil {
			return Turn{}, err
		}
	}
	stored := storedRequest{Request: request, SecureForm: request.secureForm}
	original, err := json.Marshal(stored)
	if err != nil {
		return Turn{}, err
	}
	payload := original
	if request.origin != "" && (request.DetailWorkID == "" || request.origin == "group") {
		stored.Origin = request.origin
		payload, err = json.Marshal(stored)
		if err != nil {
			return Turn{}, err
		}
	}

	var id, previous string
	err = tx.QueryRowContext(ctx, `SELECT id,request_json FROM manager_chat_turns WHERE request_id=?`,
		request.RequestID).Scan(&id, &previous)
	if err == nil {
		// An old unmarked request keeps its identity and never gains a tool by replay.
		if previous != string(payload) && previous != string(original) {
			return Turn{}, errRequestConflict
		}
		return turnByID(ctx, tx, id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Turn{}, err
	}
	if request.DetailWorkID != "" {
		if _, err := canonicalReference(ctx, tx, Reference{Kind: "work", ID: request.DetailWorkID}); err != nil {
			return Turn{}, err
		}
	}
	id = platform.ID("MC")
	at := now()
	_, err = tx.ExecContext(ctx, `INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
			VALUES(?,?,?,?,'queued',?,?)`, id, request.RequestID, string(payload), request.Text, at, at)
	if err != nil {
		return Turn{}, err
	}
	return turnByID(ctx, tx, id)
}

func retry(ctx context.Context, db *sql.DB, id string) (Turn, error) {
	return transaction(ctx, db, nil, func(tx *sql.Tx) (Turn, error) {
		turn, err := turnByID(ctx, tx, id)
		if err != nil || turn.State == "queued" || turn.State == "thinking" {
			return turn, err
		}
		if turn.State != "failed" {
			// A retry may finish before its HTTP receipt reaches the client.
			if turn.attempt > 1 {
				return turn, nil
			}
			return Turn{}, errCannotRetry
		}
		result, err := tx.ExecContext(ctx, `UPDATE manager_chat_turns SET state='queued',error_code='',error_message='',updated_at=?
			WHERE id=? AND sequence=(SELECT MAX(sequence) FROM manager_chat_turns WHERE `+detailWorkSQL+`=(SELECT `+detailWorkSQL+` FROM manager_chat_turns WHERE id=?))`, now(), id, id)
		if err != nil {
			return Turn{}, err
		}
		rows, err := result.RowsAffected()
		if err == nil && rows == 0 {
			return Turn{}, errCannotRetry
		}
		if err != nil {
			return Turn{}, err
		}
		return turnByID(ctx, tx, id)
	})
}
