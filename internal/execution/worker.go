package execution

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type queuedInput struct {
	id, event, artifact, schedule, preferredRun, scope, kind, requiredNativeID, failureHandoff string
	revision, size                                                                             int
	grantChild                                                                                 bool
	Dispatch
}

const queueColumns = `p.id,p.event_id,e.artifact_id,p.schedule_id,p.schedule_revision,p.preferred_run,p.scope,p.target_kind,p.target,p.role,p.profile,p.session_id,p.prompt,p.cwd,p.urgent,length(e.payload),e.kind,p.project_id,p.model_selection,
	CASE WHEN e.kind IN ` + chatInputKindsSQL + ` THEN COALESCE(json_extract(e.payload,'$.required_native_id'),'') ELSE '' END,
	CASE WHEN e.kind='manual' THEN coalesce(json_extract(e.payload,'$.manager_return.grant_revision'),0)>0 ELSE 0 END,
	CASE WHEN e.kind='manager_chat.work' THEN coalesce(json_extract(e.payload,'$.failure_handoff'),'') ELSE '' END`

// A direct Artifact run may have started under the former placement of an
// Artifact. Its process still owns that input until it settles or is reviewed.
const queuedArtifact = `CASE WHEN e.artifact_id<>'' THEN e.artifact_id WHEN p.target_kind='artifact' THEN p.target ELSE '' END`

// A remote process with no confirmed exit can still own the same scope.
var blocksScopeOnThisHost = `(r.status IN ('starting','running','unknown') OR ` + platform.RunLocationSQL("r") + `='')`

const activeArtifactRun = `(
    (r.target_kind='artifact' AND r.target=` + queuedArtifact + `)
    OR EXISTS (
        SELECT 1 FROM run_inputs i0 JOIN pending_events p0 ON p0.id=i0.pending_id
        WHERE i0.run_id=r.id
          AND p0.target_kind='artifact' AND p0.target=` + queuedArtifact + `
    )
)`

var revokedInputBlock = `EXISTS (
    SELECT 1 FROM pending_events prior JOIN events older ON older.id=prior.event_id
    JOIN run_inputs i ON i.pending_id=prior.id JOIN runs r ON r.id=i.run_id
    WHERE ` + blocksScopeOnThisHost + `
      AND (prior.event_id=p.event_id OR (e.artifact_id<>'' AND older.artifact_id=e.artifact_id))
      AND prior.state='revoked' AND (r.status IN ('starting','running','unknown') OR r.needs_review OR r.manual_hold)
)`

// Check again in the claim transaction: a Run can take the scope after the queue scan.
var pendingScopeFree = `NOT EXISTS (SELECT 1 FROM runs r WHERE ` + blocksScopeOnThisHost + `
    AND (r.scope=p.scope OR EXISTS (SELECT 1 FROM execution_scope_redirects x WHERE x.old_scope=r.scope AND x.scope=p.scope)
        OR (p.session_id<>'' AND r.session_id=p.session_id) OR ` + activeArtifactRun + ` OR ` +
	managerFamilyBlock("p.target_kind", "p.target", "p.scope") + `)
    AND (r.status IN ('starting','running','unknown') OR r.needs_review OR r.manual_hold))
    AND NOT ` + revokedInputBlock + `
	AND (NOT (e.kind='` + delegationCheckInput + `' OR ` + projectReviewEventSQL + `) OR NOT EXISTS (SELECT 1 FROM pending_events received
		JOIN events re ON re.id=received.event_id WHERE received.scope=p.scope AND received.session_id=p.session_id
		AND received.state='queued' AND NOT re.retired AND (re.kind='` + managerResultInput + `'
			OR (e.kind='` + projectReviewInput + `' AND re.kind='manual' AND re.source_key GLOB '` + projectSCMPrefix + `*'))))`

func scanQueued(s scanner) (queuedInput, error) {
	var p queuedInput
	var model string
	err := s.Scan(&p.id, &p.event, &p.artifact, &p.schedule, &p.revision, &p.preferredRun, &p.scope, &p.TargetKind, &p.Target, &p.Role, &p.Profile, &p.SessionID, &p.Prompt, &p.CWD, &p.Urgent, &p.size, &p.kind, &p.ProjectID, &model, &p.requiredNativeID, &p.grantChild, &p.failureHandoff)
	if err == nil {
		p.model, err = parseModelSelection(model)
	}
	return p, err
}

type launchPlan struct {
	run              Run
	session          Session
	token            string
	requiredNativeID string
}

func token() (string, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(secret[:]), nil
}

