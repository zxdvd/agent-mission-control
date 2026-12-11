package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

var pendingColumns = `p.id,e.id,e.kind,e.source_key,e.artifact_id,e.payload,p.target_kind,p.target,p.schedule_id,p.state,e.observed_at,p.created_at,p.scope,p.role,p.profile,p.urgent,p.session_id,p.model_selection,e.retired, NOT ` + platform.LocalPendingSQL

const pendingJoin = ` FROM pending_events p JOIN events e ON e.id=p.event_id `

func scanPending(s scanner) (Pending, error) {
	var p Pending
	var payload, model string
	err := s.Scan(&p.ID, &p.EventID, &p.Kind, &p.SourceKey, &p.ArtifactID, &payload, &p.TargetKind, &p.Target, &p.ScheduleID, &p.State, &p.ObservedAt, &p.CreatedAt, &p.scope, &p.dispatch.Role, &p.dispatch.Profile, &p.dispatch.Urgent, &p.dispatch.SessionID, &model, &p.retired, &p.Historical)
	if err != nil {
		return p, err
	}
	p.dispatch.TargetKind, p.dispatch.Target = p.TargetKind, p.Target
	p.Payload = json.RawMessage(payload)
	p.ModelSelection, err = parseModelSelection(model)
	return p, err
}

func insertEvent(ctx context.Context, tx *sql.Tx, key, kind, artifact, payload string, actionable bool, now string) (string, bool, error) {
	id := platform.ID("E")
	result, err := tx.ExecContext(ctx, `INSERT INTO events(id,source_key,kind,artifact_id,payload,actionable,observed_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(source_key) DO NOTHING`, id, key, kind, artifact, payload, actionable, now)
	if err != nil {
		return "", false, err
	}
	count, err := result.RowsAffected()
	return id, count == 1, err
}

