package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const projectHandoffPrefix = "project-handoff:"
const projectHandoffEventSQL = "(e.kind='manual' AND e.source_key GLOB '" + projectHandoffPrefix + "*')"

type projectHandoffCorrection struct {
	Handoff      bool     `json:"project_handoff"`
	Parent       string   `json:"parent_run_id"`
	Attempt      int      `json:"parent_attempt"`
	NativeID     string   `json:"parent_native_id"`
	Revision     int      `json:"grant_revision"`
	SettledInput string   `json:"settled_input_id"`
	InputActors  []string `json:"input_actors"`
}

// Only a genuine input that this owner actually settled can need another look.
// A clock, a previous correction and a deferred candidate cannot start a loop.
func projectHandoffInput(ctx context.Context, tx *sql.Tx, r Run, revision int, state string) (string, error) {
	return scanString(tx.QueryRowContext(ctx, "SELECT p.id"+pendingJoin+`
		JOIN run_inputs i ON i.pending_id=p.id JOIN project_delegations g ON g.scope=p.scope
		WHERE i.run_id=? AND p.scope=? AND p.project_id=? AND p.role='manager'
		AND p.state=? AND (p.state='claimed' OR p.updated_at=?) AND NOT e.retired AND g.revision=?
		AND ((p.id=g.root_input AND g.revision=1 AND e.kind='manual')
		 OR (p.session_id=? AND json_extract(e.payload,'$.grant_revision')=g.revision AND (
		  e.kind='`+managerResultInput+`' OR (e.kind='manual' AND (
		   e.source_key GLOB 'project-instruction:*' OR e.source_key GLOB '`+projectOperatorWakePrefix+`*'
		   OR (e.artifact_id<>'' AND e.source_key GLOB '`+projectSCMPrefix+`*'))))))
		ORDER BY p.id LIMIT 1`, r.ID, r.scope, r.ProjectID, state, r.EndedAt, revision, r.SessionID))
}

func queueProjectHandoffCorrection(ctx context.Context, tx *sql.Tx, r Run) error {
	g, err := loadProjectGrant(ctx, tx, r.scope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	input, err := projectHandoffInput(ctx, tx, r, g.Revision, "handled")
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	covered, err := projectHandoffCovered(ctx, tx, r, g.Revision)
	if err != nil || covered {
		return err
	}
	native, err := projectNativeSession(ctx, tx, r)
	if err != nil || native == "" {
		return err
	}
	// Existing manual provenance lets private Web descendants stay private.
	data := projectHandoffCorrection{Handoff: true, Parent: r.ID, Attempt: r.Attempt, NativeID: native,
		Revision: g.Revision, SettledInput: input, InputActors: []string{r.ID}}
	event, created, err := insertEvent(ctx, tx, projectHandoffPrefix+input, "manual", "", marshal(data), true, r.EndedAt)
	if err != nil || !created {
		return err
	}
	d := r.Dispatch
	d.Prompt = "The prior turn settled an input without leaving an arrangement or recording why the continuing project should wait. Read the current grant and the settled input reference in PMC context. Check who is already doing the work and verify any action that may have taken effect. Choose useful unfinished work within the original scope, including independent work when an item is blocked. Record the actual result and a concrete way to resume, or checkpoint why the project has no authorized action it can take now. This review does not authorize repeating prior work."
	_, err = enqueue(ctx, tx, d, r.scope, event, "", 0, "", r.EndedAt)
	return err
}

func validProjectHandoffCorrection(ctx context.Context, tx *sql.Tx, p queuedInput, g ProjectGrant, key string) (bool, error) {
	var data projectHandoffCorrection
	raw, err := scanString(tx.QueryRowContext(ctx, `SELECT payload FROM events WHERE id=? AND kind='manual' AND NOT retired`, p.event))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = json.Unmarshal([]byte(raw), &data); err != nil {
		return false, err
	}
	if !data.Handoff || data.SettledInput == "" || key != projectHandoffPrefix+data.SettledInput || data.Revision != g.Revision || data.NativeID == "" {
		return false, nil
	}
	r, err := getRun(ctx, tx, data.Parent)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if r.Status != "finished" || r.LocationReason != "" || r.NeedsReview || r.ManualHold || r.EndedAt == "" ||
		r.Attempt != data.Attempt || r.scope != p.scope || r.SessionID != p.SessionID || r.ProjectID != p.ProjectID ||
		r.Target != p.Target || r.TargetKind != p.TargetKind || r.Role != p.Role || r.Profile != p.Profile ||
		r.CWD != p.CWD || !sameExecutionModel(r.model, p.model) {
		return false, nil
	}
	native, err := projectNativeSession(ctx, tx, r)
	if err != nil || native != data.NativeID {
		return false, err
	}
	input, err := projectHandoffInput(ctx, tx, r, g.Revision, "handled")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || input != data.SettledInput {
		return false, err
	}
	covered, err := projectHandoffCovered(ctx, tx, r, g.Revision)
	return !covered, err
}

func hasProjectHandoffCorrection(ctx context.Context, tx *sql.Tx, r Run) (bool, error) {
	if !strings.HasPrefix(r.scope, projectGrantScope) {
		return false, nil
	}
	var correction bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+pendingJoin+`
		JOIN run_inputs i ON i.pending_id=p.id
		WHERE i.run_id=? AND e.kind='manual' AND json_extract(e.payload,'$.project_handoff')=1
		AND e.source_key='`+projectHandoffPrefix+`'||json_extract(e.payload,'$.settled_input_id'))`, r.ID).Scan(&correction)
	return correction, err
}

// Give live or newer owner inputs priority over the reminder. A wait on one
// Work doesn't account for the other work under the project delegation.
func projectHandoffCovered(ctx context.Context, tx *sql.Tx, r Run, revision int) (bool, error) {
	var covered bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id AND NOT e.retired
			WHERE p.scope=?1 AND p.session_id=?2 AND json_extract(e.payload,'$.grant_revision')=?3
			AND (p.state='claimed' OR p.id=?4 AND p.state IN ('parked','queued') AND (
				p.id=(SELECT ready_input FROM project_delegations WHERE scope=?1) OR EXISTS (
					SELECT 1 FROM schedules s WHERE s.id=p.schedule_id AND s.revision=p.schedule_revision
					AND (s.state='active' AND s.next_due_at<>'' OR s.state='completed' AND p.state='queued')))))
		OR EXISTS (SELECT 1 FROM runs newer WHERE newer.scope=?1 AND newer.session_id=?2 AND newer.id<>?5
			AND (newer.started_at>?6 OR newer.ended_at>?6 AND newer.status<>'cancelled'))`, r.scope, r.SessionID, revision, r.HandoffPending, r.ID, r.EndedAt).Scan(&covered)
	if err != nil || covered {
		return covered, err
	}
	worker, merge, err := projectOwnerWaitsByRun(ctx, tx, r.scope, revision, r.ID)
	return worker || merge, err
}