// Start reconciles durable runtime intentions and dispatches due work until
// the context is cancelled. It does not terminate externally hosted work.
func Start(ctx context.Context, db *sql.DB, watches ...GerritWatchMatcher) <-chan struct{} {
	done := make(chan struct{})
	cfg := loadRuntime()
	if len(watches) > 0 {
		cfg.gerritWatch = watches[0]
	}
	go func() {
		defer close(done)
		t := time.NewTicker(750 * time.Millisecond)
		defer t.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if err := workCycle(ctx, db, cfg); err != nil && ctx.Err() == nil {
				slog.Error("execution cycle failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return done
}

func workCycle(ctx context.Context, db *sql.DB, cfg runtimeConfig) error {
	if err := retireInactiveWorkSchedules(ctx, db); err != nil {
		return err
	}
	if err := expireSCMObservations(ctx, db, "", time.Now()); err != nil {
		return err
	}
	if err := checkRunning(ctx, db, cfg); err != nil {
		return err
	}
	if err := tickSchedules(ctx, db, time.Now()); err != nil {
		return err
	}
	if cfg.disabled {
		return nil
	}
	cutoff := platform.SCMActivityCutoff(time.Now())
	// A stale merge requires individual revalidation in its claim transaction.
	// Bound those checks per cycle independently of the normal dispatch budget.
	candidates, err := scanList(ctx, db, `WITH eligible AS MATERIALIZED (
        SELECT p.id,p.urgent,p.created_at,p.updated_at,e.kind IN `+mergeInputKindsSQL+` AS merge_check,
        (`+projectHandoffEventSQL+` OR `+projectReadyNowEventSQL+`) AS handoff_check`+pendingJoin+`
        WHERE `+platform.LocalPendingSQL+` AND p.state='queued' AND NOT e.retired AND p.updated_at<=?
        AND NOT (p.schedule_id<>'' AND p.target_kind='artifact' AND `+blockedSCMArtifactSQL("p.target")+`)
        AND NOT `+blockedSCMObservationSQL()+`
        AND (p.target_kind<>'work' OR e.artifact_id<>'' OR NOT EXISTS (SELECT 1 FROM work_items w WHERE w.id=p.target AND w.status IN ('paused','done','cancelled')))
        AND `+pendingScopeFree+`
    ), native AS (
        SELECT id,urgent,created_at AS due,handoff_check FROM eligible WHERE NOT merge_check ORDER BY handoff_check,urgent DESC,due,id LIMIT 500
    ), merge_checks AS (
        SELECT id,urgent,updated_at AS due,handoff_check FROM eligible WHERE merge_check ORDER BY urgent DESC,due,id LIMIT 8
    ), batch AS (
        SELECT * FROM native UNION ALL SELECT * FROM merge_checks
    )
    SELECT `+queueColumns+pendingJoin+` JOIN batch b ON b.id=p.id
    ORDER BY b.handoff_check,b.urgent DESC,b.due,b.id`, scanQueued, nowStamp(), cutoff, cutoff, cutoff)
	if err != nil {
		return err
	}
	type queueKey struct{ scope, role, profile, cwd, session, project, model, preferredRun string }
	attempted := map[queueKey]bool{}
	for _, p := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		key := queueKey{p.scope, p.Role, roleProfile(p.Dispatch), effectiveCWD(p.CWD, cfg.cwd), p.SessionID, p.ProjectID, modelSelectionJSON(p.model), p.preferredRun}
		// The in-process check handles a single condition and needs no native harness.
		if !isMergeInput(p.kind) {
			if attempted[key] {
				continue
			}
			attempted[key] = true
		}
		plan, err := claim(ctx, db, cfg, p)
		if err != nil {
			return err
		}
		if plan.run.ID != "" {
			if err = startAttempt(ctx, db, cfg, plan); err != nil {
				return err
			}
		}
	}
	return nil
}

func retireInactiveWorkSchedules(ctx context.Context, db *sql.DB) error {
	// A paused work item pauses future direct schedules; they remain visible
	// and may be resumed explicitly. Artifact follow-ups are independent.
	_, err := record(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		now := nowStamp()
		_, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=? WHERE schedule_id IN (
          SELECT s.id FROM schedules s JOIN work_items w ON w.id=s.target WHERE s.target_kind='work' AND w.status IN ('paused','done','cancelled')
        ) AND state IN ('queued','claimed','parked')`, now)
		if err != nil {
			return struct{}{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE schedules SET state=CASE WHEN (SELECT status FROM work_items w WHERE w.id=schedules.target)='paused' THEN 'paused' ELSE 'cancelled' END,revision=revision+1,updated_at=?
           WHERE state='active' AND target_kind='work' AND target IN (SELECT id FROM work_items WHERE status IN ('paused','done','cancelled'))`, now); err != nil {
			return struct{}{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=? WHERE state IN ('queued','parked') AND target_kind='work'
          AND target IN (SELECT id FROM work_items WHERE status IN ('done','cancelled')) AND event_id IN (SELECT id FROM events WHERE artifact_id='')`, now); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',error='Work item ended before execution began',ended_at=?,updated_at=?
          WHERE status='queued' AND target_kind='work' AND manual_hold=0 AND target IN (SELECT id FROM work_items WHERE status IN ('done','cancelled'))`, now, now)
		return struct{}{}, err
	})
	return err
}

// Called inside claim, both for the initiating input and for inputs sharing its Run.
func validInput(ctx context.Context, tx *sql.Tx, p queuedInput, watches GerritWatchMatcher) (bool, error) {
	if p.failureHandoff != "" {
		if ok, err := validFailureHandoff(ctx, tx, p); err != nil || !ok {
			return false, err
		}
	}
	if p.grantChild {
		owned, err := hasExternalExecutor(ctx, tx, p.Target)
		if err != nil {
			return false, err
		}
		if owned {
			return false, cancelQueuedProjectChild(ctx, tx, p.id, p.preferredRun)
		}
	}
	if strings.HasPrefix(p.scope, projectGrantScope) {
		if ok, err := validProjectInput(ctx, tx, p, time.Now(), watches); err != nil || !ok {
			return false, err
		}
	}
	if p.kind == managerResultInput {
		if ok, err := validManagerResult(ctx, tx, p); err != nil || !ok {
			return false, err
		}
	}
	if p.schedule != "" {
		var count int
		err := tx.QueryRowContext(ctx, "SELECT count(*) FROM schedules WHERE id=? AND revision=? AND state IN ('active','completed')", p.schedule, p.revision).Scan(&count)
		if err != nil || count != 1 {
			return false, err
		}
		if p.TargetKind == "artifact" {
			wait, err := scmArtifactWait(ctx, tx, p.Target, time.Now())
			if err != nil || wait != "" {
				return false, err
			}
		}
	}
	if p.artifact != "" {
		cutoff := platform.SCMActivityCutoff(time.Now())
		var blocked bool
		if err := tx.QueryRowContext(ctx, `SELECT `+blockedSCMObservationSQL()+` FROM events e WHERE e.id=?`, cutoff, cutoff, p.event).Scan(&blocked); err != nil || blocked {
			return false, err
		}
		if strings.HasPrefix(p.scope, projectGrantScope) {
			return true, nil // validProjectInput already checked the exact owner binding.
		}
		d, err := currentBinding(ctx, tx, p.artifact)
		profileMatches := d.Profile == p.Profile || (d.Profile == "" && p.model != nil)
		return err == nil && d.TargetKind == p.TargetKind && d.Target == p.Target && profileMatches, err
	}
	d := p.Dispatch
	if err := normalizeDispatch(ctx, tx, &d, false); err != nil {
		var invalidTarget rejection
		if errors.As(err, &invalidTarget) {
			return false, nil
		}
		return false, err
	}
	if d.TargetKind == "artifact" {
		scope, err := dispatchScope(ctx, tx, d, "")
		if err != nil || scope != p.scope {
			return false, err
		}
		if strings.HasPrefix(scope, "work:") {
			state, err := scanString(tx.QueryRowContext(ctx, "SELECT status FROM work_items WHERE id=?", strings.TrimPrefix(scope, "work:")))
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return err == nil && state != "paused" && state != "cancelled", err
		}
	}
	return true, nil
}

func compatibleSession(ctx context.Context, tx *sql.Tx, cfg runtimeConfig, d Dispatch) (Session, bool, error) {
	s, err := getSession(ctx, tx, d.SessionID)
	if err != nil {
		return s, false, err
	}
	if s.Host != cfg.host || s.Harness != d.Profile || s.CWD != d.CWD || s.StoreRef != cfg.store(d.Profile) || s.Paused {
		return s, false, nil
	}
	pinned, err := pinnedModel(ctx, tx, d.SessionID)
	return s, err == nil && sameExecutionModel(d.model, pinned), err
}

func claim(ctx context.Context, db *sql.DB, cfg runtimeConfig, candidate queuedInput) (launchPlan, error) {
	return record(ctx, db, func(tx *sql.Tx) (launchPlan, error) {
		var empty launchPlan
		live, err := scanQueued(tx.QueryRowContext(ctx, "SELECT "+queueColumns+pendingJoin+" WHERE "+platform.LocalPendingSQL+" AND p.id=? AND p.state='queued' AND NOT e.retired AND "+pendingScopeFree, candidate.id))
		if errors.Is(err, sql.ErrNoRows) {
			return empty, nil
		}
		if err != nil {
			return empty, err
		}
		valid, err := validInput(ctx, tx, live, cfg.gerritWatch)
		if err == nil && !valid && (live.kind == managerResultInput || live.kind == delegationCheckInput || strings.HasPrefix(live.scope, projectGrantScope)) {
			_, err = tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE id=? AND state='queued'", nowStamp(), live.id)
		}
		if err == nil && !valid && strings.HasPrefix(live.scope, projectGrantScope) && live.preferredRun != "" {
			_, err = tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',ended_at=?,updated_at=? WHERE id=? AND scope=? AND status='queued'`, nowStamp(), nowStamp(), live.preferredRun, live.scope)
		}
		if err != nil || !valid {
			return empty, err
		}
		if live.kind == delegationCheckInput {
			if ready, err := prepareDelegationCheck(ctx, tx, &live); err != nil || !ready {
				return empty, err
			}
		}
		if isMergeInput(live.kind) {
			slot, err := availableSlot(ctx, tx, cfg, live.Dispatch)
			if err != nil || slot == "" {
				return empty, err
			}
			return empty, runMergeFollowup(ctx, tx, live, cfg.gerritWatch)
		}
		d := live.Dispatch
		// A manual input attached to an explicit queued Run should claim that
		// Run, rather than whichever other instruction shares its scope.
		preferred := live.preferredRun
		if preferred == "" && isDistinctInput(live.kind) {
			// A retried isolated input must keep its own fixed capture.
			preferred = live.id
		}
		matchArgs := append([]any{live.scope, preferred, preferred, isDistinctInput(live.kind)}, bindingArgs(d, cfg.cwd)...)
		r, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+` FROM runs
            WHERE `+platform.RunLocationSQL("runs")+`='' AND scope=? AND status='queued' AND (?='' OR id=?) AND (? OR NOT `+ownsChatInputSQL+`) AND `+runBindingSQL+`
            ORDER BY created_at LIMIT 1`, matchArgs...))
		if err == nil {
			existing := r.Dispatch
			valid := normalizeDispatch(ctx, tx, &existing, false)
			if valid == nil {
				d = existing
			} else {
				var targetError rejection
				if !errors.As(valid, &targetError) {
					return empty, valid
				}
				r = Run{}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		if d.Profile == "" {
			d.Profile = roleProfile(d)
		}
		if _, why := cfg.availableFor(d); why != "" {
			if r.ID != "" && r.Error != why {
				_, err = tx.ExecContext(ctx, "UPDATE runs SET error=?,updated_at=? WHERE id=?", why, nowStamp(), r.ID)
			}
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
			return empty, err
		}

		var s Session
		if d.CWD == "" {
			d.CWD = cfg.cwd
		}
		if live.requiredNativeID != "" {
			if live.preferredRun != "" && r.ID != live.preferredRun {
				return empty, nil
			}
			s, err = checkedChatSession(ctx, tx, cfg, d, live.requiredNativeID)
			if _, _, blocked := ChatWorkError(err); blocked {
				return empty, nil
			}
			if err != nil {
				return empty, err
			}
		} else if d.SessionID != "" {
			var available bool
			s, available, err = compatibleSession(ctx, tx, cfg, d)
			if err != nil || !available {
				return empty, err
			}
		} else if live.kind != chatRevisionInput {
			model := d.model.executionModel()
			sessionID, err := scanString(tx.QueryRowContext(ctx, `SELECT s.id FROM sessions s JOIN runs r ON r.session_id=s.id
                 WHERE r.scope=? AND r.project_id=? AND r.status='finished' AND r.profile=? AND s.host=? AND s.cwd=? AND s.store_ref=? AND s.native_id<>'' AND s.paused=0
                   AND COALESCE(json_extract(NULLIF(r.model_selection,''),'$.model'),'')=?
                   AND COALESCE(json_extract(NULLIF(r.model_selection,''),'$.effort'),'')=?
                   AND COALESCE(json_extract(NULLIF(r.model_selection,''),'$.launcher'),'')=?
                   AND COALESCE(json_extract(NULLIF(r.model_selection,''),'$.launcher_binding'),'')=?
                   AND NOT EXISTS (SELECT 1 FROM runs bad WHERE bad.session_id=s.id AND (bad.needs_review OR bad.status IN ('failed','unknown')))
                 ORDER BY r.ended_at DESC LIMIT 1`, live.scope, d.ProjectID, d.Profile, cfg.host, d.CWD, cfg.store(d.Profile), model.model, model.effort, model.launcher, model.binding))
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return empty, err
			}
			if sessionID != "" {
				s, err = getSession(ctx, tx, sessionID)
				if err != nil {
					return empty, err
				}
				d.SessionID = sessionID
			}
		}

		var busy int
		artifact := live.artifact
		if artifact == "" && live.TargetKind == "artifact" {
			artifact = live.Target
		}
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM runs r
            WHERE `+blocksScopeOnThisHost+` AND (r.scope=? OR r.scope IN (SELECT old_scope FROM execution_scope_redirects WHERE scope=?)
              OR (?<>'' AND r.session_id=?) OR (r.target_kind='artifact' AND r.target=?) OR `+
			managerFamilyBlock("?", "?", "?")+`)
            AND (r.status IN ('starting','running','unknown') OR r.needs_review OR r.manual_hold)`,
			live.scope, live.scope, d.SessionID, d.SessionID, artifact, d.TargetKind, d.Target, live.scope).Scan(&busy)
		if err != nil || busy > 0 {
			return empty, err
		}
		slot, err := availableSlot(ctx, tx, cfg, d)
		if err != nil || slot == "" {
			return empty, err
		}

		inputs, err := scanList(ctx, tx, "SELECT "+queueColumns+pendingJoin+`
          WHERE `+platform.LocalPendingSQL+` AND p.scope=? AND p.state='queued' AND NOT e.retired AND p.updated_at<=? AND p.role=? AND p.project_id=? AND (p.session_id='' OR p.session_id=?)
            AND COALESCE(NULLIF(p.profile,''),CASE WHEN p.role='manager' THEN 'dsh' ELSE 'codex' END)=?
            AND COALESCE(NULLIF(p.cwd,''),?)=?
            AND p.model_selection=?
            AND (p.preferred_run='' OR p.preferred_run=? OR p.id=?)
            AND e.kind NOT IN `+mergeInputKindsSQL+` AND (p.id=? OR (e.kind NOT IN (?,?,?) AND e.kind NOT IN `+chatInputKindsSQL+` AND ?=0))
            AND NOT EXISTS (SELECT 1 FROM runs r WHERE `+blocksScopeOnThisHost+` AND `+activeArtifactRun+` AND (r.status IN ('starting','running','unknown') OR r.needs_review OR r.manual_hold))
            AND NOT `+revokedInputBlock+`
          ORDER BY p.created_at,p.id LIMIT 100`, scanQueued, live.scope, nowStamp(), d.Role, d.ProjectID, d.SessionID, d.Profile, cfg.cwd, d.CWD, modelSelectionJSON(d.model), r.ID, live.id, live.id, channelInput, managerResultInput, delegationCheckInput, isDistinctInput(live.kind) || strings.HasPrefix(live.scope, projectGrantScope))
		if err != nil {
			return empty, err
		}
		selected := []queuedInput{}
		aggregateBytes := 0
		for _, p := range inputs {
			if aggregateBytes+p.size > 8<<20 && len(selected) != 0 {
				break
			}
			valid, err := validInput(ctx, tx, p, cfg.gerritWatch)
			if err != nil {
				return empty, err
			}
			if valid {
				selected = append(selected, p)
				aggregateBytes += p.size
			}
		}
		if len(selected) == 0 {
			return empty, nil
		}

		now := nowStamp()
		if s.ID == "" {
			s = Session{ID: platform.ID("Ssn"), Harness: d.Profile, Host: cfg.host, CWD: d.CWD, Profile: d.Profile, StoreRef: cfg.store(d.Profile), CreatedAt: now, UpdatedAt: now}
			_, err = tx.ExecContext(ctx, `INSERT INTO sessions(id,harness,host,cwd,profile,store_ref,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`, s.ID, s.Harness, s.Host, s.CWD, s.Profile, s.StoreRef, now, now)
			if err != nil {
				return empty, err
			}
			d.SessionID = s.ID
		}
		if strings.HasPrefix(live.scope, projectGrantScope) && live.kind == managerResultInput && r.ID == "" {
			handoff, err := projectHandoffOnReturn(ctx, tx, live)
			if err != nil {
				return empty, err
			}
			if handoff != "" {
				d.Prompt += "\nThis Manager left independent work ready. Check current ownership and prerequisites before acting under the original grant.\n" + handoff
			}
		}
		if r.ID == "" {
			r, err = createRun(ctx, tx, d, platform.ID("R"), live.scope, now)
			if err != nil {
				return empty, err
			}
		}
		for _, p := range selected {
			if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='claimed',updated_at=? WHERE id=?", now, p.id); err != nil {
				return empty, err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO run_inputs(run_id,pending_id) VALUES(?,?)", r.ID, p.id); err != nil {
				return empty, err
			}
		}
		if strings.HasPrefix(live.scope, projectGrantScope) && live.kind == managerResultInput {
			// The genuine receipt gets first use of the Manager. It can reconsider
			// the open project work there. A timed check on another Work still owns its wait.
			if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
         WHERE scope=? AND state IN('queued','parked') AND (id=(SELECT ready_input FROM project_delegations WHERE scope=?) OR
         (state='queued' AND session_id=? AND EXISTS (SELECT 1 FROM events e WHERE e.id=pending_events.event_id AND `+projectReadyNowEventSQL+`)) OR
         (schedule_id<>'' AND EXISTS (SELECT 1 FROM events ready JOIN events receipt ON receipt.id=?
           WHERE ready.id=pending_events.event_id AND ready.kind='manual' AND ready.source_key GLOB 'project-ready:*'
             AND json_extract(ready.payload,'$.project_ready.work_id')=json_extract(receipt.payload,'$.work_id'))))`, now, live.scope, live.scope, live.SessionID, live.event); err != nil {
				return empty, err
			}
		}
		secret, err := token()
		if err != nil {
			return empty, err
		}
		hash := hashToken(secret)
		if _, err = tx.ExecContext(ctx, "INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,?,1)", hash, r.ID); err != nil {
			return empty, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE runs SET status='starting',error='',profile=?,session_id=?,cwd=?,requested_at=?,updated_at=?,attempt=1,context_hash=?,slot=?,execution_host=? WHERE id=?`, d.Profile, s.ID, d.CWD, now, now, hash, slot, cfg.host, r.ID); err != nil {
			return empty, err
		}
		if err := platform.Activity(ctx, tx, "run.starting", r.ID, "Claimed fixed input batch for execution"); err != nil {
			return empty, err
		}
		r, err = getRun(ctx, tx, r.ID)
		return launchPlan{r, s, secret, live.requiredNativeID}, err
	})
}

func availableSlot(ctx context.Context, tx *sql.Tx, cfg runtimeConfig, d Dispatch) (string, error) {
	if cfg.disabled {
		return "", nil
	}
	limits, err := currentConcurrency(ctx, tx, cfg)
	if err != nil {
		return "", err
	}
	slots, err := readSlotUsage(ctx, tx)
	if err != nil {
		return "", err
	}
	return slots.firstAvailable(limits, d), nil
}

func startAttempt(ctx context.Context, db *sql.DB, cfg runtimeConfig, plan launchPlan) error {
	r := plan.run
	var policy *ModelPolicy
	if r.Role == "manager" && r.Attempt <= 1 {
		settings, err := CurrentModelPolicy(ctx, db)
		if err != nil {
			return failRun(ctx, db, r, "Runtime preparation failed: model policy could not be loaded", beforeLaunch)
		}
		policy = &settings
	}
	script, preparationErr := cfg.prepare(ctx, plan, policy)
	// Stop confirmation shares this lock with the last admission check and
	// the HC call. No older attempt can launch after its stop was confirmed.
	defer lockRunMutation(r.ID)()
	latest, err := getRun(ctx, db, r.ID)
	if err != nil {
		return err
	}
	if latest.Status != "starting" || latest.ManualHold || latest.Attempt != r.Attempt {
		_ = os.Remove(script)
		if latest.Status == "starting" && latest.Attempt == r.Attempt && latest.SubmittedAt == "" &&
			latest.ExecutionRef == "" && chatStopRequested(latest) {
			return settleChatWorkStop(ctx, db, latest, terminal{}, runtimeEvidence{})
		}
		return nil
	}
	if preparationErr != nil {
		return failRun(ctx, db, r, "Runtime preparation failed: "+preparationErr.Error(), beforeLaunch)
	}
	if plan.requiredNativeID != "" {
		waiting, err := chatSessionWait(ctx, db, cfg, latest.Dispatch, plan.requiredNativeID)
		if err != nil || waiting != nil {
			_ = os.Remove(script)
			if err != nil {
				return err
			}
			return failRun(ctx, db, r, waiting.Message, beforeLaunch)
		}
	}
	var currentInputs int
	if err := db.QueryRowContext(ctx, "SELECT count(*)"+pendingJoin+`
		JOIN run_inputs i ON p.id=i.pending_id WHERE i.run_id=? AND p.state='claimed' AND NOT e.retired`, r.ID).Scan(&currentInputs); err != nil {
		return err
	}
	if currentInputs == 0 {
		_ = os.Remove(script)
		return cancelBeforeLaunch(ctx, db, r)
	}
	terminal, err := cfg.launch(ctx, r, script)
	if err != nil {
		return failRun(ctx, db, r, "Runtime launch receipt is uncertain: "+err.Error(), launchUncertain)
	}
	_, err = db.ExecContext(ctx, `UPDATE runs SET status='running',execution_ref=?,submitted_at=?,updated_at=? WHERE id=? AND attempt=? AND status IN ('starting','unknown') AND manual_hold=0`, terminal.Address, nowStamp(), nowStamp(), r.ID, r.Attempt)
	return err
}

func cancelBeforeLaunch(ctx context.Context, db *sql.DB, r Run) error {
	_, err := record(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		now := nowStamp()
		result, err := tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',slot='',error='All execution inputs were withdrawn before launch',ended_at=?,updated_at=? WHERE id=? AND attempt=? AND status='starting' AND manual_hold=0`, now, now, r.ID, r.Attempt)
		if err != nil {
			return struct{}{}, err
		}
		affected, err := result.RowsAffected()
		if err != nil || affected == 0 {
			return struct{}{}, err
		}
		if err := cancelRetiredRunInputs(ctx, tx, r.ID, now); err != nil {
			return struct{}{}, err
		}
		if r.Attempt > 1 {
			if _, err = tx.ExecContext(ctx, "UPDATE runs SET status='failed',needs_review=1,error='Checkpoint reminder could not start after the original inputs were withdrawn' WHERE id=?", r.ID); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, platform.Activity(ctx, tx, "run.withdrawn", r.ID, "All inputs were withdrawn before launching this attempt")
	})
	return err
}

