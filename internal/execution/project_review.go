package execution

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const projectReviewInput = "manager.project_review"

const ProjectPurposeReviewPolicy = "purposeful_once"

const projectReviewEventSQL = "(e.kind='" + projectReviewInput + "' OR (e.kind='manual' AND e.source_key GLOB 'project-ready:*'))"

type projectReview struct {
	Ref           managerReturn `json:"project_review"`
	Purpose       string        `json:"purpose"`
	Condition     string        `json:"condition"`
	WorkRevision  int           `json:"work_revision,omitempty"`
	GrantRevision int           `json:"grant_revision"`
	InputActors   []string      `json:"input_actors"`
	WakeInput     string        `json:"wake_input,omitempty"`
	WakeTurn      string        `json:"wake_operator_turn,omitempty"`
}

func parkProjectReview(ctx context.Context, tx *sql.Tx, r Run, purpose, work, condition, now string, schedule Schedule) (string, error) {
	g, err := loadProjectGrant(ctx, tx, r.scope)
	if err != nil {
		return "", err
	}
	// Only a real operator or result input can give a new reason to arm a clock.
	// Neither an old ready Work nor this timer can perpetuate unattended reviews.
	cause, err := optionalString(tx.QueryRowContext(ctx, `SELECT p.id
		FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id
		JOIN events e ON e.id=p.event_id JOIN project_delegations g ON g.scope=p.scope
		WHERE i.run_id=? AND p.scope=? AND p.state='claimed' AND NOT e.retired
		AND (p.id=g.root_input OR e.kind=? OR (e.kind='manual' AND (
			e.source_key GLOB 'project-instruction:*' OR e.source_key GLOB '`+projectOperatorWakePrefix+`*'
			OR (e.artifact_id<>'' AND e.source_key GLOB '`+projectSCMPrefix+`*'))))
		ORDER BY p.id LIMIT 1`, r.ID, r.scope, managerResultInput))
	if err != nil {
		return "", err
	}
	if cause == "" {
		cause, err = inheritedProjectReviewCause(ctx, tx, r, g.Revision, "claimed")
		if err != nil {
			return "", err
		}
	}
	if cause == "" {
		return "", conflict("a one-time project review needs a new operator instruction or actual result")
	}
	deadline := g.ReviewUntil
	wakeTurn, wakeDeadline, err := loadWakeReviewConsent(ctx, tx, cause, r.scope)
	if err != nil {
		return "", err
	}
	if wakeTurn != "" {
		deadline = wakeDeadline
		var used bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND json_extract(payload,'$.wake_operator_turn')=?)`,
			projectReviewInput, wakeTurn).Scan(&used)
		if err != nil {
			return "", err
		}
		if used {
			return "", conflict("this one-time operator permission already registered a review")
		}
	} else if !g.PurposefulReview {
		return "", conflict("this project delegation has not confirmed purposeful offline reviews")
	}
	if deadline == "" || schedule.NextDueAt > deadline {
		return "", invalid("review time must be within the confirmed offline review deadline")
	}
	revision := 0
	if work != "" {
		revision, err = reviewWorkRevision(ctx, tx, r.ProjectID, work)
		if err != nil {
			return "", err
		}
		if revision == 0 {
			return "", conflict("review Work must be open, in this project, and without another active executor")
		}
	}
	// One live clock per named purpose and target within this grant version.
	// A genuinely different later input may justify the same check once again.
	digest := sha256.Sum256([]byte(work + "\x00" + strings.ToLower(purpose)))
	key := fmt.Sprintf("project-review:%s:%d:%x:", r.scope, g.Revision, digest)
	var armed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
		WHERE p.scope=? AND e.kind=? AND e.source_key GLOB ? AND NOT e.retired
		AND p.state IN ('parked','queued','claimed'))`, r.scope, projectReviewInput, key+"*").Scan(&armed)
	if err != nil {
		return "", err
	}
	if armed {
		return "", conflict("a review for this purpose is already registered")
	}
	data := projectReview{
		Ref:           managerReturn{ParentID: r.ID, Attempt: r.Attempt, Session: r.SessionID, Project: r.ProjectID, Work: work},
		Purpose:       purpose,
		Condition:     condition,
		WorkRevision:  revision,
		GrantRevision: g.Revision,
		InputActors:   []string{r.ID},
	}
	if wakeTurn != "" {
		data.WakeInput, data.WakeTurn = cause, wakeTurn
	}
	event, created, err := insertEvent(ctx, tx, key+cause, projectReviewInput, "", marshal(data), true, now)
	if err != nil {
		return "", err
	}
	if !created {
		return "", conflict("this input already registered a review for this purpose")
	}
	d := r.Dispatch
	d.Prompt = "A one-time review is due under the original project delegation. Read the purpose and condition from pmc context. " +
		"Check current facts and existing ownership first, then decide what can proceed within the original scope. " +
		"If this condition is unchanged, preserve its wait. Check whether other authorized work can usefully proceed before yielding. " +
		"Record the outcome quietly. This timed input cannot start another clock."
	id, err := enqueue(ctx, tx, d, r.scope, event, schedule.ID, schedule.Revision, "", now)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, "UPDATE pending_events SET state='parked' WHERE id=?", id)
	return id, err
}

