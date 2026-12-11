package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const projectGrantScope = independentManagerScope + "project-grant:"
const projectReadyNowEventSQL = "(e.kind='manual' AND e.source_key GLOB 'project-ready:*' AND json_extract(e.payload,'$.ready_from_input')<>'')"

// IsProjectOwnerRun identifies a Run already attributed by the execution context.
func IsProjectOwnerRun(ctx context.Context, tx *sql.Tx, run string) (bool, error) {
	var owns bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND role='manager' AND scope GLOB ?)`, run, projectGrantScope+"*").Scan(&owns)
	return owns, err
}

const ProjectDelegationMigration = `-- +goose Up
CREATE TABLE project_delegations (
 scope TEXT PRIMARY KEY, project TEXT NOT NULL REFERENCES missions(id),
 root_run TEXT NOT NULL UNIQUE REFERENCES runs(id), root_input TEXT NOT NULL UNIQUE REFERENCES pending_events(id),
 original_turn TEXT NOT NULL UNIQUE REFERENCES manager_chat_turns(id),
 accepted_turn TEXT NOT NULL UNIQUE REFERENCES manager_chat_turns(id),
 acp_session TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 1,
 active INTEGER NOT NULL DEFAULT 1, limits TEXT NOT NULL DEFAULT '[]',
 ready_input TEXT REFERENCES pending_events(id), released_by TEXT REFERENCES manager_chat_turns(id)
);
CREATE INDEX project_ready_delegations ON project_delegations(acp_session) WHERE active AND ready_input IS NOT NULL AND released_by IS NULL;
-- +goose StatementBegin
CREATE TRIGGER release_project_ready AFTER UPDATE OF state ON manager_chat_turns
WHEN NEW.state='answered' AND OLD.state='thinking' AND NEW.decision='reply' AND NEW.disposition=''
 AND json_extract(NEW.request_json,'$.origin')='web' AND coalesce(json_extract(NEW.request_json,'$.detail_work_id'),'')=''
BEGIN
 UPDATE project_delegations SET released_by=NEW.id
 WHERE active AND ready_input IS NOT NULL AND released_by IS NULL
 AND acp_session=(SELECT p.session_id FROM manager_chat_acp_prompts p JOIN manager_chat_acp_session s ON s.session_id=p.session_id WHERE p.turn_id=NEW.id)
 AND EXISTS(SELECT 1 FROM runs r JOIN pending_events p ON p.id=r.handoff_pending
   WHERE p.id=ready_input AND p.state='parked' AND r.status='finished' AND NOT r.manual_hold AND NOT r.needs_review);
 UPDATE pending_events SET state='queued',updated_at=NEW.updated_at
 WHERE state='parked' AND id IN(SELECT ready_input FROM project_delegations WHERE released_by=NEW.id);