type failureEvidence int

const (
	launchUncertain failureEvidence = iota
	beforeLaunch
	processEnded
)

func failRun(ctx context.Context, db *sql.DB, stale Run, reason string, evidence failureEvidence) error {
	_, err := record(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		r, err := getRun(ctx, tx, stale.ID)
		if err != nil {
			return struct{}{}, err
		}
		if r.Attempt != stale.Attempt || r.ManualHold || (r.Status != "starting" && r.Status != "running" && r.Status != "unknown") {
			return struct{}{}, nil
		}
		return struct{}{}, recordRunFailure(ctx, tx, r, reason, evidence)
	})
	return err
}

func recordRunFailure(ctx context.Context, tx *sql.Tx, r Run, reason string, evidence failureEvidence) error {
	status := "failed"
	if evidence == launchUncertain {
		status = "unknown"
	}
	if r.Status == status && r.Error == reason {
		return nil
	}
	now := nowStamp()
	slot, ended := r.slot, r.EndedAt
	if evidence != launchUncertain {
		slot, ended = "", now
	}
	// A failed checkpoint reminder still owns inputs from the earlier attempt.
	neverLaunched := evidence == beforeLaunch && r.Attempt == 1 && r.Status == "starting"
	if neverLaunched {
		if err := parkRunInputs(ctx, tx, r.ID, now); err != nil {
			return err
		}
	}
	needsReview := !neverLaunched
	if _, err := tx.ExecContext(ctx, "UPDATE runs SET status=?,error=?,needs_review=?,slot=?,ended_at=?,updated_at=? WHERE id=?", status, reason, needsReview, slot, ended, now, r.ID); err != nil {
		return err
	}
	if status == "failed" && strings.HasPrefix(r.scope, projectGrantScope) && r.HandoffPending != "" {
		if err := settleProjectReadyNow(ctx, tx, r, nil, now); err != nil {
			return err
		}
	}
	if evidence == processEnded && r.Role == "worker" && r.TargetKind == "work" {
		failure := managerFailure{EndedAt: ended, NeedsReview: needsReview, Reason: WorkerFailureReason(reason)}
		if err := queueFailedDelegations(ctx, tx, r, failure); err != nil {
			return err
		}
	}
	if evidence == processEnded && r.Role == "manager" && r.TargetKind == "manager" && r.ProjectID != "" && !strings.HasPrefix(r.scope, managerChannelScope) {
		if err := recordProjectManagerFailure(ctx, tx, r, ended); err != nil {
			return err
		}
	}
	return platform.Activity(ctx, tx, "run."+status, r.ID, reason)
}

