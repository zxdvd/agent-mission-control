package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const maxMessageRunes = 8000

type Service struct {
	db      *sql.DB
	config  Config
	domain  http.Handler
	start   sync.Once
	preview sync.Mutex
	wake    chan struct{}
	done    chan struct{}
}

func New(db *sql.DB, config Config) *Service {
	return &Service{db: db, config: config, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// Start resumes saved turns in order. Restored databases stay read-only until
// the operator resumes runtime. The database lock at server startup ensures
// that only one server can own a conversation's worker.
func (s *Service) Start(ctx context.Context) <-chan struct{} {
	s.start.Do(func() {
		if s.config.Hold {
			close(s.done)
			return
		}
		go s.process(ctx)
	})
	return s.done
}

func (s *Service) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) process(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		worked, err := s.advance(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "Manager chat could not process a saved turn")
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-ticker.C:
		}
	}
}

type job struct {
	TurnID   string
	Sequence int64
	Attempt  int64
	Request  Request
	focus    *Reference
}

func (s *Service) claim(ctx context.Context) (job, error) {
	return transaction(ctx, s.db, nil, func(tx *sql.Tx) (job, error) {
		var current job
		var payload string
		// A thinking turn without this process's worker is an interrupted
		// attempt. Select it before any subsequent queued user message.
		err := tx.QueryRowContext(ctx, `SELECT id,sequence,attempt,request_json FROM manager_chat_turns
			WHERE state IN ('queued','thinking') ORDER BY sequence LIMIT 1`).
			Scan(&current.TurnID, &current.Sequence, &current.Attempt, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			return job{}, nil
		}
		if err != nil {
			return job{}, err
		}
		var stored storedRequest
		if err := json.Unmarshal([]byte(payload), &stored); err != nil {
			return job{}, err
		}
		current.Request = stored.Request
		current.Request.origin = stored.Origin
		current.Request.secureForm = stored.SecureForm
		current.Attempt++
		_, err = tx.ExecContext(ctx, `UPDATE manager_chat_turns SET state='thinking',attempt=?,updated_at=? WHERE id=?`,
			current.Attempt, now(), current.TurnID)
		return current, err
	})
}

func (s *Service) reasoningInput(ctx context.Context, current job) (ReasoningInput, error) {
	input := ReasoningInput{TurnID: current.TurnID, Message: current.Request, attempt: current.Attempt, projectDrafts: s.config.ProjectDrafts, privateReplies: s.config.PrivateReplies}
	if s.config.GlobalACP && current.Request.DetailWorkID == "" && current.Request.ConfirmTurnID == "" && (current.Request.origin == "web" || current.Request.origin == "private" || strings.HasPrefix(current.Request.RequestID, "global-work-result/")) {
		input.deferred = &deferredOffers{}
	}
	if current.Request.isOriginWorkReview() {
		if !s.config.GlobalACP {
			return input, sql.ErrNoRows
		}
		return transaction(ctx, s.db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) (ReasoningInput, error) {
			return loadWorkResult(ctx, tx, input)
		})
	}
	input, err := transaction(ctx, s.db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) (ReasoningInput, error) {
		if current.Request.isProjectFailure() {
			// The failed assignment has its own explicit references. An unrelated
			// operator turn must not supply its focus, proposal or authority.
			input.CurrentFocus = current.Request.Focus
			return input, nil
		}
		before := current.Sequence
		if current.Request.ReplyToTurn != "" {
			if err := tx.QueryRowContext(ctx, "SELECT sequence+1 FROM manager_chat_turns WHERE id=? AND sequence<?", current.Request.ReplyToTurn, current.Sequence).Scan(&before); err != nil {
				return input, err
			}
		}
		if work := current.Request.DetailWorkID; work != "" {
			input.CurrentWorkID = work
			input.CurrentFocus = &Reference{Kind: "work", ID: work}
		} else {
			focus, err := activeFocus(ctx, tx, before)
			if err != nil {
				return input, err
			}
			input.CurrentFocus, input.CurrentWorkID, input.CurrentRunID = focus.CurrentFocus, focus.CurrentWorkID, focus.CurrentRunID
		}
		if s.config.GlobalACP && current.Request.DetailWorkID == "" {
			// Only the server uses these recent links (focus, proposals and business validation).
			input.historyBefore = before
			recent, err := listTurns(ctx, tx, before, contextReferenceLimit, "", turnFields)
			slices.Reverse(recent)
			input.History = recent
			if len(recent) > 0 {
				last := recent[len(recent)-1]
				receipt := &chatReceipt{TurnID: last.ID, Reply: historyExcerpt(last.Reply, 2400), Action: last.Action, WorkID: last.WorkID, RunID: last.RunID, ProjectID: last.ProjectID, Focus: last.Focus}
				if current.Request.ReplyToTurn != "" {
					receipt.Text = historyExcerpt(last.Text, 1600)
					input.QuotedReply = receipt
				} else if last.Action != nil || last.WorkID != "" || last.ProjectID != "" {
					input.previousReceipt = receipt
				}
			}
			return input, err
		}
		history, err := loadReasoningHistory(ctx, tx, before, current.Request.Text, current.Request.DetailWorkID)
		input.History = history
		return input, err
	})
	if err != nil {
		return input, err
	}
	if s.config.ResolveFocus != nil {
		input.CurrentFocus, err = s.config.ResolveFocus(ctx, s.db, input.Message, input.CurrentFocus)
		if err != nil {
			return input, err
		}
	}
	if !retainsWorkAssignment(input.CurrentFocus, input.CurrentWorkID) {
		input.CurrentWorkID, input.CurrentRunID = "", ""
	}
	if s.config.LoadFacts != nil {
		input.Facts, err = s.config.LoadFacts(ctx, s.db, input)
	}
	return input, err
}

