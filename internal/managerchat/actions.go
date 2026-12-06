package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

// ApplyAction saves a typed Manager decision through the mission or execution
// ledger in the same transaction as the accepted chat turn.
func ApplyAction(ctx context.Context, tx *sql.Tx, input ReasoningInput, decision Decision) (Links, error) {
	if decision.artifactWorkDraft != nil {
		return recordArtifactWork(ctx, tx, input, decision.artifactWorkDraft)
	}
	if decision.Kind == CreateProjectDecision {
		return createChatProject(ctx, tx, decision)
	}
	if len(decision.Title) > 1024 || strings.ContainsAny(decision.Title, "\r\n\x00") ||
		utf8.RuneCountInString(decision.Instruction) > maxMessageRunes || strings.ContainsRune(decision.Instruction, 0) ||
		utf8.RuneCountInString(decision.Outcome) > maxMessageRunes || strings.ContainsRune(decision.Outcome, 0) {
		return Links{}, &Failure{Code: "invalid_action", Message: "工作标题或执行要求超出支持范围。"}
	}
	preset := pairedWorkerPreset(input.Message)
	if decision.ChangeModel && input.Message.ModelRole == "" && decision.ModelRole == "" && input.Message.ModelPreset == "" && input.Message.Model == "" && decision.ModelPreset == "" && decision.Model == "" &&
		!(decision.Kind == ContinueWorkDecision && preset != "") {
		return Links{}, &Failure{Code: "model_choice_required", Message: "请指明这次使用的模型或预设。"}
	}
	switch decision.Kind {
	case CreateWorkDecision:
		return createChatWork(ctx, tx, input, decision, preset)
	case UpdateWorkDecision, ContinueWorkDecision, HoldDecision:
		return reviseChatWork(ctx, tx, input, decision, preset)
	default:
		return Links{}, &Failure{Code: "invalid_action", Message: "无法执行该工作安排。"}
	}
}

func createChatProject(ctx context.Context, tx *sql.Tx, decision Decision) (Links, error) {
	title := strings.TrimSpace(decision.Title)
	if title == "" || len(title) > 1024 || strings.ContainsAny(title, "\r\n\x00") {
		return Links{Clarify: true, Message: "请提供有效的项目名称。"}, nil
	}
	var project mission.Project
	var created bool
	var err error
	if len(decision.projectDraft) != 0 {
		project, created, err = mission.FindOrCreateProjectDraft(ctx, tx, title, decision.projectDraft)
	} else {
		project, created, err = mission.FindOrCreateNamedProject(ctx, tx, title)
	}
	if errors.Is(err, mission.ErrAmbiguousProjectTitle) {
		return Links{Clarify: true, Message: "找到多个同名项目。请用项目 ID 指明已有项目，或为新项目提供一个不同的名称。"}, nil
	}
	if err != nil {
		return Links{}, err
	}
	if !created {
		return Links{ProjectID: project.ID, Disposition: "project_exists", Message: "项目「" + project.Title + "」已存在。"}, nil
	}
	return Links{ProjectID: project.ID, Disposition: "project_created", Message: "已创建项目「" + project.Title + "」。"}, nil
}

func createChatWork(ctx context.Context, tx *sql.Tx, input ReasoningInput, decision Decision, preset string) (Links, error) {
	title, instruction := strings.TrimSpace(decision.Title), strings.TrimSpace(decision.Instruction)
	if title == "" || instruction == "" {
		return Links{}, &Failure{Code: "task_details_required", Message: "需要明确的工作标题与执行要求。"}
	}
	if clarify, err := selectWorkDirectory(ctx, tx, &input.Message, ""); err != nil || clarify != "" {
		return Links{Clarify: true, Message: clarify}, err
	}
	work, err := ledger.CreateChatWork(ctx, tx, title, strings.TrimSpace(decision.Outcome), input.Message.ProjectID, instruction)
	if err != nil {
		return Links{}, err
	}
	if focus := input.CurrentFocus; focus != nil && focus.Kind == "artifact" && !input.Message.Independent {
		artifact, err := canonicalReference(ctx, tx, *focus)
		if err != nil {
			return Links{}, err
		}
		if err := ledger.LinkChatArtifact(ctx, tx, work.ID, artifact.ID); err != nil {
			return Links{}, err
		}
	}
	run, err := queueChatWork(ctx, tx, input, decision, work.ID, instruction, preset, false, false)
	if err != nil {
		return Links{}, err
	}
	message := "已新建工作并排队执行。"
	if input.workerInput == "" {
		message = "已创建工作「" + work.Title + "」，并排队执行。" + directoryReceipt(run.CWD)
	}
	return Links{WorkID: work.ID, WorkTitle: work.Title, RunID: run.ID, Disposition: "queued", Message: message}, nil
}