func checkRunning(ctx context.Context, db *sql.DB, cfg runtimeConfig) error {
	runs, err := scanList(ctx, db, "SELECT "+runColumns+" FROM runs WHERE status IN ('starting','running','unknown') AND "+platform.RunLocationSQL("runs")+"='' AND attempt>0 ORDER BY created_at", scanRun)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.ManualHold {
			if r.Error == chatStopPending {
				if err := observeChatWorkStop(ctx, db, cfg, r); err != nil {
					return err
				}
			}
			continue
		}
		term, err := cfg.inspect(ctx, r)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := failRun(ctx, db, r, "Runtime evidence unavailable: "+err.Error(), launchUncertain); err != nil {
				return err
			}
			continue
		}
		evidence := cfg.evidence(r)
		if term.State == "finished" && r.Profile == "codex" && r.Role == "worker" && len(r.Checkpoint) == 0 {
			evidence.channelError = cfg.codexWorkerRolloutError(r, evidence.nativeID)
		}
		plan, err := observeAttempt(ctx, db, cfg, r, term, evidence)
		if err != nil {
			return err
		}
		if plan.run.ID != "" {
			if err = startAttempt(ctx, db, cfg, plan); err != nil {
				return err
			}
		}
	}
	return nil
}

// RequiredChatNativeIDForRun reads the accepted constraint even after the input
// has been claimed, settled or queued for another attempt.
func RequiredChatNativeIDForRun(ctx context.Context, q queryer, runID, scope string) (string, error) {
	return scanString(q.QueryRowContext(ctx, `SELECT COALESCE((SELECT json_extract(e.payload,'$.required_native_id')
		FROM pending_events p JOIN events e ON e.id=p.event_id
		WHERE p.scope=? AND e.kind IN `+chatInputKindsSQL+` AND json_extract(e.payload,'$.required_native_id')<>''
		AND (p.preferred_run=? OR EXISTS(SELECT 1 FROM run_inputs i WHERE i.run_id=? AND i.pending_id=p.id))
		LIMIT 1),'')`, scope, runID, runID))
}

