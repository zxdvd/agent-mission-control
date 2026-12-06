package managerchat

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"log/slog"
	"slices"
	"sync"
)

//go:embed deferred_stages.sql
var DeferredStagesMigration string

// Only choices actually shown to this ACP prompt can be consumed. These are
// opaque ids; the originating instruction and result stay on their own card.
type deferredOffers struct {
	mu      sync.Mutex
	offered bool
	ids     []string
}

func deferredCandidates(ctx context.Context, q reader, in ReasoningInput, exclude string, firstOnly bool) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,original_turn,origin FROM manager_available_deferred_stages WHERE work<>? ORDER BY id`, exclude)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, original, origin string
		if err := rows.Scan(&id, &original, &origin); err != nil {
			return nil, err
		}
		fact := workResult{originalTurn: original, private: origin == "private"}
		if err := fact.checkOrigin(ctx, q, in.privateReplies); errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return nil, err
		}
		ids = append(ids, id)
		if firstOnly {
			break
		}
	}
	return ids, rows.Err()
}

func hasDeferredStages(ctx context.Context, db *sql.DB, in ReasoningInput, cwd string) bool {
	ids, err := transaction(ctx, db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) ([]string, error) {
		var sameDirectory bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM manager_chat_acp_session WHERE singleton=1 AND cwd=?)", cwd).Scan(&sameDirectory); err != nil || !sameDirectory {
			return nil, err
		}
		return deferredCandidates(ctx, tx, in, "", true)
	})
	return err == nil && len(ids) > 0
}

func (d *deferredOffers) offer(ctx context.Context, q reader, in ReasoningInput, exclude string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.offered {
		return d.ids, nil
	}
	ids, err := deferredCandidates(ctx, q, in, exclude, false)
	if err == nil {
		d.ids = ids
		d.offered = true
	}
	return ids, err
}

func retainStages(ctx context.Context, tx *sql.Tx, in ReasoningInput, ids []string) error {
	f := in.workResult
	for _, id := range ids {
		_, err := tx.ExecContext(ctx, `UPDATE manager_work_result_stages SET retained_by=?,retained_revision=?
    WHERE original_turn=? AND work=? AND id=? AND allow_later AND retained_by IS NULL AND consumed_by IS NULL`, in.TurnID, f.revision, f.originalTurn, f.Work, id)
		if err != nil {
			return err
		}
	}
	return nil
}

func resumeOfferedStages(ctx context.Context, tx *sql.Tx, in ReasoningInput, ids []string) error {
	in.deferred.mu.Lock()
	defer in.deferred.mu.Unlock()
	if in.Message.origin == "private" {
		if err := checkAssignmentOrigin(ctx, tx, in); err != nil {
			return nil
		}
	}
	for _, id := range ids {
		if !slices.Contains(in.deferred.ids, id) {
			continue
		}
		// Failure to take optional work must not undo the primary response or receipt.
		if _, err := tx.ExecContext(ctx, "SAVEPOINT resume_stage"); err != nil {
			return err
		}
		if err := resumeStage(ctx, tx, in, id); err != nil {
			if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO resume_stage"); rollbackErr != nil {
				return rollbackErr
			}
			if !errors.Is(err, sql.ErrNoRows) {
				slog.WarnContext(ctx, "Retained Worker stage not admitted")
			}
		}
		if _, err := tx.ExecContext(ctx, "RELEASE resume_stage"); err != nil {
			return err
		}
	}
	return nil
}

func resumeStage(ctx context.Context, tx *sql.Tx, in ReasoningInput, id string) error {
	var fact workResult
	var stage workerStage
	var origin string
	err := tx.QueryRowContext(ctx, `SELECT d.original_turn,d.work,d.run,d.origin,d.instruction,d.require_prior_session,json_extract(r.checkpoint,'$.summary')
 FROM manager_available_deferred_stages d JOIN runs r ON r.id=d.run
 JOIN manager_chat_acp_prompts p ON p.turn_id=? AND p.session_id=d.session_id WHERE d.id=?`, in.TurnID, id).
		Scan(&fact.originalTurn, &fact.Work, &fact.Run, &origin, &stage.Instruction, &stage.RequirePriorSession, &fact.Summary)
	if err != nil {
		return err
	}
	fact.private = origin == "private"
	if err = fact.checkOrigin(ctx, tx, in.privateReplies); err != nil {
		return err
	}
	links, err := queueAuthorizedStage(ctx, tx, id, fact, stage)
	if err != nil {
		return err
	}
	var claimed string
	return tx.QueryRowContext(ctx, `UPDATE manager_work_result_stages SET resumed_by=?,resumed_run=?,delivery_stage=id
 WHERE id=? AND resumed_by IS NULL AND retained_by IS NOT NULL AND consumed_by IS NULL RETURNING id`, in.TurnID, links.RunID, id).Scan(&claimed)
}

type deferredResult struct {
	Work    string `json:"work_id"`
	Run     string `json:"run_id"`
	Summary string `json:"summary"`
}

func attachDeferredResults(ctx context.Context, tx *sql.Tx, t *Turn) error {
	rows, err := tx.QueryContext(ctx, `SELECT d.work_id,r.id,r.cwd,json_extract(r.checkpoint,'$.summary')
 FROM manager_deferred_delivery_inputs d JOIN manager_chat_turns origin ON origin.id=d.original_turn
 JOIN pending_events p ON p.id=d.pending_id AND p.state='handled'
 JOIN run_inputs i ON i.pending_id=p.id JOIN runs r ON r.id=i.run_id AND r.status='finished' AND r.ended_at=p.updated_at
 AND r.role='worker' AND r.target_kind='work' AND r.target=p.target AND r.scope=p.scope
 LEFT JOIN manager_chat_turns wake ON wake.request_id='global-work-result/'||p.id
 WHERE d.original_turn=? AND json_extract(origin.request_json,'$.origin')='web' AND coalesce(wake.state,'') NOT IN ('thinking','queued')
 AND json_valid(r.checkpoint) AND trim(json_extract(r.checkpoint,'$.summary'))<>'' AND NOT EXISTS(SELECT 1 FROM json_each(r.checkpoint,'$.unprocessed') WHERE value=p.id)
 ORDER BY r.ended_at,r.id`, t.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var result deferredResult
		var cwd, summary string
		if err := rows.Scan(&result.Work, &result.Run, &cwd, &summary); err != nil {
			return err
		}
		result.Summary = DeliveryExcerpt(summary, cwd, 240)
		t.DeferredResults = append(t.DeferredResults, result)
	}
	return rows.Err()
}