func chatActionWork(ctx context.Context, tx *sql.Tx, input ReasoningInput, requested string) (ledger.Work, error) {
	focus := input.CurrentFocus
	id := strings.TrimSpace(requested)
	if id == "" {
		switch {
		case focus != nil && focus.Kind == "work":
			id = focus.ID
		case retainsWorkContext(focus):
			id = input.CurrentWorkID
		}
	}
	ref, err := canonicalReference(ctx, tx, Reference{Kind: "work", ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return ledger.Work{}, &Failure{Code: "work_focus_required", Message: "请指明要调整的现有工作。"}
	}
	if err != nil {
		return ledger.Work{}, err
	}
	allowed := (focus == nil && ref.ID == input.CurrentWorkID) || (focus != nil && focus.Kind == "work" && focus.ID == ref.ID)
	if !allowed && focus != nil && focus.Kind == "artifact" {
		canonical, err := canonicalReference(ctx, tx, *focus)
		if err != nil {
			return ledger.Work{}, err
		}
		allowed, err = ledger.ChatWorkHasArtifact(ctx, tx, ref.ID, canonical.ID)
		if err != nil {
			return ledger.Work{}, err
		}
	}
	if !allowed {
		refs, err := readMessageReferences(ctx, tx, input.Message.Text)
		if err != nil {
			return ledger.Work{}, err
		}
		for _, found := range refs.Found {
			if found == ref {
				allowed = true
				break
			}
		}
	}
	if !allowed && requested != "" && retainsWorkContext(focus) {
		allowed = knowsChatWork(input, ref.ID)
		if !allowed && input.historyBefore > 0 {
			// Resolve an older reference under the existing scope/selection rules.
			// This local validation never enters the native ACP prompt.
			input.History, err = loadReasoningHistory(ctx, tx, input.historyBefore, input.Message.Text, "")
			if err != nil {
				return ledger.Work{}, err
			}
			allowed = knowsChatWork(input, ref.ID)
		}
	}
	if !allowed {
		return ledger.Work{}, &Failure{Code: "work_focus_required", Message: "这条消息没有确定可调整的工作，请指明工作。"}
	}
	work, err := ledger.ReadChatWork(ctx, tx, ref.ID)
	if err != nil {
		return ledger.Work{}, err
	}
	if input.Message.ProjectID != "" {
		project, err := execution.ChatWorkProject(ctx, tx, work.ID)
		if err != nil {
			return ledger.Work{}, err
		}
		if project != input.Message.ProjectID {
			return ledger.Work{}, &Failure{Code: "work_project_conflict", Message: "这项工作不属于所选项目，请选对项目后再继续。"}
		}
	}
	return work, nil
}

func knowsChatWork(input ReasoningInput, id string) bool {
	for _, turn := range input.History {
		if turn.WorkID == id || (turn.Focus != nil && turn.Focus.Kind == "work" && turn.Focus.ID == id) {
			return true
		}
	}
	var facts conversationFacts
	if json.Unmarshal(input.Facts, &facts) == nil {
		for _, work := range facts.Work {
			if work.ID == id {
				return true
			}
		}
	}
	return false
}

func reviseChatWork(ctx context.Context, tx *sql.Tx, input ReasoningInput, decision Decision, preset string) (Links, error) {
	work, err := chatActionWork(ctx, tx, input, decision.WorkID)
	if err != nil {
		var failure *Failure
		if !retainsWorkContext(input.CurrentFocus) && errors.As(err, &failure) && failure.Code == "work_focus_required" {
			if input.CurrentFocus.Kind == "project" {
				return Links{Clarify: true, Message: "请指明这个项目中要调整的工作，或说明需要安排的新任务。"}, nil
			}
			return Links{Clarify: true, Message: "请指明要调整的工作，或说明要对当前记录执行的操作。"}, nil
		}
		return Links{}, err
	}
	links := Links{WorkID: work.ID, WorkTitle: work.Title}
	instruction := strings.TrimSpace(decision.Instruction)
	pause := decision.Kind == HoldDecision
	if !pause {
		if clarify, err := selectWorkDirectory(ctx, tx, &input.Message, work.ID); err != nil || clarify != "" {
			return Links{Clarify: true, Message: clarify, WorkTitle: work.Title}, err
		}
	}
	replace := decision.Kind == UpdateWorkDecision || decision.ChangeModel
	if decision.Kind == UpdateWorkDecision && instruction == "" {
		return Links{}, &Failure{Code: "task_details_required", Message: "请说明新的执行范围。"}
	}
	settledPreset := false
	if decision.Kind == ContinueWorkDecision && work.Status == "open" && (!replace || preset != "" || input.workerInput != "") {
		run, err := execution.ReadChatWorkExecution(ctx, tx, work.ID)
		if err != nil {
			return Links{}, err
		}
		needsReview := run.NeedsReview || run.ManualHold || run.Status == "unknown"
		active := run.Status == "queued" || run.Status == "starting" || run.Status == "running"
		if input.workerInput != "" && (active || needsReview) {
			// Independent dispatch cannot steer or replace another accepted input.
			replace = false
		} else if preset != "" {
			// Selecting a preset for the next run does not authorize steering a live run.
			replace = false
			settledPreset = run.Status == "finished" && !needsReview && (run.ModelSelection == nil || !run.ModelSelection.Locked)
		} else if active || needsReview {
			replace = changesWorkExecution(input.Message, run)
		}
		switch {
		case !replace && needsReview:
			links.BlockingRunID, links.Disposition, links.Message = run.ID, "waiting_previous_attempt", "先前执行尚未核对，当前没有重新派发。"
			return links, nil
		case !replace && active:
			links.BlockingRunID, links.Disposition, links.Message = run.ID, "already_arranged", "原工作已有排队或正在运行的执行，没有重复派发。"
			if decision.RequirePriorSession && input.Message.DetailWorkID != "" {
				links.Message = "原工作已有执行，本次严格续用指令未派发。请核对已有执行。"
			}
			return links, nil
		}
	}
	if pause || replace {
		links.BlockingRunID, err = execution.SteerChatWork(ctx, tx, work.ID)
		if err != nil {
			return Links{}, err
		}
	}
	work, err = ledger.ReviseChatWork(ctx, tx, work.ID, instruction, pause, !pause && decision.Resume, decision.Kind == UpdateWorkDecision)
	if err != nil {
		return Links{}, err
	}
	switch {
	case pause && links.BlockingRunID != "":
		links.Disposition, links.Message = "pause_pending_stop", "已暂停自动接续。先前执行是否已停止仍待确认。"
	case pause && work.Status == "paused":
		links.Disposition, links.Message = "paused", "已暂停这项工作，没有安排新的执行。"
	case pause:
		links.Disposition, links.Message = "not_dispatched", "这项工作当前已结束，没有安排新的执行。"
	case work.Status != "open":
		links.Disposition, links.Message = "instructions_saved", "已保留这项工作的执行要求。工作当前未开启，没有安排执行。"
	default:
		if instruction == "" {
			instruction = firstInstruction(work.Continuation, work.Context, work.Outcome, work.Title)
		}
		if replace {
			instruction = "本轮按以下最新范围执行。先核对已有结果，勿重复执行与当前范围冲突的旧指令。\n\n" + instruction
		} else if decision.Kind == ContinueWorkDecision && work.Context != "" && instruction != work.Context {
			instruction = "接续时遵循工作记录中的当前执行范围。\n\n" + instruction
		}
		run, err := queueChatWork(ctx, tx, input, decision, work.ID, instruction, preset, replace, settledPreset)
		if err != nil {
			return Links{WorkTitle: work.Title}, err
		}
		links.RunID, links.Disposition, links.Message = run.ID, "queued", "已在原工作下安排执行。"
		if links.BlockingRunID != "" {
			links.Disposition, links.Message = "waiting_previous_attempt", "已保存新的执行范围并排队。先前执行尚未确认停止，新执行会等待。"
		}
		if input.workerInput == "" {
			links.Message += directoryReceipt(run.CWD)
		}
	}
	return links, nil
}

func changesWorkExecution(request Request, run execution.Run) bool {
	profile := run.Profile
	if profile == "" {
		profile = "codex"
	}
	worker := request.executionProfile()
	if worker != "" && worker != profile || request.CWD != "" && request.CWD != run.CWD {
		return true
	}
	selected := run.ModelSelection
	if request.ModelPreset != "" {
		return selected == nil || request.ModelPreset != selected.PresetID
	}
	if request.Model != "" {
		return selected == nil || request.Model != selected.Model || request.ModelEffort != selected.Effort
	}
	return request.ModelLocked && (selected == nil || !selected.Locked)
}

func firstInstruction(options ...string) string {
	for _, option := range options {
		if value := strings.TrimSpace(option); value != "" {
			return value
		}
	}
	return ""
}

// Read the leading affirmative clause from the current paired user's message.
var privateWorkerPreset = regexp.MustCompile(`(?i)^(?:` +
	`(?:请[ \t]*)?(?:给[ \t]*)?(?:本次|这次)[ \t]*worker[ \t]*(?:使用|用|选择|选)[ \t]*(?:模型)?预设` +
	`|use[ \t]+worker[ \t]+preset)[ \t]*[:：]?[ \t]*([a-z0-9][a-z0-9_.-]*)[ \t]*(?:[。\r\n]|$)`)

func pairedWorkerPreset(message Request) string {
	if message.origin == "private" && message.WorkerProfile != "" && message.ModelPreset == "" && message.Model == "" && !message.isOriginWorkReview() {
		if match := privateWorkerPreset.FindStringSubmatch(message.Text); match != nil {
			return match[1]
		}
	}
	return ""
}

func queueChatWork(ctx context.Context, tx *sql.Tx, input ReasoningInput, decision Decision, workID, instruction, preset string, revised, settledPreset bool) (execution.Run, error) {
	message := input.Message
	d := execution.Dispatch{Target: workID, Profile: message.executionProfile(), CWD: message.CWD, Prompt: instruction}
	d.ModelPreset, d.Model, d.ModelEffort = message.ModelPreset, message.Model, message.ModelEffort
	d.ModelRole, d.ModelReason, d.ModelLocked = message.ModelRole, message.ModelReason, message.ModelLocked
	explicitModel := message.ModelPreset != "" || message.Model != ""
	if !explicitModel && d.ModelRole == "" {
		d.ModelRole = strings.TrimSpace(decision.ModelRole)
	}
	if preset != "" {
		if settledPreset && decision.ModelPreset == "" && decision.Model == "" && decision.ModelEffort == "" {
			decision.ModelPreset = preset
			decision.ChangeModel = false
		}
		if strings.TrimSpace(decision.ModelPreset) != preset || !settledPreset && decision.Kind != CreateWorkDecision && !decision.ChangeModel {
			return execution.Run{}, &Failure{Code: "model_choice_required", Message: "本轮 Worker 的预设选择与派工决定未能核对一致。本次没有派工。"}
		}
		// Let the registered preset supply the runtime through normal dispatch validation.
		d.Profile = ""
	}
	// Before custom purposes, a reviewer request could refine its default with
	// a concrete model proposed by the Manager.
	if !explicitModel && (preset != "" || d.ModelRole == "" || d.ModelRole == "reviewer") {
		d.ModelPreset, d.Model, d.ModelEffort = decision.ModelPreset, decision.Model, decision.ModelEffort
		if d.Model != "" {
			policy, err := execution.CurrentModelPolicy(ctx, tx)
			if err != nil {
				return execution.Run{}, err
			}
			if len(policy.Presets) == 0 && !mentionsModel(message.Text, d.Model) && !mentionsModel(policy.Guidance, d.Model) {
				return execution.Run{}, &Failure{Code: "model_choice_required", Message: "请指明这次使用的模型或预设。"}
			}
		}
	}
	if d.ModelReason == "" {
		d.ModelReason = decision.ModelReason
	}
	queue := execution.QueueChatWork
	if (message.DetailWorkID != "" || input.workerInput != "") && decision.RequirePriorSession {
		queue = execution.QueueChatWorkInPriorSession
	}
	key := input.workerInput
	if key == "" {
		key = input.TurnID
	}
	run, err := queue(ctx, tx, key, d, input.CurrentRunID, explicitModel || decision.ChangeModel && (d.ModelPreset != "" || d.Model != ""), revised)
	if err != nil {
		if code, message, ok := execution.ChatWorkError(err); ok {
			return execution.Run{}, &Failure{Code: code, Message: message}
		}
	}
	return run, err
}

func mentionsModel(text, model string) bool {
	isModelCharacter := func(r rune) bool {
		return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			strings.ContainsRune("._-/:", r)
	}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !isModelCharacter(r) }) {
		if word == model {
			return true
		}
	}
	return false
}
