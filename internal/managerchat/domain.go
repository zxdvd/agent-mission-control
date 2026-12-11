package managerchat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// UseDomainHandler connects the shared PMC routes before Start. The handler
// receives only internally constructed requests from the operation catalog.
func (s *Service) UseDomainHandler(handler http.Handler) { s.domain = handler }

func (s *Service) preflightDomain(ctx context.Context, current job) (bool, error) {
	if current.Attempt > 1 {
		action, err := s.interruptedDomain(ctx, current)
		if err != nil {
			return true, err
		}
		if action != nil {
			return true, s.finishDomain(ctx, current, *action, unknownDomainReply(current, *action), nil, "")
		}
	}
	if form := current.Request.secureForm; form != "" {
		return true, s.finishHandoff(ctx, current, ActionReceipt{Name: "secure_settings", Form: form})
	}
	if current.Request.DetailWorkID != "" {
		return false, nil
	}
	confirmation, dismiss := current.Request.ConfirmTurnID, false
	if confirmation == "" {
		var isAnswer bool
		dismiss, isAnswer = confirmationAnswer(current.Request.Text)
		if !isAnswer {
			return false, nil
		}
		if current.Request.ReplyToTurn != "" {
			// Ordinary clarifications can also be answered with "yes". They must
			// never consume a pending operation from a newer conversation turn.
			var hasOperation bool
			if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM manager_chat_domain_receipts WHERE turn_id=? AND state='pending')", current.Request.ReplyToTurn).Scan(&hasOperation); err != nil {
				return true, err
			}
			if !hasOperation {
				return false, nil
			}
			confirmation = current.Request.ReplyToTurn
		} else {
			err := s.db.QueryRowContext(ctx, `SELECT t.id FROM manager_chat_turns t
			JOIN manager_chat_domain_receipts d ON d.turn_id=t.id AND d.state='pending' AND d.consumed_by IS NULL
			WHERE t.sequence=(SELECT MAX(sequence) FROM manager_chat_turns WHERE sequence<? AND `+detailWorkSQL+`='')`, current.Sequence).Scan(&confirmation)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return true, err
			}
		}
	}
	pending, err := readPendingDomain(ctx, s.db, current, confirmation)
	if errors.Is(err, sql.ErrNoRows) {
		return true, s.rejectDomain(ctx, current, ActionReceipt{Name: "confirm_action"},
			"This operation is no longer awaiting confirmation.", "这项操作已不再等待确认。", "")
	}
	if err != nil {
		return true, err
	}
	if pending.Call.Name == projectChangeAction {
		if current.Request.origin != "web" || current.Request.ConfirmTurnID != confirmation {
			return true, s.rejectDomain(ctx, current, pending.Action, "Use the confirmation on the original Web receipt.", "请使用原 Web 回执上的确认操作。", "")
		}
		var change projectChange
		if err := json.Unmarshal(pending.Call.Body, &change); err != nil {
			return true, err
		}
		return true, s.confirmProjectChange(ctx, current, change, confirmation)
	}
	if dismiss {
		return true, s.rejectDomain(ctx, current, pending.Action, "Cancelled the proposed operation.", "已取消这项待确认操作。", confirmation)
	}
	versions, err := operationVersions(ctx, s.db, pending.Action.Refs)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return true, err
	}
	if err != nil || !sameDomainVersions(pending.Versions, versions) {
		return true, s.rejectDomain(ctx, current, pending.Action,
			"The target changed since the confirmation prompt. Check its current state and request the operation again.",
			"确认提示发出后，目标记录已变化。请查看当前状态，再提出操作请求。", confirmation)
	}
	if isOngoingProjectProposal(pending.Call) {
		if current.Request.origin != "web" || current.Request.ConfirmTurnID != confirmation {
			return true, s.rejectDomain(ctx, current, pending.Action, "Use the confirmation on the original Web proposal.", "请在原 Web 委托上确认持续授权。", "")
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(pending.Call.Body, &fields); err != nil {
			return true, err
		}
		fields["request_id"], _ = json.Marshal(current.TurnID)
		pending.Call.Body, _ = json.Marshal(fields)
	}
	operation, route, body, err := managerops.Prepare(pending.Call)
	if err != nil || !operation.Confirm && !domainNeedsConfirmation(operation, pending.Call) {
		return true, s.rejectDomain(ctx, current, pending.Action,
			"The proposed operation is no longer available. Request it again to see the current options.",
			"这项待确认操作已不可用。请重新提出请求以查看当前选项。", confirmation)
	}
	pending.Action.ConfirmationPending = false
	return true, s.executeDomain(ctx, current, operation, route, body, pending.Action, confirmation, nil)
}

