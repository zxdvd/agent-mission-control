package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const projectOperatorWakePrefix = "project-operator-wake:"

var ErrProjectWakePending = errors.New("project delegation already has execution, input or a wait")
var ErrProjectWakeReviewDeadline = errors.New("one-time review deadline is expired or exceeds the original deadline")

func projectOperatorWakeKey(accepted string, revision int) string {
	return fmt.Sprintf("%s%s:%d", projectOperatorWakePrefix, accepted, revision)
}

type projectWakeReceipt struct {
	root, native, turn, state, cutoff, requested string
}

func readProjectWakeReceipt(ctx context.Context, tx *sql.Tx, inputID, scope string) (wake projectWakeReceipt, err error) {
	err = tx.QueryRowContext(ctx, `SELECT root.id,s.native_id,t.id,p.state,
 coalesce(json_extract(e.payload,'$.wake_review_until'),''),coalesce(json_extract(t.request_json,'$.wake_review_until'),'')
 FROM pending_events p JOIN events e ON e.id=p.event_id AND e.kind='manual' AND NOT e.retired
 JOIN project_delegations g ON g.scope=p.scope AND g.active AND g.project=p.project_id
 JOIN manager_chat_acp_session current ON current.singleton=1 AND current.session_id=g.acp_session
 JOIN runs root ON root.id=g.root_run AND root.scope=g.scope AND root.session_id=p.session_id
 JOIN sessions s ON s.id=root.session_id AND s.native_id=json_extract(e.payload,'$.parent_native_id')
 JOIN manager_chat_turns t ON t.id=json_extract(e.payload,'$.operator_turn') AND t.state='answered'
  AND json_extract(t.request_json,'$.origin')='web' AND json_extract(t.request_json,'$.confirm_turn_id')=g.accepted_turn
  AND json_extract(t.request_json,'$.project_id')=g.project AND json_extract(t.request_json,'$.wake_delegation_revision')=g.revision
 JOIN manager_chat_domain_receipts r ON r.turn_id=t.id AND r.state='finished'
  AND json_extract(r.action_json,'$.name')='wake_project_manager' AND json_extract(r.action_json,'$.status')='completed'
 WHERE p.id=? AND p.scope=?
  AND e.source_key='`+projectOperatorWakePrefix+`'||g.accepted_turn||':'||g.revision
  AND json_extract(e.payload,'$.project_operator_wake')=1 AND json_extract(e.payload,'$.grant_revision')=g.revision
  AND json_extract(e.payload,'$.parent_run_id')=g.root_run`, inputID, scope).
		Scan(&wake.root, &wake.native, &wake.turn, &wake.state, &wake.cutoff, &wake.requested)
	return wake, err
}

// loadWakeReviewConsent checks the immutable operator receipt rather than any
// prompt text. The grant itself is neither created nor updated by this consent.
func loadWakeReviewConsent(ctx context.Context, tx *sql.Tx, inputID, scope string) (operatorTurn, cutoff string, err error) {
	wake, err := readProjectWakeReceipt(ctx, tx, inputID, scope)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if wake.cutoff == "" || (wake.state != "claimed" && wake.state != "handled") {
		return "", "", nil
	}
	end, err := time.Parse(time.RFC3339Nano, wake.requested)
	if err != nil || stamp(end) != wake.cutoff {
		return "", "", nil
	}
	return wake.turn, wake.cutoff, nil
}