func enqueue(ctx context.Context, tx *sql.Tx, d Dispatch, scope, event, schedule string, revision int, preferredRun, now string) (string, error) {
	id := platform.ID("P")
	_, err := tx.ExecContext(ctx, `INSERT INTO pending_events(id,event_id,target_kind,target,scope,role,profile,session_id,prompt,cwd,urgent,schedule_id,schedule_revision,preferred_run,created_at,updated_at,project_id,model_selection) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, event, d.TargetKind, d.Target, scope, d.Role, d.Profile, d.SessionID, d.Prompt, d.CWD, d.Urgent, schedule, revision, preferredRun, now, now, d.ProjectID, modelSelectionJSON(d.model))
	return id, err
}

func currentBinding(ctx context.Context, tx *sql.Tx, artifact string) (Dispatch, error) {
	var d Dispatch
	var mode string
	var hidden bool
	err := tx.QueryRowContext(ctx, `SELECT management_mode,primary_followup_kind,primary_followup_ref,runtime_binding,hidden FROM artifacts WHERE id=?`, artifact).Scan(&mode, &d.TargetKind, &d.Target, &d.Profile, &hidden)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, nil
	}
	if err != nil {
		return Dispatch{}, err
	}
	if mode != "managed" || hidden || d.Target == "" {
		return Dispatch{}, nil
	}
	if d.TargetKind == "work" {
		var status, profile string
		err := tx.QueryRowContext(ctx, "SELECT status,runtime_binding FROM work_items WHERE id=?", d.Target).Scan(&status, &profile)
		if errors.Is(err, sql.ErrNoRows) {
			return Dispatch{}, nil
		}
		if err != nil {
			return Dispatch{}, err
		}
		if status == "paused" || status == "cancelled" {
			return Dispatch{}, nil
		}
		if d.Profile == "" {
			d.Profile = profile
		}
	} else if d.TargetKind != "artifact" || d.Target != artifact {
		return Dispatch{}, nil
	}
	d.Role = "worker"
	d.Prompt = "Review the newly observed artifact facts in PMC. Check the current external state and continue the assigned work as appropriate."
	return d, nil
}

// Observe commits a provider fact alongside the caller's snapshot. Only an actionable
// fact with a current managed binding becomes an automatic request.
func Observe(ctx context.Context, tx *sql.Tx, sourceKey, eventKind, artifactID string, payload json.RawMessage, actionable bool) error {
	return appendFact(ctx, tx, sourceKey, eventKind, artifactID, "", "", payload, actionable)
}

// Queue records a user/manager fact and, for an explicit target, queues it for handling.
func Queue(ctx context.Context, tx *sql.Tx, sourceKey, eventKind, targetKind, target string, payload json.RawMessage) error {
	return appendFact(ctx, tx, sourceKey, eventKind, "", targetKind, target, payload, true)
}

func appendFact(ctx context.Context, tx *sql.Tx, sourceKey, eventKind, artifactID, targetKind, target string, payload json.RawMessage, actionable bool) error {
	if !json.Valid(payload) {
		return invalid("event payload is not valid JSON")
	}
	currentTime := time.Now()
	now := stamp(currentTime)
	var expired bool
	if artifactID != "" && actionable {
		var err error
		payload, expired, err = observedSCMActivity(ctx, tx, artifactID, payload, currentTime)
		if err != nil {
			return err
		}
	}
	id, created, err := insertEvent(ctx, tx, sourceKey, eventKind, artifactID, string(payload), actionable, now)
	if err != nil || !created || !actionable || expired {
		return err
	}
	d := Dispatch{TargetKind: targetKind, Target: target, Role: "manager", Prompt: "Review the newly queued PMC input and continue the assigned work as appropriate."}
	if artifactID != "" {
		d, err = currentBinding(ctx, tx, artifactID)
		if err != nil {
			return err
		}
	}
	if d.Target == "" {
		return nil
	}
	if err := resolveDispatchCWD(ctx, tx, &d); err != nil {
		return err
	}
	if artifactID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO execution_bindings(artifact_id,target_kind,target,runtime_binding) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, artifactID, d.TargetKind, d.Target, d.Profile); err != nil {
			return err
		}
	}
	if err := resolveDispatchModel(ctx, tx, &d, modelAuthority{}, d.Profile); err != nil {
		return err
	}
	_, err = enqueue(ctx, tx, d, scopeFor(d.TargetKind, d.Target), id, "", 0, "", now)
	return err
}

// Rebind re-evaluates the directly managed follow-up relationship without erasing
// facts or the input history of work already in flight.
func Rebind(ctx context.Context, tx *sql.Tx, artifactID string) error {
	if err := RecheckMergeWaitScope(ctx, tx, "", artifactID); err != nil {
		return err
	}
	d, err := currentBinding(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	// Explicit schedules remain attached to the Artifact while its primary
	// responsibility changes. Move their unclaimed request, preserving its
	// trigger identity and the fixed membership of any in-flight attempt.
	scope, err := dispatchScope(ctx, tx, Dispatch{TargetKind: "artifact", Target: artifactID}, artifactID)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET scope=?
        WHERE target_kind='artifact' AND target=? AND scope<>? AND state IN ('queued','parked')
          AND event_id IN (SELECT id FROM events WHERE artifact_id='')`, scope, artifactID, scope); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE runs SET scope=?,updated_at=?
        WHERE target_kind='artifact' AND target=? AND scope<>? AND status='queued'`, scope, nowStamp(), artifactID, scope); err != nil {
		return err
	}
	var kind, target, profile string
	err = tx.QueryRowContext(ctx, `SELECT target_kind,target,runtime_binding FROM execution_bindings WHERE artifact_id=?`, artifactID).Scan(&kind, &target, &profile)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if kind == d.TargetKind && target == d.Target && profile == d.Profile {
		return nil
	}
	now := nowStamp()
	if _, err = tx.ExecContext(ctx, `INSERT INTO execution_bindings(artifact_id,target_kind,target,runtime_binding) VALUES(?,?,?,?) ON CONFLICT(artifact_id) DO UPDATE SET target_kind=excluded.target_kind,target=excluded.target,runtime_binding=excluded.runtime_binding`, artifactID, d.TargetKind, d.Target, d.Profile); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET state=CASE state WHEN 'claimed' THEN 'revoked' ELSE 'cancelled' END,updated_at=? WHERE state IN ('queued','claimed','parked') AND event_id IN (SELECT id FROM events WHERE artifact_id=?)`, now, artifactID); err != nil {
		return err
	}
	if d.Target == "" {
		return nil
	}
	// A temporarily superseded detail moves with the current binding; the
	// claim gate still holds it until Watch confirms the latest lifecycle.
	cutoff := platform.SCMActivityCutoff(time.Now())
	ids, err := scanList(ctx, tx, `SELECT e.id FROM events e WHERE e.artifact_id=? AND e.actionable AND NOT e.retired
		AND NOT EXISTS (SELECT 1 FROM pending_events p WHERE p.event_id=e.id AND p.state IN ('handled','expired'))
		AND NOT `+scmArtifactFilter("e.artifact_id", scmObservationWithoutRecentActivitySQL())+` ORDER BY e.observed_at,e.id`, scanString, artifactID, cutoff, cutoff)
	if err != nil {
		return err
	}
	if len(ids) != 0 {
		if err := resolveDispatchCWD(ctx, tx, &d); err != nil {
			return err
		}
		if err := resolveDispatchModel(ctx, tx, &d, modelAuthority{}, d.Profile); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if _, err := enqueue(ctx, tx, d, scopeFor(d.TargetKind, d.Target), id, "", 0, "", now); err != nil {
			return err
		}
	}
	return nil
}