END;
-- +goose StatementEnd
CREATE INDEX project_delegation_release ON project_delegations(released_by) WHERE released_by IS NOT NULL;
`

type ProjectGrant struct {
	ReviewUntil        string   `json:"review_until,omitempty"`
	PurposefulReview   bool     `json:"purposeful_review,omitempty"`
	ConfirmedByWebTurn string   `json:"confirmed_by_web_turn"`
	Original           string   `json:"original_request"`
	Limits             []string `json:"additional_restrictions,omitempty"`
	Revision           int      `json:"revision"`
}

func projectGrantOrigin(ctx context.Context, tx *sql.Tx, d *Dispatch) (original, session, reviewPolicy string, err error) {
	if d.TargetKind != "manager" || d.ProjectID == "" || d.SessionID != "" || platform.Actor(ctx) != "manager-chat:"+d.RequestID {
		return "", "", "", conflict("ongoing project work requires a confirmed Web project delegation")
	}
	err = tx.QueryRowContext(ctx, `SELECT origin.id,p.session_id,origin.text,coalesce(json_extract(receipt.action_json,'$.project_review_policy'),'') FROM manager_chat_turns t
 JOIN manager_chat_domain_receipts receipt ON receipt.consumed_by=t.id
 JOIN manager_chat_turns origin ON origin.id=receipt.turn_id
 JOIN manager_chat_acp_prompts p ON p.turn_id=origin.id
 JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=p.session_id
 WHERE t.id=? AND t.state='thinking' AND receipt.state='pending'
 AND json_extract(receipt.action_json,'$.name')='create_run'
 AND EXISTS(SELECT 1 FROM json_each(receipt.action_json,'$.refs') ref
   JOIN missions m ON m.id=json_extract(ref.value,'$.id') AND m.kind='project' AND m.status IN ('open','active')
   WHERE m.id=? AND json_extract(ref.value,'$.kind') IN('project','mission'))
 AND json_extract(t.request_json,'$.confirm_turn_id')=origin.id
 AND json_extract(t.request_json,'$.origin')='web' AND json_extract(origin.request_json,'$.origin')='web'
 AND coalesce(json_extract(origin.request_json,'$.detail_work_id'),'')=''`, d.RequestID, d.ProjectID).Scan(&original, &session, &d.Prompt, &reviewPolicy)
	if errors.Is(err, sql.ErrNoRows) {
		err = conflict("confirm the project's continuing scope on the original Web proposal")
	}
	return
}

func loadProjectGrant(ctx context.Context, q queryer, scope string) (ProjectGrant, error) {
	var g ProjectGrant
	var limits string
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN g.revision=1 THEN coalesce(json_extract(e.payload,'$.review_until'),'') ELSE '' END,
 g.revision=1 AND coalesce(json_extract(e.payload,'$.project_review_policy')=?,0),g.accepted_turn,t.text,(SELECT json_group_array(text) FROM (
 SELECT amendment.text FROM json_each(g.limits) item JOIN manager_chat_turns amendment ON amendment.id=item.value ORDER BY item.key)),g.revision FROM project_delegations g
 JOIN manager_chat_turns t ON t.id=g.original_turn JOIN manager_chat_acp_session s ON s.session_id=g.acp_session
 JOIN missions m ON m.id=g.project AND m.kind='project' AND m.status IN('open','active')
 JOIN runs root ON root.id=g.root_run AND root.scope=g.scope AND root.project_id=g.project
 JOIN pending_events p ON p.id=g.root_input AND p.scope=root.scope AND p.state NOT IN ('cancelled','expired')
 JOIN events e ON e.id=p.event_id AND NOT e.retired AND e.kind='manual' AND json_extract(e.payload,'$.request_id')=g.accepted_turn
 AND NOT root.manual_hold AND NOT root.needs_review AND root.status NOT IN('failed','unknown','cancelled')
 AND NOT EXISTS(SELECT 1 FROM runs other WHERE root.session_id<>'' AND other.session_id=root.session_id AND other.scope<>root.scope)
 AND NOT EXISTS(SELECT 1 FROM runs prior JOIN activity a ON a.object_id=prior.id AND a.kind='run.taken_over' WHERE prior.scope=g.scope)
 WHERE g.scope=? AND g.active AND s.singleton=1`, ProjectPurposeReviewPolicy, scope).Scan(&g.ReviewUntil, &g.PurposefulReview, &g.ConfirmedByWebTurn, &g.Original, &limits, &g.Revision)
	if err == nil {
		err = json.Unmarshal([]byte(limits), &g.Limits)
	}
	return g, err
}

// An accepted instruction has a server-recorded input for this delegation.
// An ordinary quoted reply never creates this link.
const projectGrantQuoteMatch = `(quoted.id IN(g.original_turn,g.accepted_turn) OR EXISTS (
 SELECT 1 FROM events e
 JOIN pending_events p ON p.event_id=e.id AND p.scope=g.scope AND p.target_kind='manager' AND p.project_id=g.project
 JOIN manager_chat_acp_prompts q ON q.turn_id=quoted.id AND q.session_id=g.acp_session
 JOIN manager_chat_domain_receipts receipt ON receipt.turn_id=quoted.id AND receipt.state='finished'
    AND json_extract(receipt.action_json,'$.name')='instruct_project_manager'
    AND json_extract(receipt.action_json,'$.status')='completed'
 WHERE quoted.state='answered' AND json_extract(quoted.request_json,'$.origin')='web'
   AND e.source_key='project-instruction:'||quoted.id AND e.kind='manual' AND NOT e.retired
   AND json_extract(e.payload,'$.operator_turn')=quoted.id AND json_extract(e.payload,'$.parent_run_id')=g.root_run
))`

