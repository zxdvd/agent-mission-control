package managerchat

import (
	"context"
	"database/sql"
	"errors"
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
	if turn.RunStatus != "finished" || turn.Action == nil || turn.Action.Name != "create_run" || turn.Action.Status != "completed" {
		return nil
	}
	var result managerFollowup
	var cwd, summary string
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE returns(run_id,work_id) AS (
		SELECT root.id,'' FROM manager_chat_turns origin
		JOIN dispatch_requests request ON request.request_id=origin.id
		JOIN runs root ON root.id=request.run_id AND root.id=? AND root.role='manager' AND root.project_id<>''
		JOIN run_inputs owned ON owned.run_id=root.id
		JOIN pending_events p ON p.id=owned.pending_id AND p.state='handled' AND p.updated_at=root.ended_at
		JOIN events e ON e.id=p.event_id AND e.kind='manual' AND NOT e.retired
			AND json_extract(e.payload,'$.request_id')=origin.id
		WHERE origin.id=? AND json_extract(origin.request_json,'$.origin')='web'
		AND coalesce(json_extract(origin.request_json,'$.detail_work_id'),'')=''
		AND NOT EXISTS (SELECT 1 FROM run_inputs other WHERE other.run_id=root.id AND other.pending_id<>p.id)
		UNION
		SELECT resumed.id,json_extract(e.payload,'$.work_id') FROM returns
		JOIN runs parent ON parent.id=returns.run_id
		JOIN pending_events p ON p.scope=parent.scope AND p.state='handled' AND p.created_at>=parent.created_at
		JOIN events e ON e.id=p.event_id AND e.kind='manager.delegation_result' AND NOT e.retired
			AND json_extract(e.payload,'$.parent_run_id')=parent.id
			AND json_extract(e.payload,'$.parent_attempt')=parent.attempt
		JOIN run_inputs owned ON owned.pending_id=p.id
		JOIN runs resumed ON resumed.id=owned.run_id AND resumed.role='manager' AND resumed.status='finished'
			AND resumed.ended_at=p.updated_at AND resumed.ended_at>parent.ended_at
		WHERE NOT EXISTS (SELECT 1 FROM run_inputs other WHERE other.run_id=resumed.id AND other.pending_id<>p.id)
		AND NOT EXISTS (SELECT 1 FROM json_each(resumed.checkpoint,'$.unprocessed') WHERE value=p.id)
	)
	SELECT r.id,w.id,w.title,coalesce(u.id,''),r.cwd,coalesce(u.summary,json_extract(r.checkpoint,'$.summary'))
	FROM returns JOIN runs r ON r.id=returns.run_id JOIN work_items w ON w.id=returns.work_id
	LEFT JOIN updates u ON u.id=(SELECT id FROM updates WHERE target_type='work' AND target_id=w.id
		AND run_id=r.id AND actor=r.id AND kind IN ('finding','result') AND created_at<=r.ended_at
		ORDER BY created_at DESC,id DESC LIMIT 1)
	WHERE trim(coalesce(u.summary,json_extract(r.checkpoint,'$.summary')))<>''
	ORDER BY r.ended_at DESC,r.id DESC LIMIT 1`, turn.RunID, turn.ID).
		Scan(&result.Run, &result.Work, &result.WorkTitle, &result.Update, &cwd, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	result.WorkTitle = NotificationText(result.WorkTitle)
	result.Summary = DeliveryExcerpt(summary, cwd, 240)
	turn.ManagerFollowup = &result
	return nil
}