func sameDomainVersions(left, right []domainVersion) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i].Ref.Kind != right[i].Ref.Kind || left[i].Ref.ID != right[i].Ref.ID || left[i].Value != right[i].Value {
			return false
		}
	}
	return true
}

func confirmationAnswer(text string) (dismiss, recognized bool) {
	text = strings.Trim(strings.ToLower(text), " \t\r\n.!。！")
	switch text {
	case "确认", "确认执行", "是的，确认", "继续执行", "confirm", "yes", "yes, proceed", "proceed", "go ahead":
		return false, true
	case "取消", "取消操作", "不要执行", "不执行", "cancel", "no", "never mind", "don't proceed":
		return true, true
	default:
		return false, false
	}
}

func (s *Service) handleDomain(ctx, reasonCtx context.Context, current job, input ReasoningInput, decision Decision) error {
	if decision.Operation == nil {
		return s.rejectDomain(ctx, current, ActionReceipt{Name: "operation"},
			"I need a specific workspace operation and its target.", "请说明要在工作区执行的操作和目标。", "")
	}
	call := *decision.Operation
	if strings.HasPrefix(call.Name, "ui.") {
		return s.handleBrowserAction(ctx, current, call)
	}
	operation, ok := managerops.Lookup(call.Name)
	if !ok {
		return s.rejectDomain(ctx, current, ActionReceipt{Name: "operation"},
			"I could not match that to a supported PMC operation.", "未找到对应的 PMC 操作。", "")
	}
	action := ActionReceipt{Name: operation.Name, Label: operation.Description, Form: operation.SecureForm}
	private := privateDomainCall(call)
	if operation.BrowserOnly || operation.SecureForm != "" && private {
		return s.finishHandoff(ctx, current, action)
	}
	if private {
		return s.finishHandoff(ctx, current, ActionReceipt{Name: "secure_settings", Form: "api-token"})
	}
	if s.domain == nil {
		return s.rejectDomain(ctx, current, action, "Workspace actions are currently unavailable.", "工作区操作暂不可用。", "")
	}
	resolved, refs, err := resolveOperation(reasonCtx, s.db, operation, call, input)
	action.Refs = refs
	var missing *missingDomainReference
	if errors.As(err, &missing) {
		return s.rejectMissingDomain(ctx, current, action, missing)
	}
	if err != nil {
		return s.rejectDomain(ctx, current, action, "I could not verify the workspace target or arguments.", "无法核对工作区目标或参数。", "")
	}
	if operation.Body != nil {
		resolved.Body, err = s.completeDomainBody(reasonCtx, current, operation, resolved.Body)
		if err != nil {
			return s.rejectDomain(ctx, current, action, "I could not prepare the workspace arguments.", "无法核对操作所需参数。", "")
		}
	}
	operation, route, body, err := managerops.Prepare(resolved)
	if errors.Is(err, managerops.ErrSecureForm) {
		return s.finishHandoff(ctx, current, action)
	}
	if err != nil {
		return s.rejectDomain(ctx, current, action, "I need valid arguments for this operation. "+err.Error(), "这项操作缺少有效参数。 "+err.Error(), "")
	}
	if operation.Name == "create_schedule" {
		var schedule struct {
			ReviewBy string `json:"review_by"`
			Target   string `json:"target"`
		}
		if json.Unmarshal(body, &schedule) == nil && schedule.ReviewBy != "" {
			allowed, err := s.explicitReviewWork(reasonCtx, current.Request, current.TurnID, schedule.Target)
			if err != nil {
				return err
			}
			if !allowed {
				return s.rejectDomain(ctx, current, action, "Specify the Work in the originating global conversation.", "请在原全局对话中指明要复查的 Work。", "")
			}
		}
	}
	if operation.Name == "create_work" && requestsArtifactWork(input) {
		err := s.finish(ctx, current, input, Decision{Kind: CreateWorkDecision, artifactWorkDraft: body})
		if err != nil {
			return s.fail(ctx, current, publicFailure(err, "artifact_work_not_saved", "工作、交付关联和下一步未能一起保存；本次写入已回滚。"))
		}
		return nil
	}
	if operation.Name == "create_mission" {
		var project struct{ Kind, Title string }
		if json.Unmarshal(body, &project) == nil && project.Kind == "project" {
			err := s.finish(ctx, current, input, Decision{Kind: CreateProjectDecision, Title: project.Title, projectDraft: body})
			if err != nil {
				return s.fail(ctx, current, publicFailure(err, "action_failed", "The project record could not be saved."))
			}
			return nil
		}
	}
	if isOngoingProjectProposal(resolved) {
		var run execution.Dispatch
		if err := json.Unmarshal(resolved.Body, &run); err != nil {
			return err
		}
		if current.Request.origin != "web" || current.Request.DetailWorkID != "" || !s.config.GlobalACP {
			return s.rejectDomain(ctx, current, action, "Continuing project delegations require their original Web conversation.", "持续项目委托须来自原 Web 对话。", "")
		}
		if run.ProjectID == "" || (current.Request.ProjectID != "" && current.Request.ProjectID != run.ProjectID) ||
			(run.TargetKind != "manager" && !(run.TargetKind == "" && run.Role == "manager")) || run.SessionID != "" {
			return s.rejectDomain(ctx, current, action, "Specify the project for this continuing Manager assignment.", "请指明这项持续委托所属的项目，并与已选项目保持一致。", "")
		}
		if run.ReviewUntil != "" {
			action.ProjectReviewPolicy = execution.ProjectPurposeReviewPolicy
		}
	}
	if operation.Confirm || domainNeedsConfirmation(operation, resolved) {
		withdrawMergeFollowup := ""
		if operation.Name == "cancel_schedule" {
			schedule, err := execution.GetScheduleView(reasonCtx, s.db, resolved.Path["id"])
			if err != nil {
				return s.rejectDomain(ctx, current, action, "I could not verify the current schedule.", "无法核对安排的当前状态。", "")
			}
			if change := mergeWaitChange(schedule.TimingKind); change != "" {
				var control struct {
					Revision *int `json:"revision"`
				}
				if len(body) > 0 {
					if err := json.Unmarshal(body, &control); err != nil {
						return s.rejectDomain(ctx, current, action, "I need a valid schedule revision.", "这项操作需要有效的安排版本。", "")
					}
				}
				if control.Revision != nil && *control.Revision != schedule.Revision {
					return s.rejectDomain(ctx, current, action, "The schedule changed. Check the latest receipt first.", "安排已变更，请先查看最新回执。", "")
				}
				if schedule.MergeWaitOutcome != nil {
					return s.rejectDomain(ctx, current, action, "The change was already merged at registration. No check was dispatched.", "登记时已合入，未派工。", "")
				}
				control.Revision = &schedule.Revision
				resolved.Body, _ = json.Marshal(control)
				switch schedule.MergeFollowupState {
				case "queued", "parked", "claimed":
					withdrawMergeFollowup = change
				}
			}
		}
		versions, err := operationVersions(reasonCtx, s.db, refs)
		if err != nil {
			return s.rejectDomain(ctx, current, action, "The target changed before I could prepare confirmation.", "目标记录在确认前已变化。", "")
		}
		action.Status, action.ConfirmationPending = "confirmation_required", true
		pending := pendingDomainAction{Action: action, Call: resolved, Versions: versions}
		return s.finishDomain(ctx, current, action, previewDomainReply(current, action, resolved, withdrawMergeFollowup), &pending, "")
	}
	return s.executeDomain(ctx, current, operation, route, body, action, "", &domainSummaryInput{Reasoning: input, Call: resolved, GroupProposal: decision.GroupProposal})
}

