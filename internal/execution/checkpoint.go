package execution

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func saveCheckpoint(ctx context.Context, db *sql.DB, token string, cp checkpoint) (Run, error) {
	cp.Summary = strings.TrimSpace(cp.Summary)
	cp.Next = strings.TrimSpace(cp.Next)
	if cp.Summary == "" {
		return Run{}, invalid("summary is required")
	}
	if cp.Immediate && cp.After != "" {
		return Run{}, invalid("choose immediate or after")
	}
	if (cp.Immediate || cp.After != "") && cp.Next == "" {
		return Run{}, invalid("an execution arrangement requires next instructions")
	}
	slices.Sort(cp.Unprocessed)
	cp.Unprocessed = slices.Compact(cp.Unprocessed)
	replace := cp.Replace
	cp.Replace = false
	payload := marshal(cp)
	return record(ctx, db, func(tx *sql.Tx) (Run, error) {
		r, hash, err := lookupContext(ctx, tx, token)
		if err != nil {
			return Run{}, err
		}
		if hash == r.contextHash && string(r.Checkpoint) == payload {
			return r, nil
		}
		if !activeContext(r, hash) {
			return Run{}, ErrStaleExecutionContext
		}
		if len(r.Checkpoint) != 0 && !replace {
			return Run{}, conflict("checkpoint already exists; use replace to amend it")
		}
		for _, id := range cp.Unprocessed {
			var exists string
			err := tx.QueryRowContext(ctx, "SELECT pending_id FROM run_inputs WHERE run_id=? AND pending_id=?", r.ID, id).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return Run{}, invalid("unprocessed input does not belong to this run")
			}
			if err != nil {
				return Run{}, err
			}
		}
		now := time.Now()
		nowText := stamp(now)
		var followup, scheduleID, pendingID string
		if r.HandoffSchedule != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE schedules SET state='cancelled',revision=revision+1,updated_at=? WHERE id=?", nowText, r.HandoffSchedule); err != nil {
				return Run{}, err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE schedule_id=? AND state='queued'", nowText, r.HandoffSchedule); err != nil {
				return Run{}, err
			}
		}
		if r.HandoffPending != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE id=? AND state='queued'", nowText, r.HandoffPending); err != nil {
				return Run{}, err
			}
		}
		if cp.After != "" || cp.Immediate {
			if r.TargetKind == "artifact" {
				current, err := dispatchScope(ctx, tx, r.Dispatch, r.ID)
				if err != nil {
					return Run{}, err
				}
				if r.scope != current {
					return Run{}, conflict("artifact's primary responsibility changed during this execution")
				}
			}
			var eligible int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id WHERE i.run_id=? AND p.state='claimed'`, r.ID).Scan(&eligible); err != nil {
				return Run{}, err
			}
			if eligible == 0 {
				return Run{}, conflict("this execution's inputs were revoked")
			}
			if cp.Immediate {
				var newInputs int
				err := tx.QueryRowContext(ctx, `SELECT count(*) FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id JOIN events e ON e.id=p.event_id WHERE i.run_id=? AND p.state='claimed' AND e.kind<>'run.continuation'`, r.ID).Scan(&newInputs)
				if err != nil {
					return Run{}, err
				}
				if newInputs == 0 {
					return Run{}, conflict("automatic continuation requires new inputs; use a time arrangement for a deferred follow-up")
				}
			}
			if r.ManualHold {
				return Run{}, conflict("execution is under manual control")
			}
		}
		if cp.After != "" {
			role, kind, target, session, profile, cwd := r.Role, r.TargetKind, r.Target, r.SessionID, r.Profile, r.CWD
			schedule, err := upsertSchedule(ctx, tx, "", scheduleChange{TargetKind: &kind, Target: &target, ProjectID: &r.ProjectID, Role: &role, Profile: &profile, SessionID: &session, CWD: &cwd, Prompt: &cp.Next, After: &cp.After, modelFromRun: r.ModelSelection}, now)
			if err != nil {
				return Run{}, err
			}
			scheduleID = schedule.ID
		}
		if cp.Immediate {
			d := r.Dispatch
			d.Prompt = cp.Next
			event, _, err := insertEvent(ctx, tx, platform.ID("checkpoint:"+r.ID), "run.continuation", "", marshal(map[string]string{"run_id": r.ID, "instruction": cp.Next}), true, nowText)
			if err != nil {
				return Run{}, err
			}
			pendingID, err = enqueue(ctx, tx, d, r.scope, event, "", 0, "", nowText)
			if err != nil {
				return Run{}, err
			}
		}
		if cp.Next != "" {
			followup = cp.Next
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO continuations(scope,text,run_id,updated_at) VALUES(?,?,?,?) ON CONFLICT(scope) DO UPDATE SET text=excluded.text,run_id=excluded.run_id,updated_at=excluded.updated_at`, continuationScope(r), followup, r.ID, nowText); err != nil {
			return Run{}, err
		}
		if strings.HasPrefix(r.scope, "work:") {
			workID := strings.TrimPrefix(r.scope, "work:")
			if _, err := tx.ExecContext(ctx, "UPDATE work_items SET continuation_md=?,revision=revision+1,updated_at=? WHERE id=?", followup, nowText, workID); err != nil {
				return Run{}, err
			}
			if err := platform.Activity(ctx, tx, platform.WorkHandoffSaved, workID, "Saved Work handoff"); err != nil {
				return Run{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET checkpoint=?,handoff_schedule=?,handoff_pending=?,updated_at=? WHERE id=?", payload, scheduleID, pendingID, nowText, r.ID); err != nil {
			return Run{}, err
		}
		if err := platform.Activity(ctx, tx, "run.checkpoint", r.ID, cp.Summary); err != nil {
			return Run{}, err
		}
		return getRun(ctx, tx, r.ID)
	})
}