// Read the current grant for an original receipt or accepted instruction quote,
// using the same session and ownership checks as execution.
func QuotedProjectGrant(ctx context.Context, tx *sql.Tx, quoted, project string) (*ProjectGrant, error) {
	var scope string
	err := tx.QueryRowContext(ctx, `SELECT g.scope FROM manager_chat_turns quoted
 JOIN project_delegations g ON `+projectGrantQuoteMatch+`
 JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=g.acp_session
 WHERE quoted.id=? AND g.active AND (?='' OR g.project=?)`, quoted, project, project).Scan(&scope)
	if err == nil {
		var g ProjectGrant
		g, err = loadProjectGrant(ctx, tx, scope)
		if err == nil {
			return &g, nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return nil, err
}

// Park a continuation with the original Manager’s provenance until its trigger.
func parkProjectReady(ctx context.Context, tx *sql.Tx, r Run, work, next, now string, schedule Schedule, immediate bool) (string, error) {
	if !strings.HasPrefix(r.scope, projectGrantScope) {
		return "", conflict("ready_work requires an ongoing project delegation")
	}
	g, err := loadProjectGrant(ctx, tx, r.scope)
	if err != nil {
		return "", err
	}
	if schedule.ID != "" && (g.ReviewUntil == "" || schedule.NextDueAt > g.ReviewUntil) {
		return "", invalid("review time must be within the offline review deadline confirmed for this delegation revision")
	}
	owner, _, err := workProject(ctx, tx, work)
	if err != nil {
		return "", err
	}
	if owner != r.ProjectID {
		return "", conflict("ready Work belongs to another project")
	}
	var rev int
	var reportID string
	if err := tx.QueryRowContext(ctx, `SELECT revision,coalesce(json_extract(`+platform.ExecutionReportSQL("w.id")+`,'$.id'),'') FROM work_items w WHERE id=? AND status='open'`, work).Scan(&rev, &reportID); errors.Is(err, sql.ErrNoRows) {
		return "", conflict("ready Work is no longer open")
	} else if err != nil {
		return "", err
	}
	var cause string
	if immediate {
		if r.Attempt != 1 {
			return "", conflict("a checkpoint recovery cannot queue an immediate ready Work")
		}
		cause, err = projectHandoffInput(ctx, tx, r, g.Revision, "claimed")
		if errors.Is(err, sql.ErrNoRows) {
			return "", conflict("an immediate ready Work requires a new operator input or verified result")
		}
		if err != nil {
			return "", err
		}
		available, err := reviewWorkRevision(ctx, tx, r.ProjectID, work)
		if err != nil {
			return "", err
		}
		if available != rev {
			return "", conflict("ready Work has another current executor or is under manual control")
		}
	}
	ref := managerReturn{ParentID: r.ID, Attempt: r.Attempt, Session: r.SessionID, Project: r.ProjectID, Work: work}
	// Native identity may only be learned at terminal observation. Claim verifies
	// the actual settled parent and its session before resuming.
	key := fmt.Sprintf("project-ready:%s:%d:%s:%d:%s", r.scope, g.Revision, work, rev, reportID)
	payload := map[string]any{"input_actors": []string{r.ID}, "project_ready": ref, "work_revision": rev, "execution_report": reportID, "grant_revision": g.Revision}
	if immediate {
		key += ":immediate:" + cause
		payload["ready_from_input"] = cause
	}
	event, created, err := insertEvent(ctx, tx, key, "manual", "", marshal(payload), true, now)
	if err != nil {
		return "", err
	}
	d := r.Dispatch
	d.Prompt = "Recheck this ready Work in the current project delegation: " + work + ". Prior handoff (evidence only): " + next
	if !created {
		if immediate && r.HandoffPending != "" {
			// Checkpoint replacement may change the text of its still-unclaimed
			// arrangement. The event and its original cause remain unchanged.
			res, err := tx.ExecContext(ctx, `UPDATE pending_events SET prompt=?,state='parked',updated_at=?
				WHERE id=? AND state='cancelled' AND event_id IN (SELECT id FROM events WHERE source_key=? AND NOT retired)`, d.Prompt, now, r.HandoffPending, key)
			if err != nil {
				return "", err
			}
			if changed, err := res.RowsAffected(); changed == 1 || err != nil {
				return r.HandoffPending, err
			}
		}
		return "", conflict("this Work revision already has a registered project handoff")
	}
	id, err := enqueue(ctx, tx, d, r.scope, event, schedule.ID, schedule.Revision, "", now)
	if err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE pending_events SET state='parked' WHERE id=?", id); err != nil {
		return "", err
	}
	if immediate {
		return id, nil
	}
	// Only untimed handoffs are released by the Web-answer trigger.
	_, err = tx.ExecContext(ctx, "UPDATE project_delegations SET ready_input=CASE WHEN ?='' THEN ? END,released_by=NULL WHERE scope=?", schedule.ID, id, r.scope)
	return id, err
}

func settleProjectReadyNow(ctx context.Context, tx *sql.Tx, r Run, settledInputs []string, now string) error {
	_, err := tx.ExecContext(ctx, `UPDATE pending_events AS p SET updated_at=?,state=(SELECT CASE WHEN
		json_extract(e.payload,'$.ready_from_input') IN (SELECT value FROM json_each(?)) THEN 'queued' ELSE 'cancelled' END
		FROM events e WHERE e.id=p.event_id)
		WHERE id=? AND state='parked' AND event_id IN (SELECT e.id FROM events e WHERE NOT e.retired AND `+projectReadyNowEventSQL+`)`, now, marshal(settledInputs), r.HandoffPending)
	if err != nil || len(settledInputs) == 0 {
		return err
	}
	// Successful release supersedes earlier unclaimed handoffs for the same Work.
	// A failed or replaced checkpoint must leave the older wait intact.
	_, err = tx.ExecContext(ctx, `UPDATE pending_events AS old SET state='cancelled',updated_at=?
		WHERE scope=? AND session_id=? AND id<>? AND state IN ('parked','queued')
		AND EXISTS (SELECT 1 FROM pending_events p JOIN events current ON current.id=p.event_id JOIN events e ON e.id=old.event_id
			WHERE p.id=? AND p.state='queued' AND old.project_id=p.project_id AND old.created_at<=p.created_at
			AND (old.id=(SELECT ready_input FROM project_delegations WHERE scope=old.scope) OR `+projectReadyNowEventSQL+`)
			AND json_extract(e.payload,'$.project_ready.work_id')=json_extract(current.payload,'$.project_ready.work_id')
			AND json_extract(e.payload,'$.grant_revision')=json_extract(current.payload,'$.grant_revision'))`, now, r.scope, r.SessionID, r.HandoffPending, r.HandoffPending)
	return err
}

func validProjectInput(ctx context.Context, tx *sql.Tx, p queuedInput, now time.Time, watches GerritWatchMatcher) (bool, error) {
	g, err := loadProjectGrant(ctx, tx, p.scope)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var root, project, instructionRoot, native, sourceKey string
	if err = tx.QueryRowContext(ctx, `SELECT g.root_input,g.project,CASE WHEN e.kind='manual'
 AND e.source_key='project-instruction:'||json_extract(e.payload,'$.operator_turn')
 AND json_extract(e.payload,'$.grant_revision')=g.revision AND json_extract(e.payload,'$.parent_run_id')=g.root_run
 THEN g.root_run ELSE '' END,coalesce(json_extract(e.payload,'$.parent_native_id'),''),e.source_key
 FROM project_delegations g JOIN events e ON e.id=? WHERE g.scope=?`, p.event, p.scope).Scan(&root, &project, &instructionRoot, &native, &sourceKey); err != nil {
		return false, err
	}
	if project != p.ProjectID {
		return false, nil
	}
	if p.id == root {
		return g.Revision == 1, nil
	}
	if strings.HasPrefix(sourceKey, projectOperatorWakePrefix) {
		return validProjectOperatorWake(ctx, tx, p, g, sourceKey)
	}
	if strings.HasPrefix(sourceKey, projectHandoffPrefix) {
		return validProjectHandoffCorrection(ctx, tx, p, g, sourceKey)
	}
	if instructionRoot != "" {
		r, err := getRun(ctx, tx, instructionRoot)
		if err != nil {
			return false, err
		}
		if r.SessionID != p.SessionID || r.LocationReason != "" || r.ProjectID != p.ProjectID || r.scope != p.scope || r.Target != p.Target {
			return false, nil
		}
		actual, err := projectNativeSession(ctx, tx, r)
		return native != "" && actual == native, err
	}
	if p.artifact != "" && strings.HasPrefix(sourceKey, projectSCMPrefix) {
		return validProjectSCMInput(ctx, tx, p, watches)
	}
	if p.kind == managerResultInput {
		// The normal result claim also checks the delegating version and native session.
		return true, nil
	}
	if p.kind == projectReviewInput {
		return validProjectReview(ctx, tx, p, g, now)
	}
	return validProjectReady(ctx, tx, p, g, now, false)
}

func validProjectReady(ctx context.Context, tx *sql.Tx, p queuedInput, g ProjectGrant, now time.Time, onReceipt bool) (bool, error) {
	var payload string
	err := tx.QueryRowContext(ctx, `SELECT e.payload FROM project_delegations g JOIN pending_events p ON p.scope=g.scope
 JOIN events e ON e.id=p.event_id JOIN runs parent ON parent.id=json_extract(e.payload,'$.project_ready.parent_run_id')
 JOIN work_items w ON w.id=json_extract(e.payload,'$.project_ready.work_id')
 LEFT JOIN updates latest ON latest.id=json_extract(`+platform.ExecutionReportSQL("w.id")+`,'$.id')
 WHERE g.scope=? AND p.id=? AND parent.status='finished' AND parent.handoff_pending=p.id
 AND CASE WHEN json_extract(e.payload,'$.ready_from_input')<>'' THEN
   p.schedule_id='' AND coalesce(latest.id,'')=json_extract(e.payload,'$.execution_report')
   AND NOT EXISTS(SELECT 1 FROM pending_events newer JOIN events instruction ON instruction.id=newer.event_id
    WHERE newer.scope=p.scope AND newer.session_id=p.session_id AND newer.created_at>parent.started_at
    AND newer.state IN ('queued','claimed','handled') AND NOT instruction.retired
    AND instruction.kind='manual' AND instruction.source_key GLOB 'project-instruction:*')
 WHEN p.schedule_id='' THEN
   g.ready_input=p.id AND (g.released_by IS NOT NULL OR ?)
   AND coalesce(latest.id,'')=json_extract(e.payload,'$.execution_report')
   AND (NOT ? OR latest.id IS NULL OR coalesce(latest.run_id,'')<>'' OR latest.kind='execution_delivered')
 ELSE parent.handoff_schedule=p.schedule_id AND p.schedule_revision=1 AND ? >= ?
   AND latest.kind='execution_delivered'
   AND latest.id<>json_extract(e.payload,'$.execution_report')
 END
 AND w.status='open' AND w.revision=json_extract(e.payload,'$.work_revision') AND g.revision=json_extract(e.payload,'$.grant_revision')
 AND NOT EXISTS(SELECT 1 FROM runs busy WHERE busy.scope='work:'||w.id AND (busy.status IN ('queued','starting','running','unknown') OR busy.manual_hold OR busy.needs_review))`, p.scope, p.id, onReceipt, onReceipt, g.ReviewUntil, stamp(now)).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var data struct {
		Ref      managerReturn `json:"project_ready"`
		Cause    string        `json:"ready_from_input"`
		Revision int           `json:"work_revision"`
	}
	if err = json.Unmarshal([]byte(payload), &data); err != nil {
		return false, err
	}
	parent, native, err := data.Ref.destination(ctx, tx)
	if err != nil || native == "" || parent.scope != p.scope || parent.SessionID != p.SessionID {
		return false, err
	}
	if data.Cause == "" {
		return true, nil
	}
	cause, err := projectHandoffInput(ctx, tx, parent, g.Revision, "handled")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || cause != data.Cause {
		return false, err
	}
	revision, err := reviewWorkRevision(ctx, tx, p.ProjectID, data.Ref.Work)
	return err == nil && revision == data.Revision, err
}

// Carry still-current independent handoffs into the real Worker return before
// its competing inputs are cancelled.
func projectHandoffOnReturn(ctx context.Context, tx *sql.Tx, receipt queuedInput) (string, error) {
	inputs, err := scanList(ctx, tx, "SELECT "+queueColumns+pendingJoin+`
 JOIN project_delegations g ON g.scope=p.scope
 JOIN events receipt ON receipt.id=?
 WHERE p.scope=? AND p.session_id=? AND p.project_id=? AND p.state IN('parked','queued')
 AND p.schedule_id='' AND NOT e.retired AND e.kind='manual'
	AND (g.ready_input=p.id OR p.state='queued' AND `+projectReadyNowEventSQL+`)
 AND json_extract(e.payload,'$.project_ready.work_id')<>json_extract(receipt.payload,'$.work_id')
	ORDER BY p.created_at,p.id`, scanQueued, receipt.event, receipt.scope, receipt.SessionID, receipt.ProjectID)
	if err != nil || len(inputs) == 0 {
		return "", err
	}
	g, err := loadProjectGrant(ctx, tx, receipt.scope)
	if err != nil {
		return "", err
	}
	var handoffs []string
	for _, ready := range inputs {
		valid, err := validProjectReady(ctx, tx, ready, g, time.Now(), true)
		if err != nil {
			return "", err
		}
		if valid {
			handoffs = append(handoffs, ready.Prompt)
		}
	}
	return strings.Join(handoffs, "\n"), nil
}

func hasExternalExecutor(ctx context.Context, tx *sql.Tx, work string) (bool, error) {
	var owned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM updates
 WHERE id=json_extract(`+platform.ExecutionReportSQL("?")+`,'$.id') AND coalesce(run_id,'')='' AND kind<>'execution_delivered')`, work).Scan(&owned)
	return owned, err
}

const projectReviewBy = "project_manager"

// The parked input is the occurrence identity. Releasing it and closing the
// one-shot clock commit together; no separate schedule dispatch can run.
func fireProjectReview(ctx context.Context, tx *sql.Tx, s Schedule, now time.Time) error {
	p, err := scanQueued(tx.QueryRowContext(ctx, "SELECT "+queueColumns+pendingJoin+` WHERE p.schedule_id=? AND p.schedule_revision=? AND p.state='parked' AND `+projectReviewEventSQL+` AND NOT e.retired`, s.ID, s.Revision))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		valid, err := validProjectInput(ctx, tx, p, now, nil)
		if err != nil {
			return err
		}
		state := "cancelled"
		if valid {
			state = "queued"
		}
		if _, err = tx.ExecContext(ctx, "UPDATE pending_events SET state=?,updated_at=? WHERE id=? AND state='parked'", state, stamp(now), p.id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE schedules SET state='completed',next_due_at='',last_dispatch_at=?,updated_at=? WHERE id=? AND state='active' AND revision=?", stamp(now), stamp(now), s.ID, s.Revision)
	return err
}

// ProjectDelegationReceipt identifies the version reviewed by the operator.
type ProjectDelegationReceipt struct {
	AcceptedTurn string `json:"accepted_turn"`
	Project      string `json:"project_id"`
	Revision     int    `json:"revision"`
	Active       bool   `json:"active"`
}

func WebProjectDelegation(ctx context.Context, tx *sql.Tx, accepted string) (g ProjectDelegationReceipt, err error) {
	err = tx.QueryRowContext(ctx, `SELECT g.accepted_turn,g.project,g.revision,g.active FROM project_delegations g
 JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=g.acp_session
 WHERE g.accepted_turn=?`, accepted).Scan(&g.AcceptedTurn, &g.Project, &g.Revision, &g.Active)
	return
}

// Resolve the operator's words in their original ACP turn. Nothing is changed until confirmed.
func ProposedProjectDelegation(ctx context.Context, tx *sql.Tx, turn, namedRun string) (g ProjectDelegationReceipt, err error) {
	err = tx.QueryRowContext(ctx, `SELECT min(g.accepted_turn),min(g.project),min(g.revision),min(g.active) FROM manager_chat_turns t
 JOIN manager_chat_acp_prompts p ON p.turn_id=t.id
 JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=p.session_id
 LEFT JOIN manager_chat_turns quoted ON quoted.id=json_extract(t.request_json,'$.reply_to_turn')
 JOIN project_delegations g ON g.acp_session=s.session_id
 AND (?='' OR g.root_run=?) AND (coalesce(json_extract(t.request_json,'$.project_id'),'')='' OR g.project=json_extract(t.request_json,'$.project_id'))
 AND (`+projectGrantQuoteMatch+`
 OR (coalesce(json_extract(t.request_json,'$.reply_to_turn'),'')='' AND g.active
     AND (json_extract(t.request_json,'$.project_id')=g.project OR g.root_run=?)))
 WHERE t.id=? AND t.state='thinking' AND json_extract(t.request_json,'$.origin')='web'
 AND coalesce(json_extract(t.request_json,'$.detail_work_id'),'')='' HAVING count(*)=1`, namedRun, namedRun, namedRun, turn).Scan(&g.AcceptedTurn, &g.Project, &g.Revision, &g.Active)
	return
}

// Queue the operator's own words for the already confirmed Manager. This input
// neither replaces the grant nor consumes a Work handoff.
func QueueProjectInstruction(ctx context.Context, tx *sql.Tx, grant ProjectDelegationReceipt, turn string) error {
	var rootID, text string
	err := tx.QueryRowContext(ctx, `SELECT g.root_run,t.text FROM project_delegations g
 JOIN manager_chat_turns t ON t.id=? AND t.state='thinking' AND json_extract(t.request_json,'$.origin')='web'
 JOIN manager_chat_acp_prompts p ON p.turn_id=t.id AND p.session_id=g.acp_session
 WHERE g.accepted_turn=? AND g.project=? AND g.active AND g.revision=?`, turn, grant.AcceptedTurn, grant.Project, grant.Revision).Scan(&rootID, &text)
	if err != nil {
		return err
	}
	root, err := getRun(ctx, tx, rootID)
	if err != nil {
		return err
	}
	g, err := loadProjectGrant(ctx, tx, root.scope)
	if err != nil {
		return err
	}
	if g.Revision != grant.Revision || root.SessionID == "" || root.LocationReason != "" {
		return sql.ErrNoRows
	}
	native, err := projectNativeSession(ctx, tx, root)
	if err != nil {
		return err
	}
	if native == "" {
		return sql.ErrNoRows
	}
	d := root.Dispatch
	d.Prompt = "The operator has sent an instruction under the existing project delegation. Read project_delegation and operator_message. Check new evidence and the current executor before continuing the requested work or changing its order; reuse their result if available. Keep the original scope, restrictions, deadline and independent waits. If the request needs new authority, leave that part unexecuted."
	now := nowStamp()
	event, created, err := insertEvent(ctx, tx, "project-instruction:"+turn, "manual", "", marshal(map[string]any{
		"operator_turn": turn, "operator_message": text, "parent_run_id": root.ID, "parent_native_id": native, "grant_revision": grant.Revision,
		"input_actors": []string{"manager-chat:" + turn, root.ID},
	}), true, now)
	if err != nil {
		return err
	}
	if !created {
		return conflict("this operator message already has a project input")
	}
	_, err = enqueue(ctx, tx, d, root.scope, event, "", 0, "", now)
	return err
}

// Consume only the version shown on this Web receipt. The caller records the
// confirmation outcome in the same transaction. Limits retain the user's text.
func ConfirmProjectDelegation(ctx context.Context, tx *sql.Tx, g ProjectDelegationReceipt, mode, restrictionTurn string) error {
	if mode != "stop" && (mode != "narrow" || restrictionTurn == "") {
		return invalid("unsupported project delegation change")
	}
	var scope string
	err := tx.QueryRowContext(ctx, `SELECT g.scope FROM project_delegations g
 JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=g.acp_session
 WHERE g.accepted_turn=? AND g.project=? AND g.revision=? AND g.active`, g.AcceptedTurn, g.Project, g.Revision).Scan(&scope)
	if err != nil {
		return err
	}
	if err = cancelProjectManagedMergeWaits(ctx, tx, scope, g.Revision); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE schedules SET state='cancelled',next_due_at='',revision=revision+1,updated_at=?
 WHERE state='active' AND id IN (SELECT schedule_id FROM pending_events WHERE scope=? AND schedule_id<>'' AND state='parked')`, nowStamp(), scope); err != nil {
		return err
	}
	// Invalidate parked and queued work now. Inputs already being handled
	// retain their history; their execution credentials cannot submit new work.
	if _, err = tx.ExecContext(ctx, `UPDATE pending_events SET state=CASE state WHEN 'claimed' THEN 'revoked' ELSE 'cancelled' END,updated_at=?
 WHERE scope=? AND state IN('queued','parked','claimed')`, nowStamp(), scope); err != nil {
		return err
	}
	// A queued child can share a Run with other inputs. Withdraw only this
	// grant's exact input and retire its empty placeholder when nothing else owns it.
	rows, err := scanList(ctx, tx, `SELECT p.id,p.preferred_run FROM pending_events p JOIN events e ON e.id=p.event_id
       JOIN runs parent ON parent.id=json_extract(e.payload,'$.manager_return.parent_run_id')
       WHERE parent.scope=? AND p.state IN('queued','parked') AND e.kind='manual'`, func(s scanner) ([2]string, error) {
		var ids [2]string
		err := s.Scan(&ids[0], &ids[1])
		return ids, err
	}, scope)
	if err != nil {
		return err
	}
	for _, ids := range rows {
		if err = cancelQueuedProjectChild(ctx, tx, ids[0], ids[1]); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE run_contexts SET revoked=1 WHERE run_id IN(SELECT id FROM runs WHERE scope=?)`, scope); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',ended_at=?,updated_at=? WHERE scope=? AND status='queued'`, nowStamp(), nowStamp(), scope); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE project_delegations SET active=?, revision=revision+1, ready_input=NULL,released_by=NULL,
 limits=CASE WHEN ?='narrow' THEN json_insert(limits,'$[#]',?) ELSE limits END WHERE scope=?`, mode != "stop", mode, restrictionTurn, scope)
	return err
}

func cancelQueuedProjectChild(ctx context.Context, tx *sql.Tx, input, preferredRun string) error {
	now := nowStamp()
	if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE id=? AND state IN('queued','parked')", now, input); err != nil {
		return err
	}
	if preferredRun == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',ended_at=?,updated_at=? WHERE id=? AND status='queued'
		AND NOT EXISTS(SELECT 1 FROM pending_events p WHERE p.scope=runs.scope AND p.state IN('queued','parked','claimed'))`, now, now, preferredRun)
	return err
}