func (s *Service) handleBrowserAction(ctx context.Context, current job, call managerops.Input) error {
	action := ActionReceipt{Name: "browser_action"}
	if privateDomainCall(call) {
		return s.rejectDomain(ctx, current, action, "I could not prepare that browser action.", "无法准备这项浏览器操作。", "")
	}
	ui, err := prepareBrowserAction(ctx, s.db, call)
	var missing *missingDomainReference
	if errors.As(err, &missing) {
		return s.rejectMissingDomain(ctx, current, action, missing)
	}
	if err != nil {
		return s.rejectDomain(ctx, current, action, "I could not prepare that browser action.", "无法准备这项浏览器操作。", "")
	}
	if ui.Kind == "secure_form" {
		return s.finishHandoff(ctx, current, ActionReceipt{Name: call.Name, Form: ui.Form})
	}
	action.Name, action.Status, action.UI = call.Name, "handoff", &ui
	return s.finishDomain(ctx, current, action,
		localizedDomain(current, "The requested browser action is ready.", "已准备好所请求的浏览器操作。"), nil, "")
}

func (s *Service) completeDomainBody(ctx context.Context, current job, operation managerops.Operation, body json.RawMessage) (json.RawMessage, error) {
	if operation.Name == "batch_create_runs" {
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, err
		}
		for i, item := range items {
			if item == nil {
				return nil, managerops.ErrInvalidInput
			}
			item["request_id"], _ = json.Marshal(current.TurnID + ":" + strconv.Itoa(i+1))
		}
		return json.Marshal(items)
	}
	if len(body) == 0 || operation.Body.Type != "object" {
		return body, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	if _, ok := operation.Body.Fields["request_id"]; ok {
		fields["request_id"], _ = json.Marshal(current.TurnID)
	}
	switch operation.Name {
	case "reconcile_run":
		// The confirmation text explicitly asks the operator to verify exit.
		fields["confirmed_inactive"] = json.RawMessage("true")
	case "update_runtime_concurrency", "update_model_settings":
		response := s.callDomain(ctx, http.MethodGet, "/api/v1"+operation.Route, nil)
		if response.code != http.StatusOK || response.truncated {
			return nil, errors.New("could not load current workspace settings")
		}
		var saved map[string]json.RawMessage
		if err := json.Unmarshal(response.body.Bytes(), &saved); err != nil {
			return nil, err
		}
		if _, explicit := fields["revision"]; !explicit {
			if fields["roles"] != nil {
				return nil, errors.New("replacing model purposes requires the revision of the list being edited")
			}
			fields["revision"] = saved["revision"]
		}
		if operation.Name == "update_runtime_concurrency" {
			for _, key := range []string{"work", "urgent"} {
				if _, exists := fields[key]; !exists {
					fields[key] = saved[key]
				}
			}
		} else if defaults, ok := fields["defaults"]; ok {
			fields["defaults"] = mergeDomainDefaults(saved["defaults"], defaults)
		}
	}
	return json.Marshal(fields)
}

