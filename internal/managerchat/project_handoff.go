package managerchat

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type projectHandoff struct {
	Phase        string           `json:"phase"`
	Summary      string           `json:"summary,omitempty"`
	SourceRun    string           `json:"source_run_id,omitempty"`
	Next         string           `json:"next,omitempty"`
	RecordedAt   string           `json:"recorded_at,omitempty"`
	WaitingOn    string           `json:"waiting_on,omitempty"`
	NextReviewAt string           `json:"next_review_at,omitempty"`
	Review       string           `json:"review,omitempty"`
	Condition    string           `json:"review_condition,omitempty"`
	Question     *projectQuestion `json:"question,omitempty"`
	Disposition  string           `json:"disposition,omitempty"`
}

type projectQuestion struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// A handoff is a read receipt for the confirmed grant, not a project state.
// Only inputs actually recorded for the current grant revision can supply it.
const projectHandoffInputs = `WITH grant AS (
	SELECT scope,project,revision,root_input,root_run FROM project_delegations WHERE accepted_turn=? AND active
), inputs AS (
	SELECT p.id,p.state,p.schedule_id,p.schedule_revision,e.kind,e.payload FROM grant g
	JOIN pending_events p ON p.scope=g.scope AND p.project_id=g.project AND p.role='manager'
	JOIN events e ON e.id=p.event_id AND NOT e.retired
	WHERE (p.id=g.root_input AND g.revision=1) OR json_extract(e.payload,'$.grant_revision')=g.revision
), owner_runs AS (
	SELECT r.* FROM grant g JOIN runs r ON r.scope=g.scope AND r.project_id=g.project AND r.role='manager'
	WHERE (r.id=g.root_run AND g.revision=1) OR EXISTS (
		SELECT 1 FROM run_inputs owned JOIN inputs i ON i.id=owned.pending_id WHERE owned.run_id=r.id
	)
)`