// Repoint preserves historical facts when two artifact identities are reconciled.
func Repoint(ctx context.Context, tx *sql.Tx, from, to string) error {
	if from == to {
		return nil
	}
	now := nowStamp()
	before, after := scopeFor("artifact", from), scopeFor("artifact", to)
	binding, err := currentBinding(ctx, tx, to)
	if err != nil {
		return err
	}
	if binding.TargetKind == "work" {
		after = scopeFor("work", binding.Target)
	}
	if _, err = tx.ExecContext(ctx, "UPDATE execution_scope_redirects SET scope=? WHERE scope=?", after, before); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO execution_scope_redirects(old_scope,scope) VALUES(?,?) ON CONFLICT(old_scope) DO UPDATE SET scope=excluded.scope`, before, after); err != nil {
		return err
	}
	if err := repointMergeWaits(ctx, tx, from, to); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE schedules SET target=?,updated_at=? WHERE target_kind='artifact' AND target=?", to, now, from); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runs SET target=?,scope=?,updated_at=? WHERE target_kind='artifact' AND target=? AND status='queued'", to, after, now, from); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET target=?,scope=?,updated_at=? WHERE target_kind='artifact' AND target=? AND state IN ('queued','parked') AND event_id IN (SELECT id FROM events WHERE artifact_id='')`, to, after, now, from); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET state=CASE state WHEN 'claimed' THEN 'revoked' ELSE 'cancelled' END,updated_at=? WHERE state IN ('queued','claimed','parked') AND event_id IN (SELECT id FROM events WHERE artifact_id IN (?,?))`, now, from, to); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE events SET artifact_id=? WHERE artifact_id=?", to, from); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM execution_bindings WHERE artifact_id IN (?,?)", from, to); err != nil {
		return err
	}
	return Rebind(ctx, tx, to)
}

// RetireObservations removes withdrawn facts from future consideration. A
// claimed input remains in its fixed batch until the attempt settles it.
func RetireObservations(ctx context.Context, tx *sql.Tx, artifact, kind, key string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE events SET retired=1 WHERE artifact_id=? AND kind=? AND actionable AND json_extract(payload,'$.key')=?`, artifact, kind, key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE pending_events SET state=CASE state WHEN 'claimed' THEN 'revoked' ELSE 'cancelled' END,updated_at=?
		WHERE state IN ('queued','parked','claimed') AND event_id IN (SELECT id FROM events WHERE artifact_id=? AND kind=? AND retired)`, nowStamp(), artifact, kind)
	return err
}

func parkRunInputs(ctx context.Context, tx *sql.Tx, runID, now string) error {
	if err := cancelRetiredRunInputs(ctx, tx, runID, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='parked',preferred_run=?,updated_at=?
		WHERE state='claimed' AND id IN (SELECT pending_id FROM run_inputs WHERE run_id=?)`, runID, now, runID)
	return err
}