func mergeDomainDefaults(current, changes json.RawMessage) json.RawMessage {
	var before, after map[string]json.RawMessage
	if json.Unmarshal(current, &before) != nil || json.Unmarshal(changes, &after) != nil || after == nil {
		return changes
	}
	if len(after) == 0 {
		return changes
	}
	if before == nil {
		before = map[string]json.RawMessage{}
	}
	for key, value := range after {
		before[key] = value
	}
	merged, _ := json.Marshal(before)
	return merged
}

func isOngoingProjectProposal(call managerops.Input) bool {
	if call.Name == "create_run" {
		var d execution.Dispatch
		return json.Unmarshal(call.Body, &d) == nil && d.OngoingProject
	}
	return false
}
func domainNeedsConfirmation(operation managerops.Operation, call managerops.Input) bool {
	if isOngoingProjectProposal(call) {
		return true
	}
	if operation.Name != "batch_update_artifacts" {
		return false
	}
	var items []struct {
		ManagementMode string `json:"management_mode"`
	}
	if json.Unmarshal(call.Body, &items) != nil {
		var body struct{ Items json.RawMessage }
		if json.Unmarshal(call.Body, &body) != nil || json.Unmarshal(body.Items, &items) != nil {
			return false
		}
	}
	for _, item := range items {
		if item.ManagementMode == "managed" {
			return true
		}
	}
	return false
}

type domainSummaryInput struct {
	GroupProposal *workGroupProposal
	Reasoning     ReasoningInput
	Call          managerops.Input
}

