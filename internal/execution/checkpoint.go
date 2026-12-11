package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func saveCheckpoint(ctx context.Context, db *sql.DB, token string, cp checkpoint) (Run, error) {
	cp.Summary = strings.TrimSpace(cp.Summary)
	var next string
	if cp.Next != nil {
		next = strings.TrimSpace(*cp.Next)
		cp.Next = &next
	}
	if cp.Summary == "" {
		return Run{}, invalid("summary is required")
	}
	switch cp.ProjectDisposition {
	case "", "no_action":
	case "waiting":
		if next == "" {
			return Run{}, invalid("project_disposition waiting requires the condition and who or what can resolve it in next")
		}
	default:
		return Run{}, invalid("project_disposition must be waiting, no_action or omitted")
	}
	if cp.WorkFollowup != "" && cp.WorkFollowup != "none" {
		return Run{}, invalid("work_followup must be none or omitted")
	}
	noWorkFollowup := cp.WorkFollowup == "none"
	if noWorkFollowup && (next != "" || cp.Immediate || cp.After != "" || len(cp.Unprocessed) != 0) {
		return Run{}, invalid("work_followup none conflicts with continuation instructions or unprocessed inputs")
	}
	if cp.ReadyWork != "" && (next == "" || cp.CheckDelegations || len(cp.Unprocessed) > 0 || cp.WorkFollowup != "" || cp.Immediate && cp.ProjectDisposition != "") {
		return Run{}, invalid("ready_work requires one concrete Work and next instructions without another arrangement")
	}
	cp.ReviewPurpose = strings.Join(strings.Fields(cp.ReviewPurpose), " ")
	cp.ReviewWork = strings.TrimSpace(cp.ReviewWork)
	if cp.ReviewWork != "" && cp.ReviewPurpose == "" {
		return Run{}, invalid("review_work requires review_purpose")
	}
	if cp.ReviewPurpose != "" && (next == "" || cp.After == "" || cp.ReadyWork != "" || cp.Immediate || cp.CheckDelegations || len(cp.Unprocessed) > 0 || cp.WorkFollowup != "") {
		return Run{}, invalid("review_purpose requires after and a condition to check in next, without another arrangement")
	}
	if cp.CheckDelegations {
		if cp.After == "" || next != "" {
			return Run{}, invalid("use check_delegations with after and without next")
		}
		next = delegationCheckPrompt
		cp.Next = &next
	}
	if cp.Immediate && cp.After != "" {
		return Run{}, invalid("choose immediate or after")
	}
	if (cp.Immediate || cp.After != "") && next == "" {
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
		grantRun := strings.HasPrefix(r.scope, projectGrantScope)
		if cp.ProjectDisposition != "" && !grantRun {
			return Run{}, conflict("project_disposition requires an ongoing project delegation")
		}
		if cp.ReviewPurpose != "" && !grantRun {
			return Run{}, conflict("review_purpose requires an ongoing project delegation")
		}
		if grantRun && ((cp.Immediate || cp.After != "") && cp.ReadyWork == "" && cp.ReviewPurpose == "" || len(cp.Unprocessed) > 0) {
			return Run{}, invalid("use the original result return, a ready Work, or a purposeful one-time review for this continuing project delegation")
		}
		if cp.Immediate || cp.After != "" || len(cp.Unprocessed) > 0 {
			if err := preventDelegationCheckFollowup(ctx, tx, r.ID); err != nil {
				return Run{}, err
			}
		}
		workID, workScoped := strings.CutPrefix(r.scope, "work:")
		writeContinuation := !workScoped || cp.Next != nil
		if noWorkFollowup {
			if r.Role != "worker" || r.TargetKind != "work" || r.scope != "work:"+r.Target {
				return Run{}, invalid("work_followup requires a Worker directly assigned to the Work")
			}
			writeContinuation = false
			if replace && len(r.Checkpoint) != 0 {
				var changed bool
				err := tx.QueryRowContext(ctx, `SELECT updated_at>?, EXISTS (
				SELECT 1 FROM continuations c WHERE c.scope=? AND c.run_id=? AND c.updated_at=w.updated_at
			) FROM work_items w WHERE id=?`, r.CreatedAt, continuationScope(r), r.ID, r.Target).Scan(&changed, &writeContinuation)
				if err != nil {
					return Run{}, err
				}
				if changed && !writeContinuation {
					return Run{}, conflict("Work changed since this execution was requested")
				}
			}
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
		var scheduleID, pendingID string
		scheduleToReplace := r.HandoffSchedule
		if scheduleToReplace != "" {
			var previous checkpoint
			if err := json.Unmarshal(r.Checkpoint, &previous); err != nil {
				return Run{}, err
			}
			if previous.ReviewPurpose != "" {
				saved, err := getSchedule(ctx, tx, scheduleToReplace)
				if err != nil {
					return Run{}, err
				}
				if saved.State != "cancelled" {
					return Run{}, conflict("this checkpoint already owns a purposeful review; cancel its schedule explicitly before replacing it")
				}
				scheduleToReplace = ""
			}
		}
		if scheduleToReplace != "" {
			// Checkpoint schedules are created at revision 1. A subsequent edit
			// belongs to its author and survives an attempted withdrawal.
			res, err := tx.ExecContext(ctx, "UPDATE schedules SET state='cancelled',revision=revision+1,updated_at=? WHERE id=? AND revision=1", nowText, r.HandoffSchedule)
			if err != nil {
				return Run{}, err
			}
			if n, err := res.RowsAffected(); err != nil {
				return Run{}, err
			} else if n == 0 {
				return Run{}, conflict("checkpoint schedule changed since it was created")
			}
			if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE schedule_id=? AND state='queued'", nowText, r.HandoffSchedule); err != nil {
				return Run{}, err
			}
		}
		if r.HandoffPending != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE id=? AND state IN ('queued','parked')", nowText, r.HandoffPending); err != nil {
				return Run{}, err
			}
		}
		if cp.After != "" || cp.Immediate || noWorkFollowup {
			if r.TargetKind == "artifact" {
				current, err := dispatchScope(ctx, tx, r.Dispatch, r.ID)
				if err != nil {
					return Run{}, err
				}
				if r.scope != current {
					return Run{}, conflict("artifact's primary responsibility changed during this execution")
				}
			}
			eligible, err := hasClaimedInput(ctx, tx, r.ID)
			if err != nil {
				return Run{}, err
			}
			if !eligible {
				return Run{}, conflict("this execution's inputs were revoked")
			}
			if cp.Immediate && cp.ReadyWork == "" {
				var newInputs int
				err := tx.QueryRowContext(ctx, "SELECT count(*)"+pendingJoin+`
					JOIN run_inputs i ON p.id=i.pending_id WHERE i.run_id=? AND p.state='claimed' AND NOT e.retired AND e.kind<>'run.continuation'`, r.ID).Scan(&newInputs)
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
		var timed Schedule
		if cp.After != "" {
			role, kind, target, session, profile, cwd := r.Role, r.TargetKind, r.Target, r.SessionID, r.Profile, r.CWD
			schedule, err := upsertSchedule(ctx, tx, "", scheduleChange{TargetKind: &kind, Target: &target, ProjectID: &r.ProjectID, Role: &role, Profile: &profile, SessionID: &session, CWD: &cwd, Prompt: &next, After: &cp.After, modelFromRun: r.ModelSelection}, now)
			if err != nil {
				return Run{}, err
			}
			scheduleID = schedule.ID
			timed = schedule
			if cp.CheckDelegations {
				if err := armDelegationCheck(ctx, tx, r, scheduleID, nowText); err != nil {
					return Run{}, err
				}
			}
		}
		if cp.ReadyWork != "" {
			pendingID, err = parkProjectReady(ctx, tx, r, cp.ReadyWork, next, nowText, timed, cp.Immediate)
			if err != nil {
				return Run{}, err
			}
		}
		if cp.ReviewPurpose != "" {
			pendingID, err = parkProjectReview(ctx, tx, r, cp.ReviewPurpose, cp.ReviewWork, next, nowText, timed)
			if err != nil {
				return Run{}, err
			}
		}
		if cp.Immediate && cp.ReadyWork == "" {
			d := r.Dispatch
			d.Prompt = next
			event, _, err := insertEvent(ctx, tx, platform.ID("checkpoint:"+r.ID), "run.continuation", "", marshal(map[string]string{"run_id": r.ID, "instruction": next}), true, nowText)
			if err != nil {
				return Run{}, err
			}
			pendingID, err = enqueue(ctx, tx, d, r.scope, event, "", 0, "", nowText)
			if err != nil {
				return Run{}, err
			}
		}
		// A Work-level receipt leaves independent instructions intact. Replacement
		// may withdraw an earlier handoff only while this Run still owns it.
		if writeContinuation {
			if _, err := tx.ExecContext(ctx, `INSERT INTO continuations(scope,text,run_id,updated_at) VALUES(?,?,?,?) ON CONFLICT(scope) DO UPDATE SET text=excluded.text,run_id=excluded.run_id,updated_at=excluded.updated_at`, continuationScope(r), next, r.ID, nowText); err != nil {
				return Run{}, err
			}
			if workScoped {
				if _, err := tx.ExecContext(ctx, "UPDATE work_items SET continuation_md=?,revision=revision+1,updated_at=? WHERE id=?", next, nowText, workID); err != nil {
					return Run{}, err
				}
				// A negative Work receipt cannot supersede a stage owner's explicit action.
				if !noWorkFollowup {
					if err := platform.Activity(platform.WithActor(ctx, r.ID), tx, platform.WorkHandoffSaved, workID, "Saved Work handoff"); err != nil {
						return Run{}, err
					}
				}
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

func hasClaimedInput(ctx context.Context, tx *sql.Tx, runID string) (bool, error) {
	var eligible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+pendingJoin+`
  JOIN run_inputs i ON p.id=i.pending_id WHERE i.run_id=? AND p.state='claimed' AND NOT e.retired)`, runID).Scan(&eligible)
	return eligible, err
}