// A bounded handoff can use its authentic original trigger, including its
// deadline and duplicate key. The correction itself never authorizes a clock.
func inheritedProjectReviewCause(ctx context.Context, tx *sql.Tx, r Run, revision int, state string) (string, error) {
	var parentID, cause string
	var attempt int
	err := tx.QueryRowContext(ctx, `SELECT json_extract(e.payload,'$.parent_run_id'),
		json_extract(e.payload,'$.settled_input_id'),json_extract(e.payload,'$.parent_attempt')
		FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id JOIN events e ON e.id=p.event_id
		WHERE i.run_id=? AND p.scope=? AND p.session_id=? AND p.state=? AND e.kind='manual' AND NOT e.retired
		AND json_extract(e.payload,'$.project_handoff')=1 AND json_extract(e.payload,'$.grant_revision')=?
		AND e.source_key='`+projectHandoffPrefix+`'||json_extract(e.payload,'$.settled_input_id')`, r.ID, r.scope, r.SessionID, state, revision).
		Scan(&parentID, &cause, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	parent, err := getRun(ctx, tx, parentID)
	if err != nil {
		return "", err
	}
	if parent.Status != "finished" || parent.scope != r.scope || parent.SessionID != r.SessionID || parent.Attempt != attempt {
		return "", nil
	}
	input, err := projectHandoffInput(ctx, tx, parent, revision, "handled")
	if errors.Is(err, sql.ErrNoRows) || err == nil && input != cause {
		return "", nil
	}
	return input, err
}

func reviewWorkRevision(ctx context.Context, tx *sql.Tx, project, work string) (int, error) {
	return reviewWorkRevisionWithChild(ctx, tx, project, work, "", 0)
}

func reviewWorkRevisionWithChild(ctx context.Context, tx *sql.Tx, project, work, ownerScope string, grantRevision int) (int, error) {
	owner, _, err := workProject(ctx, tx, work)
	if err != nil || owner != project {
		return 0, err
	}
	var revision int
	err = tx.QueryRowContext(ctx, `SELECT w.revision FROM work_items w
		WHERE w.id=?1 AND w.status='open' AND (`+platform.ManualStartSQL+`)=''
		AND NOT EXISTS(SELECT 1 FROM runs busy WHERE busy.scope='work:'||w.id
			AND (busy.status IN ('queued','starting','running','unknown') OR busy.manual_hold OR busy.needs_review)
			AND NOT (busy.status IN ('starting','running') AND NOT busy.manual_hold AND NOT busy.needs_review AND ?2<>''
				AND (SELECT count(*)>0 AND count(*)=count(parent.id) FROM run_inputs i
					JOIN pending_events p ON p.id=i.pending_id JOIN events e ON e.id=p.event_id
					LEFT JOIN runs parent ON parent.scope=?2 AND parent.id=json_extract(e.payload,'$.manager_return.parent_run_id')
						AND parent.attempt=json_extract(e.payload,'$.manager_return.parent_attempt')
						AND parent.session_id=json_extract(e.payload,'$.manager_return.parent_session_id')
						AND parent.project_id=json_extract(e.payload,'$.manager_return.project_id')
						AND json_extract(e.payload,'$.manager_return.grant_revision')=?3 AND json_extract(e.payload,'$.manager_return.work_id')=w.id
						AND p.state='claimed' AND p.target_kind='work' AND p.target=w.id AND e.kind='manual' AND NOT e.retired
					WHERE i.run_id=busy.id)))`, work, ownerScope, grantRevision).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	external, err := hasExternalExecutor(ctx, tx, work)
	if external {
		return 0, err
	}
	return revision, err
}

func validProjectReview(ctx context.Context, tx *sql.Tx, p queuedInput, g ProjectGrant, now time.Time) (bool, error) {
	if p.schedule == "" || p.revision != 1 {
		return false, nil
	}
	raw, err := scanString(tx.QueryRowContext(ctx, "SELECT payload FROM events WHERE id=? AND kind=? AND NOT retired", p.event, projectReviewInput))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var data projectReview
	if err = json.Unmarshal([]byte(raw), &data); err != nil {
		return false, err
	}
	if data.GrantRevision != g.Revision || data.Purpose == "" || data.Condition == "" {
		return false, nil
	}
	ref := data.Ref
	parent, err := getRun(ctx, tx, ref.ParentID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if parent.scope != p.scope || parent.SessionID != ref.Session || parent.SessionID != p.SessionID ||
		parent.ProjectID != ref.Project || parent.ProjectID != p.ProjectID || parent.Attempt != ref.Attempt ||
		parent.Role != "manager" || parent.TargetKind != "manager" || parent.Target != p.Target ||
		parent.Profile != p.Profile || parent.CWD != p.CWD || !sameExecutionModel(parent.model, p.model) ||
		parent.Status != "finished" || parent.EndedAt == "" || parent.LocationReason != "" || parent.ManualHold || parent.NeedsReview ||
		parent.HandoffPending != p.id || parent.HandoffSchedule != p.schedule {
		return false, nil
	}
	deadline := g.ReviewUntil
	if data.WakeInput != "" || data.WakeTurn != "" {
		var handled bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM run_inputs i
			JOIN pending_events p ON p.id=i.pending_id AND p.state='handled' WHERE i.run_id=? AND p.id=?)`,
			parent.ID, data.WakeInput).Scan(&handled)
		if err != nil {
			return false, err
		}
		if !handled {
			inherited, err := inheritedProjectReviewCause(ctx, tx, parent, g.Revision, "handled")
			if err != nil || inherited != data.WakeInput {
				return false, err
			}
		}
		turn, cutoff, err := loadWakeReviewConsent(ctx, tx, data.WakeInput, p.scope)
		if err != nil || turn == "" || turn != data.WakeTurn {
			return false, err
		}
		deadline = cutoff
	} else if !g.PurposefulReview {
		return false, nil
	}
	if deadline < stamp(now) {
		return false, nil
	}
	if ref.Work != "" {
		revision, err := reviewWorkRevision(ctx, tx, ref.Project, ref.Work)
		if err != nil || revision == 0 || revision != data.WorkRevision {
			return false, err
		}
	}
	native, err := projectNativeSession(ctx, tx, parent)
	return native != "", err
}

// NextProjectReview reports only a parked occurrence that still satisfies the
// same grant, native session, and optional Work checks used by the scheduler.
func NextProjectReview(ctx context.Context, tx *sql.Tx, accepted string) (due, purpose, condition string, err error) {
	current, err := scanList(ctx, tx, "SELECT "+queueColumns+pendingJoin+`
		JOIN project_delegations g ON g.scope=p.scope AND g.accepted_turn=? AND g.active
		JOIN schedules s ON s.id=p.schedule_id AND s.revision=p.schedule_revision AND s.state='active' AND s.next_due_at<>''
		WHERE p.state='parked' AND e.kind=? AND NOT e.retired ORDER BY s.next_due_at,s.id`, scanQueued, accepted, projectReviewInput)
	if err != nil || len(current) == 0 {
		return "", "", "", err
	}
	g, err := loadProjectGrant(ctx, tx, current[0].scope)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	for _, p := range current {
		valid, err := validProjectReview(ctx, tx, p, g, time.Now())
		if err != nil {
			return "", "", "", err
		}
		if valid {
			err := tx.QueryRowContext(ctx, `SELECT s.next_due_at,json_extract(e.payload,'$.purpose'),json_extract(e.payload,'$.condition')
				FROM schedules s JOIN events e ON e.id=? WHERE s.id=?`, p.event, p.schedule).Scan(&due, &purpose, &condition)
			return due, purpose, condition, err
		}
	}
	return "", "", "", nil
}