func (s *Service) executeDomain(ctx context.Context, current job, operation managerops.Operation, route string, body []byte, action ActionReceipt, preview string, summary *domainSummaryInput) error {
	workCtx, cancel := context.WithTimeout(platform.WithActor(ctx, "manager-chat:"+current.TurnID), 40*time.Second)
	defer cancel()
	if s.domain == nil {
		return s.rejectDomain(ctx, current, action, "Workspace actions are currently unavailable.", "工作区操作暂不可用。", "")
	}
	// The settings API receives a whole saved draft. Only first-party saved
	// configuration can supply destinations to the SCM probe.
	if operation.UsesSCMDraft {
		settings := s.callDomain(workCtx, http.MethodGet, "/api/v1/settings/scm", nil)
		if settings.code != http.StatusOK || settings.truncated {
			return s.rejectDomain(ctx, current, action, "I could not load the saved SCM configuration.", "无法读取已保存的 SCM 配置。", "")
		}
		var err error
		body, err = managerops.WithSCMDraft(body, settings.body.Bytes())
		if errors.Is(err, managerops.ErrSecureForm) {
			return s.finishHandoff(ctx, current, action)
		}
		if err != nil {
			return s.rejectDomain(ctx, current, action, "I could not prepare the saved SCM configuration.", "无法核对已保存的 SCM 配置。", "")
		}
	}
	mutating := operation.Method != http.MethodGet
	if mutating {
		if err := s.reserveDomain(ctx, current, action, preview); err != nil {
			return err
		}
	}
	response := s.callDomain(workCtx, operation.Method, route, body)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if response.code >= 300 {
		if mutating && (response.code >= 500 || response.code < 400) {
			action.Status = "unknown"
			return s.finishDomain(ctx, current, action, unknownDomainReply(current, action), nil, "")
		}
		code, message := domainHTTPError(operation, response.body.Bytes())
		if code == "app_secret_required" && operation.SecureForm != "" {
			return s.finishHandoff(ctx, current, action)
		}
		if message != "" {
			return s.rejectDomain(ctx, current, action, "PMC did not accept the operation. "+message, "PMC 未接受该操作。 "+message, "")
		}
		return s.rejectDomain(ctx, current, action, "PMC could not complete this operation.", "PMC 无法完成这项操作。", "")
	}
	action.Status, action.Form = "completed", ""
	var result json.RawMessage
	if !response.truncated {
		result, _ = managerops.Redact(operation, response.body.Bytes())
		result = filterPrivateResult(result)
	}
	action.Refs = collectDomainResultReferences(operation, result, action.Refs)
	if summary != nil && operation.Name == "get_artifact" && requestsArtifactWork(summary.Reasoning) && observationOnly.MatchString(current.Request.Text) {
		// A detail read is only the first part of this request. Accept at most one
		// non-dispatching write decision; never report the read as the whole task.
		if s.config.GlobalACP && current.Request.DetailWorkID == "" {
			return s.incompleteArtifactWork(ctx, current)
		}
		return s.recordAfterArtifactRead(ctx, workCtx, current, summary.Reasoning, result)
	}
	if summary != nil {
		if selected := verifiedWorkFocus(summary.Call, result, current.Request.Text); selected != nil {
			if current.focus == nil || *current.focus != *selected {
				// The detail result supplies the new card. The earlier facts describe the old focus.
				summary.Reasoning.Facts = nil
			}
			// The summary is about the returned record. A reference-only read
			// keeps the original selection for the next conversation turn.
			if summary.Call.Name != "get_work" || !comparisonRead.MatchString(current.Request.Text) {
				current.focus = selected
			}
			summary.Reasoning.CurrentFocus = selected
			if !retainsWorkAssignment(selected, summary.Reasoning.CurrentWorkID) {
				summary.Reasoning.CurrentWorkID, summary.Reasoning.CurrentRunID = "", ""
			}
		}
		if !mutating {
			action.Continuation = domainContinuation(operation, summary.Call, result)
		}
	}
	// The project owns the saved plan. A later correction from private chat
	// can read its current revision even without a browser selection.
	if summary != nil && (operation.Name == "get_group_plan" || operation.Name == "save_group_plan") {
		current.focus = &Reference{Kind: "project", ID: summary.Call.Path["id"]}
	}
	reply := summarizeDomain(current, action, operation, result, response.truncated)
	if s.config.GlobalACP && current.Request.DetailWorkID == "" && operation.Name == "get_overview" && !response.truncated {
		reply = s.overviewReceipt(workCtx, current, result)
	}
	if s.config.GlobalACP && current.Request.DetailWorkID == "" && !response.truncated && operation.Name == "list_artifacts" && summary != nil {
		reply = artifactListReceipt(current, summary.Call, result, reply)
	}
	if s.config.GlobalACP && current.Request.DetailWorkID == "" && operation.Name == "list_project_work_groups" && summary != nil && summary.GroupProposal != nil {
		reply = groupProposalReceipt(current, summary, result, &action)
	}
	if fields := changedFieldsReceipt(current, operation.Name, body, result); fields != "" {
		reply += "\n" + fields
	}
	if strings.HasPrefix(operation.Name, "batch_") {
		action.Status, reply = summarizeDomainBatch(current, operation, result, action.Refs)
	}
	if !mutating && len(result) > 0 && summary != nil && (!s.config.GlobalACP || current.Request.DetailWorkID != "") {
		if reasoner, ok := s.config.Reasoner.(domainResultSummarizer); ok {
			if operation.Name == "get_overview" {
				result = s.withOverviewReviews(workCtx, result)
			}
			if text, err := reasoner.summarizeDomainResult(ctx, summary.Reasoning, summary.Call, result); err == nil && text != "" && !containsPrivateValue(text) {
				reply = text
			} else {
				var dshErr *dshFailure
				if ctx.Err() == nil && errors.As(err, &dshErr) {
					logDSHFailure(ctx, current, "summary", dshErr)
				}
				reply = localizedDomain(current, "The query ran, but I could not complete an evidence-based answer to your question. The requested conclusions remain unverified.", "查询已完成，但未能根据返回的证据整理出答案。你问到的条件和判断仍待核实。")
			}
		}
	}
	return s.finishDomain(ctx, current, action, reply, nil, "")
}