// A failed result turn can hand its evidence back only while its exact claimed
// input, originating grant, Work and global session still agree.
const GrantFailurePrefix = "project-manager-failure/grant/"

type ProjectFailureGrant struct {
	ProjectGrant
	Work          string `json:"work_id"`
	Child         string `json:"worker_run_id"`
	Session       string `json:"-"`
	OriginRequest string `json:"-"`
	WorkRevision  int    `json:"-"`
	CanContinue   bool   `json:"can_continue_worker"`
	latestUpdate  string
	assignment    string
}

func claimedFailureGrant(ctx context.Context, tx *sql.Tx, run string, attempt int, input string) (ProjectFailureGrant, error) {
	var g ProjectFailureGrant
	var scope, project string
	err := tx.QueryRowContext(ctx, `SELECT g.scope,g.project,g.acp_session,t.request_json,w.id,w.revision,child.id
 FROM runs r JOIN project_delegations g ON g.scope=r.scope AND g.project=r.project_id
 JOIN manager_chat_turns t ON t.id=g.original_turn
 JOIN run_inputs i ON i.run_id=r.id AND i.pending_id=?
 JOIN pending_events p ON p.id=i.pending_id AND p.scope=r.scope AND p.state='claimed' AND p.session_id=r.session_id
 JOIN events e ON e.id=p.event_id AND e.kind='manager.delegation_result' AND NOT e.retired
 JOIN work_items w ON w.id=json_extract(e.payload,'$.work_id') AND w.status='open'
 JOIN runs child ON child.id=json_extract(e.payload,'$.child_run_id') AND child.role='worker'
 AND child.target_kind='work' AND child.target=w.id AND child.attempt=json_extract(e.payload,'$.child_attempt')
 JOIN run_inputs ci ON ci.run_id=child.id AND ci.pending_id=json_extract(e.payload,'$.delegated_input_id')
 WHERE r.id=? AND r.attempt=? AND r.status='failed' AND r.needs_review AND NOT r.manual_hold
 AND g.revision=json_extract(e.payload,'$.grant_revision')`, input, run, attempt).Scan(&scope, &project, &g.Session, &g.OriginRequest, &g.Work, &g.WorkRevision, &g.Child)
	if err != nil {
		return g, err
	}
	owner, _, err := workProject(ctx, tx, g.Work)
	if err != nil {
		return g, err
	}
	if owner != project {
		return g, sql.ErrNoRows
	}
	g.ProjectGrant, err = loadProjectGrant(ctx, tx, scope)
	return g, err
}

