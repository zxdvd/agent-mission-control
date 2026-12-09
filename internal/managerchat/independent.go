package managerchat

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

//go:embed independent.sql
var independentSQL string

// IndependentWorkMigration links the committed per-item receipts to the existing result inbox.
var IndependentWorkMigration = independentSQL + settledResultGuards

// Each item can select the existing Worker contract, never an arbitrary domain operation.
type workerAssignment struct {
	ReturnToManager     bool          `json:"return_to_manager,omitempty"`
	Kind                DecisionKind  `json:"kind"`
	WorkID              string        `json:"work_id,omitempty"`
	Title               string        `json:"title,omitempty"`
	Lookup              string        `json:"lookup,omitempty"`
	Reason              string        `json:"reason,omitempty"`
	Outcome             string        `json:"outcome,omitempty"`
	Instruction         string        `json:"instruction,omitempty"`
	ModelPreset         string        `json:"model_preset,omitempty"`
	ModelRole           string        `json:"model_role,omitempty"`
	Model               string        `json:"model,omitempty"`
	ModelEffort         string        `json:"model_effort,omitempty"`
	ChangeModel         bool          `json:"change_model,omitempty"`
	Resume              bool          `json:"resume,omitempty"`
	RequirePriorSession bool          `json:"require_prior_session,omitempty"`
	FollowupStages      []workerStage `json:"followup_stages,omitempty"`
}

type assignmentReceipt struct {
	ReturnToManager bool   `json:"return_to_manager,omitempty"`
	SettledSummary  string `json:"settled_summary,omitempty"`
	Label           string `json:"label"`
	Work            string `json:"work_id,omitempty"`
	Run             string `json:"run_id,omitempty"`
	BlockingRun     string `json:"blocking_run_id,omitempty"`
	Disposition     string `json:"disposition"`
	Message         string `json:"message"`
}

type assignmentMatch struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

func validLookup(query string) bool {
	return strings.TrimSpace(query) != "" && len(query) <= 512 && !containsPrivateValue(query)
}

func checkAssignmentOrigin(ctx context.Context, tx *sql.Tx, in ReasoningInput) error {
	return (workResult{originalTurn: in.TurnID, private: in.Message.origin == "private"}).checkOrigin(ctx, tx, in.privateReplies)
}

func workLookupProject(in ReasoningInput) string {
	project := in.Message.ProjectID
	if project == "" && in.CurrentFocus != nil && in.CurrentFocus.Kind == "project" {
		project = in.CurrentFocus.ID
	}
	return project
}