func domainContinuation(operation managerops.Operation, call managerops.Input, result json.RawMessage) *managerops.Input {
	if _, ok := operation.Query["cursor"]; !ok {
		return nil
	}
	var page struct {
		NextCursor string `json:"next_cursor"`
	}
	if json.Unmarshal(result, &page) != nil || page.NextCursor == "" || containsPrivateValue(page.NextCursor) {
		return nil
	}
	call.Query = maps.Clone(call.Query)
	if call.Query == nil {
		call.Query = map[string]string{}
	}
	for _, field := range []string{"after", "after_id", "offset"} {
		delete(call.Query, field)
	}
	call.Query["cursor"] = page.NextCursor
	return &call
}

type domainResponse struct {
	code      int
	header    http.Header
	body      bytes.Buffer
	truncated bool
}

func (response *domainResponse) Header() http.Header { return response.header }

func (response *domainResponse) WriteHeader(code int) {
	if response.code == 0 {
		response.code = code
	}
}

func (response *domainResponse) Write(data []byte) (int, error) {
	response.WriteHeader(http.StatusOK)
	const resultLimit = 512 << 10
	rest := resultLimit - response.body.Len()
	if len(data) > rest {
		response.truncated = true
	}
	_, _ = response.body.Write(data[:min(len(data), rest)])
	return len(data), nil
}

func (s *Service) callDomain(ctx context.Context, method, route string, body []byte) *domainResponse {
	response := &domainResponse{header: make(http.Header)}
	request, err := http.NewRequestWithContext(ctx, method, route, bytes.NewReader(body))
	if err != nil || request.URL.IsAbs() || request.URL.Host != "" || !strings.HasPrefix(request.URL.Path, "/api/v1/") {
		response.WriteHeader(http.StatusInternalServerError)
		return response
	}
	request.Header.Set("Content-Type", "application/json")
	s.domain.ServeHTTP(response, request)
	if response.code == 0 {
		response.WriteHeader(http.StatusOK)
	}
	return response
}

func (s *Service) finishHandoff(ctx context.Context, current job, action ActionReceipt) error {
	action.Status = "handoff"
	return s.finishDomain(ctx, current, action, handoffDomainReply(current, action.Form), nil, "")
}

func (s *Service) rejectDomain(ctx context.Context, current job, action ActionReceipt, english, chinese, discard string) error {
	action.Status, action.ConfirmationPending, action.Form = "rejected", false, ""
	return s.finishDomain(ctx, current, action, localizedDomain(current, english, chinese), nil, discard)
}

func (s *Service) rejectMissingDomain(ctx context.Context, current job, action ActionReceipt, missing *missingDomainReference) error {
	if missing.Kind == "work_group" {
		return s.rejectDomain(ctx, current, action, "Which existing category should this Work move to?", "请指明要移入的已有分类，或说明要移回项目直属。", "")
	}
	if len(missing.Matches) < 2 {
		return s.rejectDomain(ctx, current, action, "I could not find that workspace record. Provide its name or ID.", "未找到对应的工作区记录。请提供名称或 ID。", "")
	}
	lines := make([]string, 0, len(missing.Matches))
	for _, ref := range missing.Matches {
		action.Refs = addActionReference(action.Refs, ref)
		lines = append(lines, "- "+domainReferenceText(ref))
	}
	list := "\n\n" + strings.Join(lines, "\n")
	return s.rejectDomain(ctx, current, action, "Multiple records match. Which ID should I use?"+list, "找到多条匹配记录。请指定要使用的 ID。"+list, "")
}