func CurrentProjectFailureGrant(ctx context.Context, tx *sql.Tx, key string) (ProjectFailureGrant, error) {
	return currentProjectFailureGrant(ctx, tx, key, "")
}

func currentProjectFailureGrant(ctx context.Context, tx *sql.Tx, key, ownQueuedRun string) (ProjectFailureGrant, error) {
	var run, input, turn, work string
	var attempt, rev int
	err := tx.QueryRowContext(ctx, `SELECT json_extract(payload,'$.run_id'),json_extract(payload,'$.attempt'),json_extract(payload,'$.result_input_id'),
 json_extract(payload,'$.grant_turn'),json_extract(payload,'$.grant_revision'),json_extract(payload,'$.work_id')
 FROM events WHERE source_key=? AND kind='manager.project_failed' AND NOT retired`, key).Scan(&run, &attempt, &input, &turn, &rev, &work)
	if err != nil {
		return ProjectFailureGrant{}, err
	}
	g, err := claimedFailureGrant(ctx, tx, run, attempt, input)
	if err == nil && (g.ConfirmedByWebTurn != turn || g.Revision != rev || g.Work != work) {
		err = sql.ErrNoRows
	}
	if err != nil {
		return g, err
	}
	// A record-only recovery remains available when the old assignment is no longer executable.
	err = tx.QueryRowContext(ctx, `SELECT d.prompt, coalesce((SELECT id FROM updates WHERE target_type='work' AND target_id=w.id ORDER BY created_at DESC,rowid DESC LIMIT 1),''),
		d.state='handled' AND d.session_id='' AND child.status='finished' AND child.ended_at<>'' AND NOT child.manual_hold AND NOT child.needs_review
		AND `+platform.RunLocationSQL("child")+`='' AND w.health<>'blocked' AND `+platform.ManualStartSQL+`=''
		AND CASE WHEN json_valid(child.checkpoint) THEN trim(coalesce(json_extract(child.checkpoint,'$.summary'),''))<>'' ELSE 0 END
		AND NOT EXISTS(SELECT 1 FROM run_inputs other WHERE other.run_id=child.id AND other.pending_id<>d.id)
		AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.scope=child.scope AND r.id NOT IN(child.id,?) AND
			(r.created_at>=child.created_at OR r.manual_hold OR r.needs_review OR r.status IN ('queued','starting','running','unknown')))
		AND NOT EXISTS(SELECT 1 FROM pending_events p WHERE p.scope=child.scope AND p.state IN('queued','parked','claimed')
			AND (p.preferred_run='' OR p.preferred_run<>?))
		AND NOT EXISTS(SELECT 1 FROM schedules WHERE target_kind='work' AND target=w.id AND state='active')
		AND NOT EXISTS(SELECT 1 FROM attentions WHERE target_type='work' AND target_id=w.id AND state='open')
		AND NOT EXISTS(SELECT 1 FROM pending_events pi JOIN events ei ON ei.id=pi.event_id
			WHERE pi.scope=result.scope AND ei.source_key GLOB 'project-instruction:*' AND pi.created_at>=d.created_at AND NOT ei.retired)
		FROM pending_events result JOIN events e ON e.id=result.event_id
		JOIN pending_events d ON d.id=json_extract(e.payload,'$.delegated_input_id')
		JOIN runs child ON child.id=? JOIN work_items w ON w.id=? WHERE result.id=?`, ownQueuedRun, ownQueuedRun, g.Child, g.Work, input).Scan(&g.assignment, &g.latestUpdate, &g.CanContinue)
	if err == nil && g.CanContinue {
		var external bool
		external, err = hasExternalExecutor(ctx, tx, g.Work)
		g.CanContinue = !external
	}
	return g, err
}