// observeRequiredThread saves only the current attempt's native startup report.
func observeRequiredThread(ctx context.Context, tx *sql.Tx, r Run, evidence runtimeEvidence) (required string, mismatch bool, err error) {
	if r.TargetKind != "work" || r.Role != "worker" || r.Profile != "codex" {
		return "", false, nil
	}
	required, err = RequiredChatNativeIDForRun(ctx, tx, r.ID, r.scope)
	if err != nil || required == "" || (evidence.nativeID == "" && !evidence.conflictingThreads) {
		return required, false, err
	}
	reported := evidence.nativeID
	if evidence.conflictingThreads {
		reported = ""
	}
	_, err = tx.ExecContext(ctx, `UPDATE run_contexts SET reported_native_id=?
		WHERE run_id=? AND attempt=? AND reported_native_id<>?`, reported, r.ID, r.Attempt, reported)
	return required, reported != required, err
}

func observeAttempt(ctx context.Context, db *sql.DB, cfg runtimeConfig, stale Run, t terminal, e runtimeEvidence) (launchPlan, error) {
	errReason := ""
	var inactive bool
	plan, err := record(ctx, db, func(tx *sql.Tx) (launchPlan, error) {
		var empty launchPlan
		r, err := getRun(ctx, tx, stale.ID)
		if err != nil {
			return empty, err
		}
		if r.Attempt != stale.Attempt || r.ManualHold || (r.Status != "starting" && r.Status != "running" && r.Status != "unknown") {
			return empty, nil
		}
		required, mismatch, err := observeRequiredThread(ctx, tx, r, e)
		if err != nil {
			return empty, err
		}
		if mismatch {
			inactive = t.State == "finished"
			errReason = "Codex reported a different native thread from the one required by this Work"
			return empty, nil
		}
		s, err := getSession(ctx, tx, r.SessionID)
		if required != "" && (errors.Is(err, sql.ErrNoRows) || (err == nil && s.NativeID != required)) {
			inactive = t.State == "finished"
			errReason = "The registered Session for the required original thread is missing or has changed"
			return empty, nil
		}
		if err != nil {
			return empty, err
		}
		now := nowStamp()
		if e.nativeID != "" {
			if s.NativeID != "" && s.NativeID != e.nativeID {
				inactive = t.State == "finished"
				errReason = "Harness reported a different native Session from the selected Session"
				return empty, nil
			}
			if s.NativeID == "" {
				if _, err = tx.ExecContext(ctx, "UPDATE sessions SET native_id=?,updated_at=? WHERE id=?", e.nativeID, now, s.ID); err != nil {
					return empty, err
				}
				s.NativeID = e.nativeID
			}
		}
		submitted, started := r.SubmittedAt, r.StartedAt
		if submitted == "" {
			submitted = now
		}
		if started == "" && e.started {
			started = now
		}
		if t.State == "live" {
			if r.Status == "running" && r.ExecutionRef == t.Address && r.StartedAt == started {
				return empty, nil
			}
			_, err = tx.ExecContext(ctx, `UPDATE runs SET status='running',error='',needs_review=0,execution_ref=?,submitted_at=?,started_at=?,updated_at=? WHERE id=?`, t.Address, submitted, started, now, r.ID)
			return empty, err
		}
		if t.State != "finished" {
			errReason = "Herdr Core returned an unrecognized process state"
			return empty, nil
		}
		inactive = true
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET execution_ref=?,submitted_at=?,started_at=?,updated_at=? WHERE id=?", t.Address, submitted, started, now, r.ID); err != nil {
			return empty, err
		}
		if len(r.Checkpoint) == 0 && e.channelError != "" {
			return empty, recordRunFailure(ctx, tx, r, e.channelError, processEnded)
		}
		if t.ExitCode == nil || *t.ExitCode != 0 || !e.completed || e.failed || e.nativeID == "" {
			switch {
			case e.launcherRejected:
				errReason = launcherRejectedReason
			case required != "" && e.missingThread == required:
				errReason = "Codex could not find the original thread history in its session store"
			case required != "" && e.nativeID == "":
				errReason = "Codex ended without reporting the required original thread"
			case r.Role == "worker" && e.dshMaxTokens && len(r.Checkpoint) == 0:
				errReason = dshOutputLimit
			case r.Role == "worker" && e.dshMissingCredential:
				errReason = dshCredentialMissing
			case e.dshErrorCode != "" && t.ExitCode != nil && *t.ExitCode != 0:
				errReason = "DSH 返回错误码 " + e.dshErrorCode
			case e.codexFailure != "":
				errReason = e.codexFailure
			case required != "":
				errReason = "Codex reported the original thread but did not confirm successful completion"
			default:
				errReason = unconfirmedCompletion
			}
			if t.ExitCode != nil {
				errReason = fmt.Sprintf("%s (exit %d)", errReason, *t.ExitCode)
			}
			return empty, nil
		}
		if len(r.Checkpoint) > 0 {
			if err = finishRun(ctx, tx, r, t.Address, submitted, started, now); err != nil {
				return empty, err
			}
			return empty, nil
		}
		if r.Attempt > 1 || cfg.disabled {
			errReason = closedWithoutCheckpoint
			return empty, nil
		}
		correction, err := hasProjectHandoffCorrection(ctx, tx, r)
		if err != nil {
			return empty, err
		}
		if correction {
			errReason = closedWithoutCheckpoint + "; the one-time project handoff review already ran"
			return empty, nil
		}
		if _, why := cfg.availableFor(r.Dispatch); why != "" {
			errReason = closedWithoutCheckpoint + "; reminder unavailable: " + why
			return empty, nil
		}
		secret, err := token()
		if err != nil {
			return empty, err
		}
		hash := hashToken(secret)
		if _, err = tx.ExecContext(ctx, "INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,?,?)", hash, r.ID, r.Attempt+1); err != nil {
			return empty, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE runs SET status='starting',needs_review=0,error='',attempt=attempt+1,context_hash=?,execution_ref='',submitted_at='',started_at='',updated_at=? WHERE id=?`, hash, now, r.ID); err != nil {
			return empty, err
		}
		if err = platform.Activity(ctx, tx, "run.checkpoint_reminder", r.ID, "Harness exited successfully without a checkpoint; requesting the handoff once"); err != nil {
			return empty, err
		}
		next, err := getRun(ctx, tx, r.ID)
		return launchPlan{next, s, secret, required}, err
	})
	if err != nil || errReason == "" {
		return plan, err
	}
	evidence := launchUncertain
	if inactive {
		evidence = processEnded
	}
	return launchPlan{}, failRun(ctx, db, stale, errReason, evidence)
}

func finishRun(ctx context.Context, tx *sql.Tx, r Run, address, submitted, started, now string) error {
	var cp checkpoint
	if err := json.Unmarshal(r.Checkpoint, &cp); err != nil {
		return err
	}
	readyNow := cp.ReadyWork != "" && cp.Immediate
	var settledInputs []string
	unprocessed := map[string]bool{}
	for _, id := range cp.Unprocessed {
		unprocessed[id] = true
	}
	pending, err := scanList(ctx, tx, "SELECT "+pendingColumns+pendingJoin+` JOIN run_inputs i ON i.pending_id=p.id WHERE i.run_id=? AND p.state IN ('claimed','revoked')`, scanPending, r.ID)
	if err != nil {
		return err
	}
	for _, p := range pending {
		state := "handled"
		if unprocessed[p.ID] {
			state = "queued"
			if p.State == "revoked" || p.retired {
				state = "cancelled"
			}
		}
		until := now
		if state == "queued" {
			until = stamp(time.Now().Add(30 * time.Second))
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state=?,preferred_run='',updated_at=? WHERE id=?", state, until, p.ID); err != nil {
			return err
		}
		if state == "handled" && p.State == "claimed" && !p.retired {
			if readyNow {
				settledInputs = append(settledInputs, p.ID)
			}
			if err := queueManagerResult(ctx, tx, r, p, nil, now); err != nil {
				return err
			}
		}
		if state == "handled" && p.State == "revoked" && p.ArtifactID != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE event_id=? AND state='queued'", now, p.EventID); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='finished',needs_review=0,error='',slot='',execution_ref=?,submitted_at=?,started_at=?,ended_at=?,updated_at=? WHERE id=?`, address, submitted, started, now, now, r.ID); err != nil {
		return err
	}
	// An existing checkpoint reminder has already used this execution's one
	// recovery attempt. A new handoff input must never extend that recovery.
	if readyNow {
		if err := settleProjectReadyNow(ctx, tx, r, settledInputs, now); err != nil {
			return err
		}
	} else if r.Attempt == 1 && strings.HasPrefix(r.scope, projectGrantScope) && cp.ProjectDisposition == "" {
		r.EndedAt = now
		if err := queueProjectHandoffCorrection(ctx, tx, r); err != nil {
			return err
		}
	}
	// Only an input actually handled in this settlement can return a chat handoff.
	if r.Role == "worker" && r.TargetKind == "work" && cp.Next != nil && *cp.Next != "" && cp.After == "" && !cp.Immediate && len(cp.Unprocessed) == 0 {
		for _, p := range pending {
			if (p.Kind == chatWorkInput || p.Kind == chatRevisionInput) && p.State == "claimed" && !p.retired && p.Target == r.Target && p.scope == r.scope {
				_, _, err := insertEvent(ctx, tx, "global-work-result/"+p.ID, "manager_chat.work_result", "",
					marshal(map[string]any{"input": p.ID, "run": r.ID, "attempt": r.Attempt}), false, now)
				if err != nil {
					return err
				}
			}
		}
	}
	return platform.Activity(ctx, tx, "run.finished", r.ID, "Harness ended and the fixed input batch was settled")
}