// QueueProjectOperatorWake admits one explicit Web recovery per confirmed grant
// revision. It creates an input for the original owner, without replaying an
// earlier instruction, selecting a Work, or granting any additional authority.
func QueueProjectOperatorWake(ctx context.Context, tx *sql.Tx, grant ProjectDelegationReceipt, turn string) (bool, error) {
	var rootID, requested, originalCutoff string
	err := tx.QueryRowContext(ctx, `SELECT g.root_run,coalesce(json_extract(t.request_json,'$.wake_review_until'),''),
 coalesce(json_extract(original.payload,'$.review_until'),'') FROM project_delegations g
 JOIN pending_events root_input ON root_input.id=g.root_input
 JOIN events original ON original.id=root_input.event_id
 JOIN manager_chat_turns t ON t.id=? AND t.state='thinking'
 AND json_extract(t.request_json,'$.origin')='web'
 AND json_extract(t.request_json,'$.confirm_turn_id')=g.accepted_turn
 AND json_extract(t.request_json,'$.project_id')=g.project
 AND json_extract(t.request_json,'$.wake_delegation_revision')=g.revision
 WHERE g.accepted_turn=? AND g.project=? AND g.revision=? AND g.active`,
		turn, grant.AcceptedTurn, grant.Project, grant.Revision).Scan(&rootID, &requested, &originalCutoff)
	if err != nil {
		return false, err
	}
	root, err := getRun(ctx, tx, rootID)
	if err != nil {
		return false, err
	}
	g, err := loadProjectGrant(ctx, tx, root.scope)
	if err != nil {
		return false, err
	}
	if root.LocationReason != "" || root.SessionID == "" {
		return false, sql.ErrNoRows
	}
	key := projectOperatorWakeKey(g.ConfirmedByWebTurn, g.Revision)
	var seen bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM events WHERE source_key=?)", key).Scan(&seen)
	if err != nil || seen {
		return false, err
	}
	now := time.Now()
	var cutoff string
	if requested != "" {
		end, err := time.Parse(time.RFC3339Nano, requested)
		if err != nil || !end.After(now) {
			return false, ErrProjectWakeReviewDeadline
		}
		if originalCutoff != "" {
			originalEnd, err := time.Parse(time.RFC3339Nano, originalCutoff)
			if err != nil || end.After(originalEnd) {
				return false, ErrProjectWakeReviewDeadline
			}
		}
		cutoff = stamp(end)
	}
	if root.Status != "finished" {
		return false, ErrProjectWakePending
	}
	native, err := projectNativeSession(ctx, tx, root)
	if err != nil {
		return false, err
	}
	if native == "" {
		return false, sql.ErrNoRows
	}
	idle, err := projectIdleForOperatorWake(ctx, tx, root, g.Revision, "")
	if err != nil {
		return false, err
	}
	if !idle {
		return false, ErrProjectWakePending
	}
	d := root.Dispatch
	d.Prompt = "The operator has asked for one review of this continuing project delegation. Recheck current evidence and ownership, including any external executor or action that might already have taken effect. Choose useful work within the existing approved scope, or record a concrete dependency and leave independent waits intact."
	payload := map[string]any{
		"project_operator_wake": true, "operator_turn": turn, "parent_run_id": root.ID,
		"parent_native_id": native, "grant_revision": g.Revision,
		"input_actors": []string{"manager-chat:" + turn, root.ID},
	}
	if cutoff != "" {
		payload["wake_review_until"] = cutoff
		d.Prompt += " For this wake only, the operator also allows one purposeful offline review due by wake_review_until in pmc context. Use it only if a concrete dependency has no reliable event."
	}
	at := stamp(now)
	event, created, err := insertEvent(ctx, tx, key, "manual", "", marshal(payload), true, at)
	if err != nil || !created {
		return false, err
	}
	_, err = enqueue(ctx, tx, d, root.scope, event, "", 0, "", at)
	return err == nil, err
}

