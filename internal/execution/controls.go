package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"sync"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const cancellationPending = platform.CancellationPendingError

// Launch and explicit controls share this per-run lock across their external calls.
// SQLite transactions remain short, and unrelated executions can proceed concurrently.
type runMutationLock struct {
	sync.Mutex
	users int
}

var runMutationLocks = struct {
	sync.Mutex
	byID map[string]*runMutationLock
}{byID: make(map[string]*runMutationLock)}

func lockRunMutation(id string) func() {
	runMutationLocks.Lock()
	entry := runMutationLocks.byID[id]
	if entry == nil {
		entry = &runMutationLock{}
		runMutationLocks.byID[id] = entry
	}
	entry.users++
	runMutationLocks.Unlock()
	entry.Lock()

	return func() {
		entry.Unlock()
		runMutationLocks.Lock()
		defer runMutationLocks.Unlock()
		entry.users--
		if entry.users == 0 {
			delete(runMutationLocks.byID, id)
		}
	}
}

type reconcileRequest struct {
	ConfirmedInactive    bool            `json:"confirmed_inactive"`
	Retry                bool            `json:"retry"`
	KeepScheduleID       json.RawMessage `json:"keep_schedule_id"`
	KeepScheduleRevision json.RawMessage `json:"keep_schedule_revision"`
}

func attemptMayBeActive(run Run) bool {
	return run.Status == "starting" || run.Status == "running" || run.Status == "unknown"
}

func setManualHold(ctx context.Context, tx *sql.Tx, run Run, hold bool, now string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE runs SET manual_hold=?,updated_at=? WHERE id=?", hold, now, run.ID); err != nil {
		return err
	}
	if run.SessionID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE sessions SET paused=EXISTS(
		SELECT 1 FROM runs WHERE session_id=? AND manual_hold),updated_at=? WHERE id=?`, run.SessionID, now, run.SessionID)
	return err
}

func holdRun(ctx context.Context, db *sql.DB, id string, hold bool) (Run, error) {
	defer lockRunMutation(id)()
	return record(ctx, db, func(tx *sql.Tx) (Run, error) {
		run, err := getRun(ctx, tx, id)
		if err == nil && run.LocationReason != "" {
			return Run{}, conflict("historical execution is unavailable on this host")
		}
		if err != nil {
			return Run{}, err
		}
		if !hold && (run.Status == "unknown" || run.NeedsReview || run.Error == cancellationPending || chatStopRequested(run)) {
			return Run{}, conflict("reconcile this execution before resuming it")
		}
		if hold && !attemptMayBeActive(run) && run.Status != "queued" && !run.NeedsReview {
			return Run{}, conflict("this execution has already ended")
		}
		if run.ManualHold == hold {
			return run, nil
		}
		if err := setManualHold(ctx, tx, run, hold, nowStamp()); err != nil {
			return Run{}, err
		}
		kind, message := "run.resumed", "Resumed automatic handling for the execution"
		if hold {
			kind, message = "run.taken_over", "Paused automatic handling for manual takeover"
		}
		if err := platform.Activity(ctx, tx, kind, id, message); err != nil {
			return Run{}, err
		}
		return getRun(ctx, tx, id)
	})
}

func disarmHandoffs(ctx context.Context, tx *sql.Tx, run Run, now string) error {
	if run.HandoffSchedule != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE schedules SET state='cancelled',revision=revision+1,updated_at=?
			WHERE id=? AND state<>'cancelled'`, now, run.HandoffSchedule); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
			WHERE schedule_id=? AND state IN ('queued','parked')`, now, run.HandoffSchedule); err != nil {
			return err
		}
	}
	if run.HandoffPending != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
			WHERE id=? AND state IN ('queued','parked')`, now, run.HandoffPending); err != nil {
			return err
		}
	}
	return nil
}