func (s *Service) advance(ctx context.Context) (bool, error) {
	current, err := s.claim(ctx)
	if err != nil || current.TurnID == "" {
		return false, err
	}
	if handled, err := s.preflightDomain(ctx, current); handled || err != nil {
		return true, err
	}
	global := s.config.GlobalACP && current.Request.DetailWorkID == ""
	if global && current.Attempt > 1 {
		var sent bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM manager_chat_acp_prompts WHERE turn_id=?)", current.TurnID).Scan(&sent); err != nil {
			return true, err
		}
		if sent {
			return true, s.settleUncertainACP(ctx, current)
		}
	}
	if !global && s.config.Reasoner == nil {
		return true, s.fail(ctx, current, &Failure{Code: "reasoner_unavailable", Message: "Manager reasoning is unavailable."})
	}
	reasonCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	input, err := s.reasoningInput(reasonCtx, current)
	if current.Request.isOriginWorkReview() && errors.Is(err, sql.ErrNoRows) {
		return true, s.finish(ctx, current, input, Decision{Kind: ReplyDecision, Reply: "原委托交接已失效，保留原卡现状。"})
	}
	if err != nil {
		return true, s.fail(ctx, current, publicFailure(err, "chat_context_unavailable", "Manager could not load the conversation context."))
	}
	input.ExpressionPreference = s.workReplyPreference(input.Message)
	reasoner := s.config.Reasoner
	if global {
		reasoner = nativeReasoner{db: s.db, persistent: true}
	}
	decision, err := reasoner.Decide(reasonCtx, input)
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	var dshErr *dshFailure
	if errors.As(err, &dshErr) {
		logDSHFailure(ctx, current, "decision", dshErr)
		return true, s.fail(ctx, current, dshErr.Failure)
	}
	if errors.Is(err, errACPUncertain) {
		return true, s.settleUncertainACP(ctx, current)
	}
	if reasonCtx.Err() != nil {
		return true, s.fail(ctx, current, &Failure{Code: "reasoner_timeout", Message: "Manager did not finish the response in time."})
	}
	if err != nil {
		return true, s.fail(ctx, current, publicFailure(err, "reasoner_failed", "Manager could not decide how to respond."))
	}
	if current.Request.isOriginWorkReview() && decision.Kind != ReplyDecision && (input.workResult.RetainOnly ||
		decision.Kind != UpdateWorkDecision && (current.Request.isScheduledReview() || decision.Kind != ContinueWorkDecision)) {
		return true, s.fail(ctx, current, &Failure{Code: "outside_result_scope", Message: "此操作超出原卡回执的允许范围。"})
	}
	if current.Request.DetailWorkID != "" {
		decision.cardOnlyClarification = input.ExpressionPreference != "" && decision.Kind == ClarifyDecision
		decision = workDetailDecision(current.Request, decision)
	} else if requestsArtifactWork(input) && observationOnly.MatchString(input.Message.Text) {
		current.focus = input.CurrentFocus
		if decision.Kind != DomainDecision || decision.Operation == nil ||
			(decision.Operation.Name != "create_work" && decision.Operation.Name != "get_artifact") {
			return true, s.incompleteArtifactWork(ctx, current)
		}
	}
	if decision.Kind == DomainDecision {
		current.focus = input.CurrentFocus
		return true, s.handleDomain(ctx, reasonCtx, current, input, decision)
	}
	for _, field := range []string{decision.Reply, decision.Title, decision.Outcome, decision.Instruction, decision.ModelReason} {
		if containsPrivateValue(field) {
			return true, s.finishHandoff(ctx, current, ActionReceipt{Name: "secure_settings", Form: requestSecureForm(Request{Text: field})})
		}
	}
	if err := s.finish(ctx, current, input, decision); err != nil {
		failure := publicFailure(err, "action_failed", "The conversation action could not be saved.")
		var rolledBack rolledBackWorkerDispatch
		if global && errors.As(err, &rolledBack) {
			return true, s.failRolledBackDispatch(ctx, current, failure)
		}
		return true, s.fail(ctx, current, failure)
	}
	return true, nil
}