// Look only for existing activity bound to this owner and grant. Unrelated Work
// owners, scheduled jobs and other projects do not make this scope busy.
func projectIdleForOperatorWake(ctx context.Context, tx *sql.Tx, root Run, revision int, ownInput string) (bool, error) {
	var idle bool
	err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
 SELECT 1 FROM runs r WHERE (r.scope=?1 OR r.session_id=?2) AND
  (r.status IN ('queued','starting','running','unknown') OR r.manual_hold OR r.needs_review)
 ) AND NOT EXISTS (
 SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
 LEFT JOIN schedules s ON s.id=p.schedule_id AND s.revision=p.schedule_revision
 WHERE p.id<>?3 AND p.scope=?1 AND NOT e.retired AND (
   p.state IN ('queued','claimed') OR
   (p.state='parked' AND (s.state='active' OR p.id=(SELECT ready_input FROM project_delegations WHERE scope=?1)))
 ))`, root.scope, root.SessionID, ownInput).Scan(&idle)
	if err != nil || !idle {
		return false, err
	}
	worker, merge, err := projectOwnerWaits(ctx, tx, root.scope, revision)
	return !worker && !merge, err
}

// ProjectOwnerWaits reports current waits with an immutable return binding to
// the original project owner, for display on its Web receipt.
func ProjectOwnerWaits(ctx context.Context, tx *sql.Tx, receipt ProjectDelegationReceipt) (worker, merge bool, err error) {
	var scope string
	err = tx.QueryRowContext(ctx, `SELECT scope FROM project_delegations
 WHERE accepted_turn=? AND project=? AND revision=? AND active`, receipt.AcceptedTurn, receipt.Project, receipt.Revision).Scan(&scope)
	if err == nil {
		_, err = loadProjectGrant(ctx, tx, scope)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return projectOwnerWaits(ctx, tx, scope, receipt.Revision)
}

func projectOwnerWaits(ctx context.Context, tx *sql.Tx, scope string, revision int) (worker, merge bool, err error) {
	return projectOwnerWaitsByRun(ctx, tx, scope, revision, "")
}

func projectOwnerWaitsByRun(ctx context.Context, tx *sql.Tx, scope string, revision int, run string) (worker, merge bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
 JOIN work_items w ON w.id=p.target AND w.status='open'
 JOIN runs parent ON parent.id=json_extract(e.payload,'$.manager_return.parent_run_id')
 AND parent.scope=?1 AND parent.attempt=json_extract(e.payload,'$.manager_return.parent_attempt')
 AND parent.session_id=json_extract(e.payload,'$.manager_return.parent_session_id')
 AND parent.project_id=json_extract(e.payload,'$.manager_return.project_id')
 WHERE e.kind='manual' AND NOT e.retired AND p.state IN ('queued','claimed')
 AND (?3='' OR parent.id=?3)
 AND json_extract(e.payload,'$.manager_return.grant_revision')=?2 AND p.target_kind='work'
 AND p.target=json_extract(e.payload,'$.manager_return.work_id')
 AND (p.state<>'claimed' OR EXISTS (SELECT 1 FROM run_inputs i JOIN runs child ON child.id=i.run_id
   WHERE i.pending_id=p.id AND child.status IN ('starting','running','unknown')))
 ), EXISTS (
 SELECT 1 FROM schedules s JOIN work_items w ON w.id=s.target AND w.status='open'
 JOIN events e ON e.source_key='schedule:'||s.id||':'||
    CASE WHEN s.state='completed' THEN s.revision-1 ELSE s.revision END||':'||
    replace(s.timing_kind,'_merged','_merge_armed')
 JOIN runs parent ON parent.id=json_extract(e.payload,'$.manager_return.parent_run_id')
 AND parent.scope=?1 AND parent.attempt=json_extract(e.payload,'$.manager_return.parent_attempt')
 AND parent.session_id=json_extract(e.payload,'$.manager_return.parent_session_id')
 AND parent.project_id=json_extract(e.payload,'$.manager_return.project_id')
 WHERE s.timing_kind IN ('`+gitlabMergeTiming+`','`+gerritMergeTiming+`') AND NOT e.retired
 AND (?3='' OR parent.id=?3)
 AND json_extract(e.payload,'$.manager_return.grant_revision')=?2
 AND s.target=json_extract(e.payload,'$.manager_return.work_id')
 AND (s.state='active' OR (s.state='completed' AND EXISTS(SELECT 1 FROM pending_events p
   WHERE p.schedule_id=s.id AND p.schedule_revision=s.revision AND p.state IN ('queued','claimed'))))
 )`, scope, revision, run).Scan(&worker, &merge)
	return worker, merge, err
}

func validProjectOperatorWake(ctx context.Context, tx *sql.Tx, p queuedInput, g ProjectGrant, key string) (bool, error) {
	if p.kind != "manual" || key != projectOperatorWakeKey(g.ConfirmedByWebTurn, g.Revision) {
		return false, nil
	}
	wake, err := readProjectWakeReceipt(ctx, tx, p.id, p.scope)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	root, err := getRun(ctx, tx, wake.root)
	if err != nil {
		return false, err
	}
	if root.Status != "finished" || root.LocationReason != "" || root.SessionID != p.SessionID || root.Target != p.Target {
		return false, nil
	}
	actual, err := projectNativeSession(ctx, tx, root)
	if err != nil || wake.native == "" || actual != wake.native {
		return false, err
	}
	// Prefer a real fact when it arrives between operator admission and claim.
	return projectIdleForOperatorWake(ctx, tx, root, g.Revision, p.id)
}
