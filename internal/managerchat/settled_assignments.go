package managerchat

import (
	"context"
	"database/sql"
)

// Read only. The admission receipt still names the originally queued Run. The
// checkpoint belongs to the attempt that actually settled its fixed input.
type settledAssignment struct {
	acceptedRun string
	Work        string `json:"work_id"`
	Run         string `json:"run_id"`
	Attempt     int    `json:"attempt"`
	Summary     string `json:"summary"`
	Followup    string `json:"work_followup,omitempty"`
}

func readSettledAssignments(ctx context.Context, tx *sql.Tx, originalTurn, excludeWork string) ([]settledAssignment, error) {
	// finishRun stamps the handled input and the finished Run together. A
	// previously unprocessed input can subsequently settle in another Run.
	rows, err := tx.QueryContext(ctx, `SELECT d.run_id,d.work_id,r.id,r.attempt,r.cwd,
         json_extract(r.checkpoint,'$.summary'),coalesce(json_extract(r.checkpoint,'$.work_followup'),'')
     FROM manager_chat_user_dispatches d
     JOIN manager_chat_turns t ON t.id=d.original_turn AND t.decision='delegate_work'
     JOIN events src ON src.source_key=d.source_key AND src.kind IN ('manager_chat.work','manager_chat.revision') AND NOT src.retired
     JOIN pending_events p ON p.event_id=src.id AND p.state='handled' AND p.target_kind='work'
        AND p.target=d.work_id AND p.scope='work:'||d.work_id
     JOIN run_inputs owned ON owned.pending_id=p.id
     JOIN runs r ON r.id=owned.run_id AND r.role='worker' AND r.target_kind='work' AND r.target=d.work_id AND r.scope=p.scope
        AND r.status='finished' AND r.ended_at<>'' AND r.ended_at=p.updated_at
     JOIN run_contexts attempt ON attempt.hash=r.context_hash AND attempt.run_id=r.id AND attempt.attempt=r.attempt
     WHERE d.original_turn=? AND d.work_id<>? AND json_valid(r.checkpoint)
       AND trim(json_extract(r.checkpoint,'$.summary'))<>''
       AND NOT EXISTS(SELECT 1 FROM json_each(r.checkpoint,'$.unprocessed') WHERE value=p.id)
     ORDER BY r.ended_at,r.id`, originalTurn, excludeWork)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []settledAssignment
	for rows.Next() {
		var item settledAssignment
		var cwd, summary string
		if err := rows.Scan(&item.acceptedRun, &item.Work, &item.Run, &item.Attempt, &cwd, &summary, &item.Followup); err != nil {
			return nil, err
		}
		item.Summary = DeliveryExcerpt(summary, cwd, 240)
		results = append(results, item)
	}
	return results, rows.Err()
}

// Enrich only the Web read response. The persisted admission receipt is also
// used by other channels and is never rewritten on Worker completion.
func attachSettledSummaries(ctx context.Context, tx *sql.Tx, turn *Turn) error {
	if err := attachManagerFollowup(ctx, tx, turn); err != nil {
		return err
	}
	if (turn.State == "dispatched" || turn.Disposition == "waiting_previous_attempt") && (turn.Decision == ContinueWorkDecision || turn.Decision == CreateWorkDecision || turn.Decision == DelegateWorkDecision) {
		if err := attachDeferredResults(ctx, tx, turn); err != nil {
			return err
		}
	}
	if turn.Decision != DelegateWorkDecision || turn.Action == nil {
		return nil
	}
	settled, err := readSettledAssignments(ctx, tx, turn.ID, "")
	if err != nil {
		return err
	}
	byRun := make(map[string]string, len(settled))
	for _, item := range settled {
		byRun[item.acceptedRun] = item.Summary
	}
	for i := range turn.Action.Assignments {
		a := &turn.Action.Assignments[i]
		a.SettledSummary = byRun[a.Run]
	}
	return nil
}
