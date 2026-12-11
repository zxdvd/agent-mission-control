package managerchat

import (
	"context"
	"database/sql"
	"errors"

	"github.com/zxdvd/agent-mission-control/internal/execution"
)

type managerFollowup struct {
	Run       string `json:"run_id"`
	Work      string `json:"work_id"`
	WorkTitle string `json:"work_title"`
	Update    string `json:"update_id,omitempty"`
	Summary   string `json:"summary"`
}

// Attach the latest settled return to its Web admission receipt. A Run can
// receive multiple requests, so the original turn must own its sole input.
func attachManagerFollowup(ctx context.Context, tx *sql.Tx, turn *Turn) error {
	if turn.Action == nil || turn.Action.Name != "create_run" {
		return nil
	}
	originID := turn.ID
	if turn.Action.Status == "confirmation_required" && !turn.Action.ConfirmationPending {
		// The natural request owns progress. Its explicit confirmation keeps
		// the admission receipt. Resolve only this exact consumed proposal.
		err := tx.QueryRowContext(ctx, `SELECT q.request_id FROM manager_chat_domain_receipts proposal
           JOIN dispatch_requests q ON q.request_id=proposal.consumed_by
           WHERE proposal.turn_id=? AND json_extract(q.request_json,'$.ongoing_project')=1`, turn.ID).Scan(&originID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		accepted, err := turnByID(ctx, tx, originID)
		if err != nil {
			return err
		}
		turn.RunID, turn.RunStatus, turn.RunSummary, turn.RunError, turn.RunNeedsReview = accepted.RunID, accepted.RunStatus, accepted.RunSummary, accepted.RunError, accepted.RunNeedsReview
		grant, err := execution.WebProjectDelegation(ctx, tx, originID)
		if err == nil {
			turn.ProjectDelegation = &grant
			if grant.Active {
				turn.ProjectHandoff, err = readProjectHandoff(ctx, tx, grant)
				if err != nil {
					return err
				}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	} else if turn.Action.Status != "completed" {
		return nil
	}
	if turn.RunStatus != "finished" {
		return nil
	}
	var result managerFollowup
	var cwd, summary string
	args := []any{turn.RunID, originID, turn.ID}
	err := tx.QueryRowContext(ctx, settledManagerReturns+`
	SELECT r.id,w.id,w.title,coalesce(u.id,''),r.cwd,coalesce(u.summary,json_extract(r.checkpoint,'$.summary'))
	FROM returns JOIN runs r ON r.id=returns.run_id JOIN work_items w ON w.id=returns.work_id
	LEFT JOIN updates u ON u.id=(SELECT id FROM updates WHERE target_type='work' AND target_id=w.id
		AND run_id=r.id AND actor=r.id AND kind IN ('finding','result') AND created_at<=r.ended_at
		ORDER BY created_at DESC,id DESC LIMIT 1)
	WHERE trim(coalesce(u.summary,json_extract(r.checkpoint,'$.summary')))<>''
	ORDER BY r.ended_at DESC,r.id DESC LIMIT 1`, args...).
		Scan(&result.Run, &result.Work, &result.WorkTitle, &result.Update, &cwd, &summary)
	if err == nil {
		result.WorkTitle = NotificationText(result.WorkTitle)
		result.Summary = DeliveryExcerpt(summary, cwd, 240)
		turn.ManagerFollowup = &result
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := tx.QueryContext(ctx, settledManagerReturns+`
	SELECT DISTINCT w.id,w.title,returns.project_id FROM returns
	JOIN runs r ON r.id=returns.run_id AND r.project_id=returns.project_id
	JOIN updates u ON u.run_id=r.id AND u.actor=r.id AND u.kind IN ('finding','result')
		AND u.target_type='work' AND u.created_at BETWEEN r.created_at AND r.ended_at
	JOIN work_items w ON w.id=u.target_id
	ORDER BY w.title COLLATE NOCASE,w.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		ref := ActionReference{Kind: "work"}
		var project string
		if err := rows.Scan(&ref.ID, &ref.Label, &project); err != nil {
			return err
		}
		owner, err := execution.ChatWorkProject(ctx, tx, ref.ID)
		if err != nil {
			return err
		}
		if owner == project {
			ref.Label = NotificationExcerpt(ref.Label, 160)
			turn.ReplyRefs = addActionReference(turn.ReplyRefs, ref)
		}
	}
	return rows.Err()
}

const settledManagerReturns = `WITH RECURSIVE returns(run_id,work_id,project_id) AS (
		SELECT root.id,'',root.project_id FROM manager_chat_turns origin
		JOIN dispatch_requests request ON request.request_id=origin.id
		JOIN runs root ON root.id=request.run_id AND root.id=? AND root.role='manager' AND root.project_id<>''
		JOIN run_inputs owned ON owned.run_id=root.id
		JOIN pending_events p ON p.id=owned.pending_id AND p.state='handled' AND p.updated_at=root.ended_at
		JOIN events e ON e.id=p.event_id AND e.kind='manual' AND NOT e.retired
			AND json_extract(e.payload,'$.request_id')=origin.id
		WHERE origin.id=? AND json_extract(origin.request_json,'$.origin')='web'
        AND (coalesce(json_extract(request.request_json,'$.ongoing_project'),0)=0 OR json_extract(origin.request_json,'$.confirm_turn_id')=?)
		AND coalesce(json_extract(origin.request_json,'$.detail_work_id'),'')=''
		AND NOT EXISTS (SELECT 1 FROM run_inputs other WHERE other.run_id=root.id AND other.pending_id<>p.id)
		UNION
		SELECT resumed.id,coalesce(json_extract(e.payload,'$.work_id'),json_extract(e.payload,'$.project_ready.work_id'),
			json_extract(e.payload,'$.project_review.work_id'),''),returns.project_id FROM returns
		JOIN runs parent ON parent.id=returns.run_id
		JOIN pending_events p ON p.scope=parent.scope AND p.state='handled' AND p.created_at>=parent.created_at
		JOIN events e ON e.id=p.event_id AND NOT e.retired AND (
            (e.kind='manager.delegation_result' AND json_extract(e.payload,'$.parent_run_id')=parent.id
             AND json_extract(e.payload,'$.parent_attempt')=parent.attempt)
            OR (e.kind='manual' AND e.source_key='project-instruction:'||json_extract(e.payload,'$.operator_turn')
             AND json_extract(e.payload,'$.parent_run_id')=parent.id AND p.session_id=parent.session_id)
            OR (e.kind='manual' AND json_extract(e.payload,'$.project_operator_wake')=1
             AND json_extract(e.payload,'$.parent_run_id')=parent.id AND p.session_id=parent.session_id
             AND EXISTS (SELECT 1 FROM project_delegations g WHERE g.root_run=parent.id AND g.scope=p.scope
               AND e.source_key='project-operator-wake:'||g.accepted_turn||':'||json_extract(e.payload,'$.grant_revision')))
            OR (e.kind='manual' AND e.source_key GLOB 'project-scm:*' AND json_extract(e.payload,'$.scm_observation')=1
             AND json_extract(e.payload,'$.parent_run_id')=parent.id AND json_extract(e.payload,'$.parent_attempt')=parent.attempt
             AND p.session_id=parent.session_id AND p.project_id=parent.project_id)
            OR (e.kind='manual' AND json_extract(e.payload,'$.project_handoff')=1
             AND e.source_key='project-handoff:'||json_extract(e.payload,'$.settled_input_id')
             AND json_extract(e.payload,'$.parent_run_id')=parent.id AND json_extract(e.payload,'$.parent_attempt')=parent.attempt
             AND p.session_id=parent.session_id AND p.project_id=parent.project_id
             AND EXISTS (SELECT 1 FROM sessions s WHERE s.id=p.session_id AND s.native_id<>''
               AND s.native_id=json_extract(e.payload,'$.parent_native_id'))
             AND EXISTS (SELECT 1 FROM run_inputs i JOIN pending_events cause ON cause.id=i.pending_id
               WHERE i.run_id=parent.id AND cause.id=json_extract(e.payload,'$.settled_input_id')
               AND cause.scope=parent.scope AND cause.project_id=parent.project_id
               AND cause.state='handled' AND cause.updated_at=parent.ended_at))
            OR (e.kind='manual' AND e.source_key GLOB 'project-ready:*' AND p.id=parent.handoff_pending
             AND json_extract(e.payload,'$.project_ready.parent_run_id')=parent.id
             AND json_extract(e.payload,'$.project_ready.parent_attempt')=parent.attempt)
            OR (e.kind='manager.project_review' AND json_extract(e.payload,'$.project_review.parent_run_id')=parent.id
             AND json_extract(e.payload,'$.project_review.parent_attempt')=parent.attempt
             AND p.id=parent.handoff_pending AND p.schedule_id=parent.handoff_schedule
             AND p.session_id=parent.session_id AND p.project_id=parent.project_id))
		JOIN run_inputs owned ON owned.pending_id=p.id
		JOIN runs resumed ON resumed.id=owned.run_id AND resumed.role='manager' AND resumed.status='finished'
			AND resumed.scope=p.scope AND resumed.project_id=returns.project_id
			AND resumed.ended_at=p.updated_at AND resumed.ended_at>parent.ended_at
		WHERE NOT EXISTS (SELECT 1 FROM run_inputs other WHERE other.run_id=resumed.id AND other.pending_id<>p.id)
		AND NOT EXISTS (SELECT 1 FROM json_each(resumed.checkpoint,'$.unprocessed') WHERE value=p.id)
	)`