func cancelRun(ctx context.Context, db *sql.DB, id string) (Run, error) {
	defer lockRunMutation(id)()
	run, err := record(ctx, db, func(tx *sql.Tx) (Run, error) {
		run, err := getRun(ctx, tx, id)
		if err == nil && run.LocationReason != "" {
			return Run{}, conflict("historical execution is unavailable on this host")
		}
		if err != nil {
			return Run{}, err
		}
		switch {
		case run.Status == "queued":
			return cancelQueued(ctx, tx, run)
		case !attemptMayBeActive(run) || run.Error == cancellationPending || chatStopRequested(run):
			return run, nil
		}

		// Persist the hold before contacting the runtime so concurrent ticks cannot start new work.
		now := nowStamp()
		if err := setManualHold(ctx, tx, run, true, now); err != nil {
			return Run{}, err
		}
		if err := disarmHandoffs(ctx, tx, run, now); err != nil {
			return Run{}, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET error=? WHERE id=?", cancellationPending, id); err != nil {
			return Run{}, err
		}
		if err := platform.Activity(ctx, tx, "run.cancel_requested", id, "Requested cancellation of the active execution"); err != nil {
			return Run{}, err
		}
		return getRun(ctx, tx, id)
	})
	if err != nil || !attemptMayBeActive(run) {
		return run, err
	}

	cfg := loadRuntime()
	if cfg.disabled {
		return Run{}, reject(409, "runtime_disabled", "cancellation is held while automatic runtime is disabled")
	}
	if err := cfg.stop(ctx, run); err != nil {
		return Run{}, reject(409, "cancellation_unconfirmed", "could not stop the recorded execution; reconcile its runtime state")
	}
	terminal, err := cfg.inspect(ctx, run)
	if err != nil || terminal.State != "finished" {
		return Run{}, reject(409, "cancellation_unconfirmed", "wait for the recorded execution to stop, then retry cancellation or reconcile it")
	}
	if chatStopRequested(run) {
		if err := settleChatWorkStop(ctx, db, run, terminal, cfg.evidence(run)); err != nil {
			return Run{}, err
		}
		return getRun(ctx, db, run.ID)
	}

	return record(ctx, db, func(tx *sql.Tx) (Run, error) {
		current, err := getRun(ctx, tx, id)
		if err != nil {
			return Run{}, err
		}
		if current.Attempt != run.Attempt {
			return Run{}, conflict("execution attempt changed during cancellation")
		}
		if !attemptMayBeActive(current) {
			return current, nil
		}
		return closeCancelledAttempt(ctx, tx, current)
	})
}

func cancelQueued(ctx context.Context, tx *sql.Tx, run Run) (Run, error) {
	now := nowStamp()
	if err := cancelPreferredInputs(ctx, tx, run.ID, now); err != nil {
		return Run{}, err
	}
	if err := disarmHandoffs(ctx, tx, run, now); err != nil {
		return Run{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE runs SET status='cancelled',updated_at=?,ended_at=? WHERE id=?", now, now, run.ID); err != nil {
		return Run{}, err
	}
	if run.ManualHold {
		if err := setManualHold(ctx, tx, run, false, now); err != nil {
			return Run{}, err
		}
	}
	if err := platform.Activity(ctx, tx, "run.cancelled", run.ID, "Cancelled the queued execution"); err != nil {
		return Run{}, err
	}
	return getRun(ctx, tx, run.ID)
}

func cancelPreferredInputs(ctx context.Context, tx *sql.Tx, id, now string) error {
	_, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
		WHERE preferred_run=? AND state IN ('queued','claimed','parked')
		AND EXISTS (SELECT 1 FROM events e WHERE e.id=pending_events.event_id AND e.kind IN ('manual',?,?,?))`, now, id, channelInput, chatWorkInput, chatRevisionInput)
	return err
}

func closeCancelledAttempt(ctx context.Context, tx *sql.Tx, run Run) (Run, error) {
	now := nowStamp()
	if err := cancelPreferredInputs(ctx, tx, run.ID, now); err != nil {
		return Run{}, err
	}
	if err := parkRunInputs(ctx, tx, run.ID, now); err != nil {
		return Run{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',error='execution stopped. Review its result',slot='',
		needs_review=1,ended_at=?,updated_at=? WHERE id=?`, now, now, run.ID); err != nil {
		return Run{}, err
	}
	if err := platform.Activity(ctx, tx, "run.cancelled", run.ID, "Confirmed that the execution stopped. Its result still requires review"); err != nil {
		return Run{}, err
	}
	return getRun(ctx, tx, run.ID)
}