// A selected recovery is one new input on the original Work. It does not replay the
// failed Manager's claimed input or register another failure wake.
type failureHandoff struct {
	Key          string `json:"key"`
	WorkRevision int    `json:"work_revision"`
	LatestUpdate string `json:"latest_update"`
}

func (g ProjectFailureGrant) QueueRemainingWork(ctx context.Context, tx *sql.Tx, key, turn, focus string, seen ProjectFailureGrant) (Run, error) {
	if !g.CanContinue || !seen.CanContinue || g.latestUpdate != seen.latestUpdate || g.WorkRevision != seen.WorkRevision {
		return Run{}, sql.ErrNoRows
	}
	child, err := getRun(ctx, tx, g.Child)
	if err != nil {
		return Run{}, err
	}
	// Keep the actual accepted Worker binding. No model-supplied destination,
	// model, new stage or executable is accepted at this boundary.
	d := child.Dispatch
	d.SessionID = ""
	d.Prompt = "Continue only the unfinished part of this Work's original Worker assignment: " + g.assignment +
		"\nPrior Worker receipt (evidence): " + g.Child + ". Inspect the receipt and existing effects before acting. Reuse completed work; if another executor owns it or effects cannot be verified, stop and record the dependency." +
		"\nManager's narrower assignment and applicable restrictions (cannot expand the original assignment): " + focus
	return queuePreparedChatWork(ctx, tx, turn, chatWorkInput, chatWorkInputPayload{Dispatch: d, FailureHandoff: &failureHandoff{key, g.WorkRevision, g.latestUpdate}})
}

func validFailureHandoff(ctx context.Context, tx *sql.Tx, p queuedInput) (bool, error) {
	var h failureHandoff
	if err := json.Unmarshal([]byte(p.failureHandoff), &h); err != nil {
		return false, err
	}
	g, err := currentProjectFailureGrant(ctx, tx, h.Key, p.preferredRun)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil && g.CanContinue && g.Work == p.Target && g.WorkRevision == h.WorkRevision && g.latestUpdate == h.LatestUpdate {
		return true, nil
	}
	// This chat input owns a distinct placeholder Run.
	now := nowStamp()
	if _, err = tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE id=? AND state='queued'", now, p.id); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE runs SET status='cancelled',ended_at=?,updated_at=? WHERE id=? AND status='queued'", now, now, p.preferredRun)
	return false, err
}