func logDSHFailure(ctx context.Context, current job, call string, failure *dshFailure) {
	attributes := []slog.Attr{
		slog.String("turn_id", current.TurnID),
		slog.Int64("attempt", current.Attempt),
		slog.String("code", failure.Code),
		slog.String("phase", failure.phase),
		slog.String("call", call),
	}
	if failure.exitCode > 0 {
		attributes = append(attributes, slog.Int("exit_code", failure.exitCode))
	}
	if failure.signal > 0 {
		attributes = append(attributes, slog.Int("signal", failure.signal))
	}
	slog.LogAttrs(ctx, slog.LevelWarn, "Manager chat DSH request failed", attributes...)
}

func publicFailure(err error, code, message string) *Failure {
	var supplied *Failure
	if errors.As(err, &supplied) && supplied.Code != "" && supplied.Message != "" {
		return supplied
	}
	return &Failure{Code: code, Message: message}
}

const failTurnSQL = `UPDATE manager_chat_turns SET state='failed',error_code=?,error_message=?,updated_at=?
		WHERE id=? AND state='thinking' AND attempt=?`

func (s *Service) fail(ctx context.Context, current job, failure *Failure) error {
	_, err := s.db.ExecContext(ctx, failTurnSQL, failure.Code, failure.Message, now(), current.TurnID, current.Attempt)
	return err
}

type rolledBackWorkerDispatch struct{ error }

func (e rolledBackWorkerDispatch) Unwrap() error { return e.error }

func (s *Service) failRolledBackDispatch(ctx context.Context, current job, failure *Failure) error {
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, failTurnSQL, failure.Code, failure.Message, now(), current.TurnID, current.Attempt)
		if err != nil {
			return struct{}{}, err
		}
		if rows, err := result.RowsAffected(); err != nil || rows != 1 {
			return struct{}{}, err
		}
		// Publishing an early reply saves display_reply atomically, and offering
		// or claiming a draft requires that reply. Domain actions keep their own receipt.
		_, err = tx.ExecContext(ctx, `DELETE FROM manager_chat_acp_prompts WHERE turn_id=? AND EXISTS (
			SELECT 1 FROM manager_chat_turns t WHERE t.id=manager_chat_acp_prompts.turn_id
			AND json_extract(t.request_json,'$.origin') IN ('web','private') AND t.display_reply=''
			AND t.work_id='' AND t.run_id='' AND t.project_id IS NULL
			AND NOT EXISTS (SELECT 1 FROM manager_chat_domain_receipts d WHERE d.turn_id=t.id OR d.consumed_by=t.id))`, current.TurnID)
		return struct{}{}, err
	})
	return err
}