func readProjectHandoff(ctx context.Context, tx *sql.Tx, grant execution.ProjectDelegationReceipt) (*projectHandoff, error) {
	accepted := grant.AcceptedTurn
	handoff := &projectHandoff{Phase: "unverified"}
	var run, status, summary, next, disposition, cwd, ended string
	var held bool
	var queued, ready bool
	err := tx.QueryRowContext(ctx, projectHandoffInputs+`
	SELECT coalesce(r.id,''),coalesce(r.status,''),coalesce(r.needs_review OR r.manual_hold,0),coalesce(r.cwd,''),coalesce(r.ended_at,''),
		coalesce(CASE WHEN r.status='finished' AND json_valid(r.checkpoint) THEN json_extract(r.checkpoint,'$.summary') END,''),
		coalesce(CASE WHEN r.status='finished' AND json_valid(r.checkpoint) THEN json_extract(r.checkpoint,'$.next') END,''),
		coalesce(CASE WHEN r.status='finished' AND json_valid(r.checkpoint) THEN json_extract(r.checkpoint,'$.project_disposition') END,''),
		EXISTS (SELECT 1 FROM inputs WHERE state='queued'),
		EXISTS (SELECT 1 FROM inputs JOIN project_delegations g ON g.ready_input=inputs.id WHERE inputs.state='parked')
	FROM grant g LEFT JOIN owner_runs r ON r.id=(SELECT id FROM owner_runs ORDER BY created_at DESC,id DESC LIMIT 1)`, accepted).
		Scan(&run, &status, &held, &cwd, &ended, &summary, &next, &disposition, &queued, &ready)
	if err != nil {
		return nil, err
	}
	if !held && ended != "" {
		handoff.Summary = DeliveryExcerpt(summary, cwd, 280)
		if handoff.Summary != "" {
			handoff.RecordedAt = ended
			handoff.SourceRun = run
			handoff.Next = DeliveryExcerpt(next, cwd, 200)
			if handoff.Next == handoff.Summary {
				handoff.Next = ""
			}
			switch disposition {
			case "waiting":
				if DeliveryExcerpt(next, cwd, 200) != "" {
					handoff.Disposition = disposition
				}
			case "no_action":
				handoff.Disposition = disposition
			}
		}
	}
	err = tx.QueryRowContext(ctx, projectHandoffInputs+`
	SELECT s.next_due_at FROM inputs p
	JOIN schedules s ON s.id=p.schedule_id AND s.revision=p.schedule_revision AND s.state='active' AND s.next_due_at<>''
	JOIN owner_runs r ON r.handoff_schedule=s.id AND r.status='finished' AND NOT r.needs_review AND NOT r.manual_hold
	WHERE p.state='parked' AND p.kind='manual' ORDER BY s.next_due_at,s.id LIMIT 1`, accepted).Scan(&handoff.NextReviewAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	due, purpose, condition, err := execution.NextProjectReview(ctx, tx, accepted)
	if err != nil {
		return nil, err
	}
	if due != "" && (handoff.NextReviewAt == "" || due < handoff.NextReviewAt) {
		handoff.NextReviewAt = due
		handoff.Review = DeliveryExcerpt(purpose, cwd, 160)
		handoff.Condition = DeliveryExcerpt(condition, cwd, 200)
	}
	worker, merge, err := execution.ProjectOwnerWaits(ctx, tx, grant)
	if err != nil {
		return nil, err
	}
	switch {
	case handoff.NextReviewAt != "":
		handoff.WaitingOn = "review"
	case worker:
		handoff.WaitingOn = "worker"
	case merge:
		handoff.WaitingOn = "merge"
	case ready:
		handoff.WaitingOn = "wake"
	case handoff.Disposition == "waiting":
		handoff.WaitingOn = "condition"
		handoff.Condition = DeliveryExcerpt(next, cwd, 200)
	}
	switch {
	case !held && (status == "starting" || status == "running"):
		handoff.Phase = "running"
	case !held && (status == "queued" || queued):
		handoff.Phase = "queued"
	case handoff.Summary != "" && handoff.WaitingOn != "":
		handoff.Phase = "waiting"
	case handoff.Summary != "":
		handoff.Phase = "recorded"
	}
	var question projectQuestion
	err = tx.QueryRowContext(ctx, projectHandoffInputs+`
	SELECT a.id,a.question FROM owner_runs r JOIN attentions a ON a.opened_by_run=r.id AND a.state='open'
	ORDER BY a.created_at DESC,a.id DESC LIMIT 1`, accepted).Scan(&question.ID, &question.Text)
	if err == nil {
		question.Text = DeliveryExcerpt(question.Text, cwd, 180)
		handoff.Question = &question
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return handoff, nil
}

// ReadDeskProjectOwners reuses the original receipt but only returns the
// operational facts needed on the operator's desk. Results and questions have
// their own original links on that page.
func ReadDeskProjectOwners(r *http.Request, tx *sql.Tx, limit int) ([]platform.DeskProjectOwner, error) {
	ctx := r.Context()
	if r.Header.Get(execution.Header) != "" || platform.Actor(ctx) != "" {
		return nil, nil
	}
	type owner struct {
		grant execution.ProjectDelegationReceipt
		title string
	}
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN count(*)=1 THEN min(g.accepted_turn) ELSE '' END,g.project,min(g.revision),m.title
		FROM project_delegations g
		JOIN missions m ON m.id=g.project AND m.kind='project' AND m.status IN ('open','active')
		JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=g.acp_session
		JOIN manager_chat_turns origin ON origin.id=g.original_turn AND json_extract(origin.request_json,'$.origin')='web'
		WHERE g.active GROUP BY g.project
		ORDER BY max(origin.sequence) DESC,g.project LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owners []owner
	for rows.Next() {
		var o owner
		if err := rows.Scan(&o.grant.AcceptedTurn, &o.grant.Project, &o.grant.Revision, &o.title); err != nil {
			return nil, err
		}
		o.grant.Active = true
		owners = append(owners, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var result []platform.DeskProjectOwner
	for _, o := range owners {
		if o.grant.AcceptedTurn == "" {
			result = append(result, platform.DeskProjectOwner{ProjectID: o.grant.Project, ProjectTitle: o.title, Phase: "multiple"})
			continue
		}
		handoff, err := readProjectHandoff(ctx, tx, o.grant)
		if err != nil {
			return nil, err
		}
		phase := handoff.Phase
		if phase == "recorded" && handoff.Disposition == "no_action" {
			phase = "no_action"
		}
		condition := handoff.Condition
		if handoff.WaitingOn == "review" && condition == "" {
			condition = handoff.Review
		}
		result = append(result, platform.DeskProjectOwner{ProjectID: o.grant.Project, ProjectTitle: o.title,
			Phase: phase, WaitingOn: handoff.WaitingOn, NextReviewAt: handoff.NextReviewAt, Condition: condition})
	}
	return result, nil
}