func cancelRetiredRunInputs(ctx context.Context, tx *sql.Tx, runID, now string) error {
	_, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
		WHERE state IN ('claimed','revoked') AND id IN (SELECT pending_id FROM run_inputs WHERE run_id=?)
		AND event_id IN (SELECT id FROM events WHERE retired)`, now, runID)
	return err
}

func scanString(s scanner) (string, error) {
	var x string
	err := s.Scan(&x)
	return x, err
}

func dispatchRun(ctx context.Context, db *sql.DB, request Dispatch, token string) (Run, error) {
	run, err := record(ctx, db, func(tx *sql.Tx) (Run, error) {
		d := request
		authority, err := dispatchModelAuthority(ctx, tx, token)
		if err != nil {
			return Run{}, err
		}
		if authority.ongoingProject != "" {
			// The confirmed Manager owns the decision after a delegated Work returns.
			// requestedReturn still verifies this exact Work, session, and grant.
			request.ReturnToManager = true
		}
		ref, err := requestedReturn(ctx, tx, request, authority)
		if err != nil {
			return Run{}, err
		}
		var requestBody string
		if d.RequestID != "" {
			requestBody = marshal(manualDispatch{Dispatch: request, Return: ref})
			var body, id string
			err := tx.QueryRowContext(ctx, "SELECT request_json,run_id FROM dispatch_requests WHERE request_id=?", d.RequestID).Scan(&body, &id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return Run{}, err
			}
			if err == nil {
				if body != requestBody {
					return Run{}, conflict("request_id already belongs to a different dispatch")
				}
				prior, err := getRun(ctx, tx, id)
				if err == nil && !authority.accepts(prior.ModelSelection) {
					err = lockedModelConflict()
				}
				return prior, err
			}
		}
		if authority.ongoingProject != "" {
			owned, err := hasExternalExecutor(ctx, tx, d.Target)
			if err != nil {
				return Run{}, err
			}
			if owned {
				return Run{}, conflict("the Work's latest execution report still belongs to an external executor; check their handoff before dispatch")
			}
		}
		if authority.runID != "" {
			if err := preventDelegationCheckFollowup(ctx, tx, authority.runID); err != nil {
				return Run{}, err
			}
		}
		d, err = prepareDispatch(ctx, tx, request, authority, false)
		if err != nil {
			return Run{}, err
		}
		if d.ReviewUntil != "" {
			end, err := time.Parse(time.RFC3339, d.ReviewUntil)
			if !d.OngoingProject || err != nil || !end.After(time.Now()) {
				return Run{}, invalid("review_until requires a future RFC3339 deadline on a confirmed continuing project delegation")
			}
			d.ReviewUntil = stamp(end)
		}
		var original, acp, reviewPolicy string
		if d.OngoingProject {
			if token != "" {
				return Run{}, invalid("a Run cannot grant ongoing project authority")
			}
			original, acp, reviewPolicy, err = projectGrantOrigin(ctx, tx, &d)
			if err != nil {
				return Run{}, err
			}
		}
		now, id := nowStamp(), platform.ID("R")
		scope, err := dispatchScope(ctx, tx, d, id)
		if err != nil {
			return Run{}, err
		}
		if d.OngoingProject {
			scope = projectGrantScope + id
		}
		defaultCWD := loadRuntime().cwd
		eligible := "(status IN ('queued','starting','running','unknown') OR needs_review)"
		if d.TargetKind == "manager" {
			eligible = "status IN ('queued','starting','running')"
		}
		matchArgs := append([]any{scope, scope}, bindingArgs(d, defaultCWD)...)
		r, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+` FROM runs
            WHERE `+platform.RunLocationSQL("runs")+`='' AND (scope=? OR scope IN (SELECT old_scope FROM execution_scope_redirects WHERE scope=?))
              AND `+eligible+" AND "+runBindingSQL+`
              AND NOT `+ownsChatInputSQL+`
            ORDER BY CASE status WHEN 'queued' THEN 1 ELSE 0 END,created_at LIMIT 1`, matchArgs...))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			r, err = createRun(ctx, tx, d, id, scope, now)
			if err != nil {
				return Run{}, err
			}
		case err != nil:
			return Run{}, err
		}
		if d.RequestID != "" {
			if _, err = tx.ExecContext(ctx, "INSERT INTO dispatch_requests(request_id,request_json,run_id) VALUES(?,?,?)", d.RequestID, requestBody, r.ID); err != nil {
				return Run{}, err
			}
		}
		var duplicateEvent string
		duplicate := `SELECT e.id FROM pending_events p JOIN events e ON e.id=p.event_id
            WHERE ` + platform.LocalPendingSQL + ` AND p.scope=? AND e.kind='manual' AND p.prompt=? AND p.state IN ('queued','claimed') AND p.role=?
              AND COALESCE(NULLIF(p.profile,''),CASE WHEN p.role='manager' THEN 'dsh' ELSE 'codex' END)=?
              AND COALESCE(NULLIF(p.cwd,''),?)=? AND p.session_id=? AND p.project_id=? AND p.model_selection=?`
		duplicateArgs := []any{scope, d.Prompt, d.Role, roleProfile(d), defaultCWD, effectiveCWD(d.CWD, defaultCWD), d.SessionID, d.ProjectID, modelSelectionJSON(d.model)}
		if ref != nil {
			duplicate += " AND json_extract(e.payload,'$.manager_return')=?"
			duplicateArgs = append(duplicateArgs, marshal(ref))
		} else {
			duplicate += " AND json_extract(e.payload,'$.manager_return') IS NULL"
		}
		if d.TargetKind == "manager" {
			duplicate += ` AND (p.preferred_run=? OR (p.preferred_run='' AND p.state='queued')
                OR EXISTS (SELECT 1 FROM run_inputs i WHERE i.run_id=? AND i.pending_id=p.id))`
			duplicateArgs = append(duplicateArgs, r.ID, r.ID)
		}
		actor := platform.Actor(ctx)
		if authority.runID != "" {
			actor = authority.runID
		}
		err = tx.QueryRowContext(ctx, duplicate+" ORDER BY p.id LIMIT 1", duplicateArgs...).Scan(&duplicateEvent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Run{}, err
		}
		if duplicateEvent != "" {
			// Coalescing identical instructions preserves both sources without executing twice.
			_, err = tx.ExecContext(ctx, `UPDATE events SET payload=json_set(payload,'$.input_actors',
				json_insert(coalesce(json_extract(payload,'$.input_actors'),'[null]'),'$[#]',?))
				WHERE id=? AND NOT EXISTS(SELECT 1 FROM json_each(payload,'$.input_actors') WHERE value=?)`, actor, duplicateEvent, actor)
			return r, err
		}
		// The server authenticates the caller. This attribution belongs to the input,
		// even when the returned Run is already busy with someone else's work.
		payload := marshal(manualDispatch{Dispatch: d, Return: ref, InputActors: []string{actor}, ProjectReviewPolicy: reviewPolicy})
		event, _, err := insertEvent(ctx, tx, "manual:"+id, "manual", "", payload, true, now)
		if err != nil {
			return Run{}, err
		}
		preferred := ""
		if r.Status == "queued" {
			preferred = r.ID
		}
		input, err := enqueue(ctx, tx, d, scope, event, "", 0, preferred, now)
		if err != nil {
			return Run{}, err
		}
		if d.OngoingProject {
			_, err = tx.ExecContext(ctx, `INSERT INTO project_delegations(scope,project,root_run,root_input,original_turn,accepted_turn,acp_session) VALUES(?,?,?,?,?,?,?)`, scope, d.ProjectID, r.ID, input, original, d.RequestID, acp)
		}
		return r, err
	})
	if err != nil {
		return run, err
	}
	err = annotateRunStatus(ctx, db, readQueueSnapshot(ctx, db), &run)
	return run, err
}

func prepareDispatch(ctx context.Context, tx *sql.Tx, d Dispatch, authority modelAuthority, modelChosen bool) (Dispatch, error) {
	profile := d.Profile
	if err := normalizeDispatch(ctx, tx, &d, false); err != nil {
		return d, err
	}
	if modelChosen {
		if err := d.modelRequest.normalize(); err != nil {
			return d, err
		}
	} else {
		if err := resolveDispatchModel(ctx, tx, &d, authority, profile); err != nil {
			return d, err
		}
	}
	if err := validateSelectedProject(ctx, tx, d.ProjectID); err != nil {
		return d, err
	}
	if err := resolveDispatchCWD(ctx, tx, &d); err != nil {
		return d, err
	}
	if strings.TrimSpace(d.Prompt) == "" {
		return d, invalid("prompt is required")
	}
	return d, nil
}

func createRun(ctx context.Context, tx *sql.Tx, d Dispatch, id, scope, now string) (Run, error) {
	_, err := tx.ExecContext(ctx, `INSERT INTO runs(id,target_kind,target,scope,role,profile,session_id,prompt,cwd,urgent,status,created_at,updated_at,project_id,model_selection) VALUES(?,?,?,?,?,?,?,?,?,?,'queued',?,?,?,?)`, id, d.TargetKind, d.Target, scope, d.Role, d.Profile, d.SessionID, d.Prompt, d.CWD, d.Urgent, now, now, d.ProjectID, modelSelectionJSON(d.model))
	if err != nil {
		return Run{}, err
	}
	if _, reason := loadRuntime().availableFor(d); reason != "" {
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET error=? WHERE id=?", reason, id); err != nil {
			return Run{}, err
		}
	}
	if err := platform.Activity(ctx, tx, "run.queued", id, "Queued PMC execution"); err != nil {
		return Run{}, err
	}
	return getRun(ctx, tx, id)
}