func validateHandoffToKeep(ctx context.Context, tx *sql.Tx, run Run, body reconcileRequest) error {
	var scheduleID string
	var revision int
	if json.Unmarshal(body.KeepScheduleID, &scheduleID) != nil || scheduleID == "" || json.Unmarshal(body.KeepScheduleRevision, &revision) != nil || revision < 1 || body.Retry {
		return invalid("keeping a handoff requires its schedule ID and positive revision, without retry")
	}
	if !body.ConfirmedInactive || run.Role != "manager" || run.Status != "failed" || run.EndedAt == "" || run.ManualHold {
		return conflict("keeping a handoff requires a confirmed, stopped, failed Manager execution outside manual control")
	}
	if run.HandoffSchedule != scheduleID {
		return conflict("this schedule is not the execution's checkpoint handoff")
	}
	s, err := getSchedule(ctx, tx, run.HandoffSchedule)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("the checkpoint schedule is missing")
	}
	if err != nil {
		return err
	}
	if s.ReviewBy == projectReviewBy {
		var purposeful bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
			WHERE p.schedule_id=? AND e.kind=?)`, s.ID, projectReviewInput).Scan(&purposeful)
		if err != nil {
			return err
		}
		if purposeful {
			return conflict("a purposeful project review requires a successfully settled checkpoint; this failed execution cannot keep it")
		}
	}
	if s.Revision != revision || s.State != "active" || s.NextDueAt == "" {
		return conflict("the checkpoint schedule changed or is no longer active; read it again")
	}
	if s.Role != run.Role || s.TargetKind != run.TargetKind || s.Target != run.Target || s.ProjectID != run.ProjectID {
		return conflict("the checkpoint schedule no longer belongs to the same Manager responsibility")
	}
	if err := validateSelectedProject(ctx, tx, s.ProjectID); err != nil {
		return err
	}
	if err := normalizeDispatch(ctx, tx, &s.Dispatch, false); err != nil {
		return err
	}
	if run.NeedsReview {
		eligible, err := hasClaimedInput(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		if !eligible {
			return conflict("the failed execution's inputs have been withdrawn")
		}
	}
	cfg := loadRuntime()
	if err := resolveDispatchCWD(ctx, tx, &s.Dispatch); err != nil {
		return err
	}
	s.CWD = effectiveCWD(s.CWD, cfg.cwd)
	if stat, err := os.Stat(s.CWD); err != nil || !stat.IsDir() {
		return conflict("the schedule's working directory is unavailable")
	}
	if s.SessionID != "" {
		_, available, err := compatibleSession(ctx, tx, cfg, s.Dispatch)
		if err != nil {
			return err
		}
		if !available {
			return conflict("the schedule's session is paused or incompatible")
		}
	}
	return nil
}

func reconcileRun(ctx context.Context, db *sql.DB, id string, body reconcileRequest) (Run, error) {
	defer lockRunMutation(id)()
	return record(ctx, db, func(tx *sql.Tx) (Run, error) {
		run, err := getRun(ctx, tx, id)
		if err == nil && run.LocationReason != "" {
			return Run{}, conflict("historical execution is unavailable on this host")
		}
		if err != nil {
			return Run{}, err
		}
		keepHandoff := body.KeepScheduleID != nil || body.KeepScheduleRevision != nil
		if keepHandoff {
			if err := validateHandoffToKeep(ctx, tx, run, body); err != nil {
				return Run{}, err
			}
		}
		active := attemptMayBeActive(run)
		if !active && !run.NeedsReview && !body.Retry {
			return run, nil
		}
		if !body.ConfirmedInactive {
			return Run{}, conflict("confirm that the original execution is inactive before reconciling it")
		}
		if run.Status == "queued" {
			return Run{}, conflict("a queued execution can be resumed or cancelled")
		}

		status, note := run.Status, run.Error
		if active {
			status, note = "failed", "operator confirmed the execution is inactive. Result unverified"
			if run.Error == cancellationPending {
				status, note = "cancelled", "operator confirmed that the cancelled execution is inactive"
			} else if chatStopRequested(run) {
				status, note = "cancelled", "operator confirmed that the previous Work execution is inactive"
			}
		}

		now := nowStamp()
		unsettled := active || run.NeedsReview
		// Revoked observations and retired legacy receipts stay in the fixed batch.
		if unsettled {
			if _, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
				WHERE (state='revoked' OR (state='claimed' AND event_id IN (SELECT id FROM events WHERE retired)))
				AND id IN (SELECT pending_id FROM run_inputs WHERE run_id=?)`, now, id); err != nil {
				return Run{}, err
			}
		}
		if status == "cancelled" {
			if err := cancelPreferredInputs(ctx, tx, id, now); err != nil {
				return Run{}, err
			}
		}

		pendingState, preferred := "parked", id
		if keepHandoff {
			// The schedule owns the continuation. Keep the captured inputs in history
			// without offering them as a second retry from the archived Run.
			preferred = ""
		}
		if body.Retry {
			if err := cancelSupersededParkedInputs(ctx, tx, id, now); err != nil {
				return Run{}, err
			}
			pendingState, preferred = "queued", ""
		}
		// An archived run can requeue its own parked inputs. Later executions may
		// already have claimed the same IDs through a previous retry.
		result, err := tx.ExecContext(ctx, `UPDATE pending_events SET state=?,preferred_run=?,updated_at=?
			WHERE ((state='claimed' AND ?) OR (state='parked' AND preferred_run=?)) AND state<>?
				AND id IN (SELECT pending_id FROM run_inputs WHERE run_id=?)`,
			pendingState, preferred, now, unsettled, id, pendingState, id)
		if err != nil {
			return Run{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return Run{}, err
		}
		if body.Retry {
			requeued := int(changed)
			run.RequeuedInputs = &requeued
		}
		if !active && !run.NeedsReview && changed == 0 {
			return run, nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET preferred_run='',updated_at=? WHERE state='queued' AND preferred_run=?", now, id); err != nil {
			return Run{}, err
		}
		if !keepHandoff {
			if err := disarmHandoffs(ctx, tx, run, now); err != nil {
				return Run{}, err
			}
		}
		if run.ManualHold {
			if err := setManualHold(ctx, tx, run, false, now); err != nil {
				return Run{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET status=?,error=?,needs_review=0,slot='',
			ended_at=CASE WHEN ended_at='' THEN ? ELSE ended_at END,updated_at=? WHERE id=?`, status, note, now, now, id); err != nil {
			return Run{}, err
		}
		message := "Confirmed the inactive execution"
		if changed > 0 {
			message += " and retained unhandled input"
			if body.Retry {
				message = "Confirmed the inactive execution and requeued its unhandled input"
			}
		}
		if keepHandoff {
			message += " and kept checkpoint schedule " + run.HandoffSchedule
		}
		if err := platform.Activity(ctx, tx, "run.reconciled", id, message); err != nil {
			return Run{}, err
		}
		settled, err := getRun(ctx, tx, id)
		settled.RequeuedInputs = run.RequeuedInputs
		return settled, err
	})
}

const supersededParkedInputSQL = `(
	(p.schedule_id<>'' AND NOT EXISTS (SELECT 1 FROM schedules s WHERE s.id=p.schedule_id
		AND s.revision=p.schedule_revision AND s.state IN ('active','completed')))
	OR EXISTS (SELECT 1 FROM events e WHERE e.id=p.event_id AND e.artifact_id<>'' AND (
		e.retired
		OR EXISTS(SELECT 1 FROM execution_bindings b WHERE b.artifact_id=e.artifact_id
			AND (b.target_kind<>p.target_kind OR b.target<>p.target))
		OR EXISTS(SELECT 1 FROM pending_events newer WHERE newer.event_id=p.event_id AND newer.created_at>p.created_at)
	))
)`

func cancelSupersededParkedInputs(ctx context.Context, tx *sql.Tx, runID, now string) error {
	// Older versions could leave a parked receipt behind when its schedule
	// changed or an observation moved. Keep the receipt in the fixed batch
	// while honoring the current schedule revision and observation ownership.
	_, err := tx.ExecContext(ctx, `UPDATE pending_events AS p SET state='cancelled',updated_at=?
		WHERE p.state='parked' AND p.preferred_run=?
		AND p.id IN (SELECT pending_id FROM run_inputs WHERE run_id=?)
		AND `+supersededParkedInputSQL, now, runID, runID)
	return err
}