// Return only card identity and status in the selected project, using the Work list search terms.
func lookupAssignments(ctx context.Context, tx *sql.Tx, in ReasoningInput, term string) ([]assignmentMatch, error) {
	project := workLookupProject(in)
	match := "instr(lower(" + platform.WorkSearchTextSQL + "),lower(?))>0"
	args := []any{project, project}
	if ref := platform.WorkIdentifierQuery(term); ref != "" {
		match = "(w.id=? COLLATE NOCASE OR " + platform.WorkIdentifierMatchSQL("?") + ")"
		args = append(args, strings.TrimSpace(term), ref)
	} else {
		args = append(args, strings.TrimSpace(term))
	}
	rows, err := tx.QueryContext(ctx, "SELECT w.id,w.title,w.status FROM work_items w WHERE (?='' OR w.mission_id=?) AND "+match+" ORDER BY w.updated_at DESC,w.id LIMIT 30", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []assignmentMatch{}
	for rows.Next() {
		var x assignmentMatch
		if err := rows.Scan(&x.ID, &x.Title, &x.Status); err != nil {
			return nil, err
		}
		x.Title = NotificationText(x.Title)
		found = append(found, x)
	}
	return found, rows.Err()
}

func (s *Service) finishAssignments(ctx context.Context, current job, in ReasoningInput, items []workerAssignment) error {
	ctx = platform.WithActor(ctx, "manager-chat:"+in.TurnID)
	if in.Message.ProjectID == "" && in.CurrentFocus != nil && in.CurrentFocus.Kind == "project" {
		in.Message.ProjectID = in.CurrentFocus.ID
	}
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (_ struct{}, applyErr error) {
		// A proven local rollback can use the normal interactive retry guard.
		// Commit failures happen outside this callback and remain uncertain.
		defer func() {
			if applyErr != nil && tx.Rollback() == nil {
				applyErr = rolledBackWorkerDispatch{applyErr}
			}
		}()
		if err := requireThinking(ctx, tx, current); err != nil {
			return struct{}{}, err
		}
		if err := checkAssignmentOrigin(ctx, tx, in); err != nil {
			return struct{}{}, err
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM manager_chat_acp_prompts p JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=p.session_id WHERE p.turn_id=?)`, in.TurnID).Scan(&bound); err != nil {
			return struct{}{}, err
		}
		if !bound {
			return struct{}{}, errors.New("origin session changed")
		}
		receipt := ActionReceipt{Name: string(DelegateWorkDecision), Status: "completed"}
		state := "answered"
		var admitted int
		var privateLines []string
		for i, item := range items {
			in.workerInput = fmt.Sprintf("%s/%d", in.TurnID, i+1)
			saved, err := s.recordAssignment(ctx, tx, in, item)
			if err != nil {
				return struct{}{}, err
			}
			receipt.Assignments = append(receipt.Assignments, saved)
			if saved.Run != "" {
				admitted++
			}
			if in.Message.origin == "private" {
				privateLines = append(privateLines, saved.Label+" — "+saved.Message)
			}
		}
		reply := "本轮没有安排 Worker。"
		if admitted > 0 {
			state = "dispatched"
			reply = fmt.Sprintf("本轮已安排 %d 项 Worker 执行。", admitted)
			if notAdmitted := len(items) - admitted; notAdmitted > 0 {
				reply = fmt.Sprintf("本轮已安排 %d 项 Worker 执行，%d 项未新派。", admitted, notAdmitted)
			}
		}
		if len(privateLines) > 0 {
			reply = strings.Join(privateLines, "\n")
		}
		if state != "dispatched" && len(items) > 0 {
			receipt.Status = "rejected"
		}
		raw, err := json.Marshal(receipt)
		if err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO manager_chat_domain_receipts(turn_id,state,action_json) VALUES(?,'finished',?)", in.TurnID, string(raw)); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE manager_chat_turns SET state=?,decision=?,reply=?,updated_at=? WHERE id=?", state, DelegateWorkDecision, reply, now(), in.TurnID)
		return struct{}{}, err
	})
	return err
}

func (s *Service) recordAssignment(ctx context.Context, tx *sql.Tx, in ReasoningInput, a workerAssignment) (assignmentReceipt, error) {
	label := strings.TrimSpace(a.Title)
	if label == "" || label == a.WorkID {
		label = "工作项"
	}
	out := assignmentReceipt{Label: NotificationText(label), Disposition: "not_started"}
	if a.Kind == "skip" && validResultInstruction(a.Reason) {
		out.Message = "Manager 未派工，判断依据：" + a.Reason
		return out, nil
	}
	validTarget := a.Kind == CreateWorkDecision && a.Title != "" && a.WorkID == "" || a.Kind == ContinueWorkDecision && a.WorkID != ""
	if !validTarget || !validResultInstruction(a.Instruction) || containsPrivateValue(a.Title) || containsPrivateValue(a.Outcome) {
		out.Message = "未派工，缺少有效的原卡、目标或执行范围。"
		return out, nil
	}
	for _, stage := range a.FollowupStages {
		if !validResultInstruction(stage.Instruction) {
			out.Message = "未派工，后续阶段范围无效。"
			return out, nil
		}
	}
	if a.Kind == CreateWorkDecision {
		in.Message.Independent = true // An independent target does not inherit a previous artifact link.
		term := a.Lookup
		if term == "" {
			term = a.Title
		}
		if !validLookup(term) {
			out.Message = "未派工，无法核对目标。"
			return out, nil
		}
		matches, err := lookupAssignments(ctx, tx, in, term)
		// A caller's search alias cannot hide an existing card with the proposed title.
		if err == nil && len(matches) == 0 && !strings.EqualFold(strings.TrimSpace(term), strings.TrimSpace(a.Title)) {
			matches, err = lookupAssignments(ctx, tx, in, a.Title)
		}
		if err != nil {
			return out, err
		}
		if len(matches) > 0 {
			out.Message = "未派工，已有匹配卡片，请核对原卡。"
			if len(matches) == 1 {
				out.Work, out.Label = matches[0].ID, matches[0].Title
			}
			return out, nil
		}
	}
	decision := Decision{Kind: a.Kind, WorkID: a.WorkID, Title: a.Title, Outcome: a.Outcome, Instruction: a.Instruction,
		ModelPreset: a.ModelPreset, ModelRole: a.ModelRole, Model: a.Model, ModelEffort: a.ModelEffort,
		ChangeModel: a.ChangeModel, Resume: a.Resume, RequirePriorSession: a.RequirePriorSession,
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT worker_assignment"); err != nil {
		return out, err
	}
	links, err := s.config.ApplyAction(ctx, tx, in, decision)
	if links.WorkTitle != "" {
		out.Label = NotificationText(links.WorkTitle)
	}
	if err == nil && len(a.FollowupStages) > 0 {
		err = registerResultStages(ctx, tx, in, links, a.FollowupStages)
	}
	if err != nil {
		var failure *Failure
		if !errors.As(err, &failure) {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO worker_assignment"); err != nil {
			return out, err
		}
		out.Message = "未派工。" + failure.Message
	} else {
		// Bind the requested factual return to the admitted Web item in its original transaction.
		out.ReturnToManager = a.ReturnToManager && in.Message.origin == "web" && links.RunID != "" &&
			(links.Disposition == "queued" || links.Disposition == "waiting_previous_attempt")
		out.Work, out.Run, out.BlockingRun, out.Message = links.WorkID, links.RunID, links.BlockingRunID, links.Message
		if links.Disposition != "" {
			out.Disposition = links.Disposition
		}
	}
	_, err = tx.ExecContext(ctx, "RELEASE worker_assignment")
	return out, err
}