func (s *Service) finish(ctx context.Context, current job, input ReasoningInput, decision Decision) error {
	if decision.Kind == DelegateWorkDecision {
		if !s.config.GlobalACP || input.Message.DetailWorkID != "" || (input.Message.origin != "web" && input.Message.origin != "private") || s.config.ApplyAction == nil {
			return &Failure{Code: "outside_origin", Message: "此入口不接受独立派工。"}
		}
		return s.finishAssignments(ctx, current, input, decision.Assignments)
	}
	action, err := decisionAction(input, decision)
	if err != nil {
		return err
	}
	ctx = platform.WithActor(ctx, "manager-chat:"+current.TurnID)
	_, err = transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM manager_chat_turns
			WHERE id=? AND state='thinking' AND attempt=?)`, current.TurnID, current.Attempt).Scan(&valid); err != nil || !valid {
			return struct{}{}, err
		}
		state, kind, reply := "answered", decision.Kind, strings.TrimSpace(decision.Reply)
		focus := input.CurrentFocus
		var links Links
		if change := decision.ProjectDelegationChange; change != "" {
			if kind != ReplyDecision || len(decision.ResumeStageIDs) > 0 || input.Message.origin != "web" || input.Message.DetailWorkID != "" {
				return struct{}{}, errors.New("project delegation changes require a reply to the original Web grant")
			}
			refs, err := readMessageReferences(ctx, tx, input.Message.Text)
			if err != nil {
				return struct{}{}, err
			}
			var named string
			for _, ref := range refs.Found {
				if ref.Kind == "run" {
					if named != "" {
						return struct{}{}, errors.New("specify one original project delegation")
					}
					named = ref.ID
				}
			}
			if err := execution.ChangeProjectDelegation(ctx, tx, current.TurnID, change, named); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return struct{}{}, &Failure{Code: "project_delegation_unresolved", Message: "请在原 Web 会话选择持续委托的项目。项目有多项持续委托时须指明原委托。"}
				}
				return struct{}{}, err
			}
			links.Disposition = "project_delegation_" + change
			reply = localizedDomain(current, "The saved project delegation was narrowed. Previous arrangements have been withdrawn.", "已收窄原项目委托，旧版安排已撤回。")
			if change == "stop" {
				reply = localizedDomain(current, "The continuing project delegation has been withdrawn.", "原项目的持续委托已撤回。")
			}
		}
		crossEligible := input.deferred != nil && len(decision.ResumeStageIDs) > 0 && (kind == ReplyDecision || input.workResult != nil)
		if input.workResult != nil && !input.Message.isScheduledReview() && kind == ReplyDecision && (crossEligible || len(decision.RetainStageIDs) > 0) {
			currentResult, err := currentWorkReview(ctx, tx, input)
			if err != nil {
				return struct{}{}, err
			}
			crossEligible = crossEligible && currentResult
			if currentResult {
				if err := retainStages(ctx, tx, input, decision.RetainStageIDs); err != nil {
					return struct{}{}, err
				}
			}
		}
		if action {
			var err error
			if current.Request.isOriginWorkReview() {
				links, err = saveResultNext(ctx, tx, input, decision)
			} else {
				if s.config.ApplyAction == nil {
					return struct{}{}, &Failure{Code: "action_unavailable", Message: "Manager actions are unavailable."}
				}
				links, err = s.config.ApplyAction(ctx, tx, input, decision)
				if err == nil && s.config.GlobalACP && len(decision.FollowupStages) > 0 {
					err = registerResultStages(ctx, tx, input, links, decision.FollowupStages)
				}
				// Only an application error followed by a successful explicit rollback
				// proves the dispatch never committed. Commit errors retain the send guard.
				if err != nil && (kind == CreateWorkDecision || kind == ContinueWorkDecision || kind == UpdateWorkDecision) && tx.Rollback() == nil {
					return struct{}{}, rolledBackWorkerDispatch{err}
				}
			}
			if err != nil {
				return struct{}{}, err
			}
			if links.Message == "" {
				return struct{}{}, errors.New("an action must report a factual response")
			}
			reply = links.Message
			switch {
			case links.Clarify:
				if links.ProjectID != "" || links.WorkID != "" || links.RunID != "" || links.BlockingRunID != "" {
					return struct{}{}, errors.New("a clarification cannot report action links")
				}
				kind, focus = ClarifyDecision, nil
			case decision.Kind == CreateProjectDecision:
				if links.WorkID != "" || links.RunID != "" || links.BlockingRunID != "" {
					return struct{}{}, errors.New("project creation cannot report an execution")
				}
				project, err := canonicalReference(ctx, tx, Reference{Kind: "project", ID: links.ProjectID})
				if err != nil {
					return struct{}{}, err
				}
				focus = &project
			default:
				if links.WorkID == "" || links.ProjectID != "" {
					return struct{}{}, errors.New("a work action must report its saved Work")
				}
				focus = &Reference{Kind: "work", ID: links.WorkID}
				if links.RunID != "" && (links.Disposition == "" || links.Disposition == "queued") {
					state = "dispatched"
				}
			}
		}
		var focusJSON string
		if focus != nil {
			raw, err := json.Marshal(focus)
			if err != nil {
				return struct{}{}, err
			}
			focusJSON = string(raw)
		}
		var displayReply string
		if fact := input.workResult; fact != nil && fact.private && !current.Request.isScheduledReview() &&
			(kind == ReplyDecision || kind == UpdateWorkDecision && links.Disposition == "handoff_saved") {
			// Keep the completed Manager wording for staged private delivery.
			// The ordinary reply still carries the factual receipt for an update.
			err := tx.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS (
				SELECT 1 FROM manager_work_result_stages WHERE original_turn=? AND work=?) THEN ? ELSE '' END`,
				fact.originalTurn, fact.Work, strings.TrimSpace(decision.Reply)).Scan(&displayReply)
			if err != nil {
				return struct{}{}, err
			}
		}
		if decision.cardOnlyClarification {
			// Group digests include clarifications. Keep the model’s wording on the Work card.
			displayReply, reply = reply, "请在原工作详情查看 Manager 的追问。"
		}
		_, err := tx.ExecContext(ctx, `UPDATE manager_chat_turns SET state=?,reply=?,display_reply=CASE WHEN display_reply<>'' AND json_extract(request_json,'$.origin') IN ('web','private') THEN display_reply ELSE ? END,decision=?,disposition=?,
			focus_json=?,project_id=NULLIF(?,''),work_id=?,run_id=?,blocking_run_id=?,updated_at=? WHERE id=? AND state='thinking' AND attempt=?`,
			state, reply, displayReply, kind, links.Disposition, focusJSON, links.ProjectID, links.WorkID,
			links.RunID, links.BlockingRunID, now(), current.TurnID, current.Attempt)
		if err == nil && crossEligible && (kind == ReplyDecision || links.Disposition == "handoff_saved" || state == "dispatched") {
			err = resumeOfferedStages(ctx, tx, input, decision.ResumeStageIDs)
		}
		return struct{}{}, err
	})
	return err
}

func decisionAction(input ReasoningInput, decision Decision) (bool, error) {
	action := false
	switch decision.Kind {
	case ReplyDecision, ClarifyDecision:
	case HoldDecision:
		action = decision.WorkID != "" || (input.CurrentFocus != nil && input.CurrentFocus.Kind == "work") ||
			(input.CurrentFocus == nil && input.CurrentWorkID != "")
	case CreateProjectDecision, CreateWorkDecision, UpdateWorkDecision, ContinueWorkDecision:
		action = true
	default:
		return false, &Failure{Code: "invalid_decision", Message: "Manager returned an unsupported response."}
	}
	reply := strings.TrimSpace(decision.Reply)
	if (!action && reply == "") || utf8.RuneCountInString(reply) > maxMessageRunes || strings.ContainsRune(reply, 0) {
		return false, &Failure{Code: "invalid_decision", Message: "Manager did not return a usable response."}
	}
	return action, nil
}
