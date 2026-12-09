package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

const projectChangeAction = "change_project_delegation"

type projectChange struct {
	Mode  string                             `json:"mode"`
	Grant execution.ProjectDelegationReceipt `json:"grant"`
}

func (s *Service) proposeProjectChange(ctx context.Context, current job, input ReasoningInput, decision Decision) error {
	mode := decision.ProjectDelegationChange
	if (mode != "stop" && mode != "narrow" && mode != "instruct") || decision.Kind != ReplyDecision || len(decision.ResumeStageIDs) > 0 || input.Message.origin != "web" || input.Message.DetailWorkID != "" {
		return errors.New("invalid project delegation proposal")
	}
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		var named string
		// An explicit reply identifies the delegation. Other Run references in the
		// instruction can be evidence for the requested next step.
		if mode != "instruct" || input.Message.ReplyToTurn == "" {
			refs, err := readMessageReferences(ctx, tx, input.Message.Text)
			if err != nil {
				return struct{}{}, err
			}
			for _, ref := range refs.Found {
				if ref.Kind == "run" {
					if named != "" {
						return struct{}{}, errors.New("specify one original project delegation")
					}
					named = ref.ID
				}
			}
		}
		g, err := execution.ProposedProjectDelegation(ctx, tx, current.TurnID, named)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !g.Active {
			return struct{}{}, &Failure{Code: "project_delegation_unresolved", Message: "请选择持续委托的项目，或引用当前会话中仍有效的原委托。"}
		}
		if err != nil {
			return struct{}{}, err
		}
		if mode == "instruct" {
			if quoted := input.QuotedReply; quoted != nil {
				grant := quoted.ActiveProjectGrant
				if grant == nil || grant.ConfirmedByWebTurn != g.AcceptedTurn || grant.Revision != g.Revision {
					return struct{}{}, &Failure{Code: "project_delegation_unavailable", Message: "原委托已变更或无法核实，本条指示未送出。"}
				}
			}
			err := execution.QueueProjectInstruction(ctx, tx, g, current.TurnID)
			if errors.Is(err, sql.ErrNoRows) {
				return struct{}{}, &Failure{Code: "project_delegation_unavailable", Message: "无法核实此委托的原 Manager 会话，调整未送出。"}
			}
			if err != nil {
				return struct{}{}, err
			}
			reply := localizedDomain(current, "Your instruction is queued for the original project Manager under the existing delegation.", "已把本条指示排入原项目 Manager 的会话，沿用当前委托。")
			action := ActionReceipt{Name: "instruct_project_manager", Status: "completed", Refs: []ActionReference{{Kind: "project", ID: g.Project}}}
			return struct{}{}, finishDomainTx(ctx, tx, current, action, reply, nil, "")
		}
		body, err := json.Marshal(projectChange{Mode: mode, Grant: g})
		if err != nil {
			return struct{}{}, err
		}
		reply := localizedDomain(current, "Confirm to stop this continuing delegation and withdraw its queued arrangements.", "确认后将停止这项持续委托，并撤回其排队安排。")
		if mode == "narrow" {
			reply = localizedDomain(current, "Confirm to use this message as an additional restriction and withdraw previous arrangements.", "确认后将用本条用户原文收窄委托，并撤回旧版安排。")
		}
		action := ActionReceipt{Name: projectChangeAction, Status: "confirmation_required", ConfirmationPending: true, Refs: []ActionReference{{Kind: "project", ID: g.Project}}}
		return struct{}{}, finishDomainTx(ctx, tx, current, action, reply, &pendingDomainAction{Call: managerops.Input{Name: projectChangeAction, Body: body}}, "")
	})
	return err
}

func (s *Service) confirmProjectChange(ctx context.Context, current job, change projectChange, proposal string) error {
	action := ActionReceipt{Name: projectChangeAction, Status: "completed"}
	if current.Request.ProjectID != "" && current.Request.ProjectID != change.Grant.Project {
		return s.rejectDomain(ctx, current, action, "Use the confirmation on the original Web receipt.", "请使用原 Web 回执上的确认操作。", "")
	}
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, confirmProjectChangeTx(ctx, tx, current, change, proposal)
	})
	return err
}

func confirmProjectChangeTx(ctx context.Context, tx *sql.Tx, current job, change projectChange, proposal string) error {
	action := ActionReceipt{Name: projectChangeAction, Status: "completed"}
	err := execution.ConfirmProjectDelegation(ctx, tx, change.Grant, change.Mode, proposal)
	reply := localizedDomain(current, "The continuing project delegation has been stopped.", "原项目的持续委托已停止。")
	if change.Mode == "narrow" {
		reply = localizedDomain(current, "The delegation was narrowed using the operator's message.", "已按用户原文收窄委托，旧版安排已撤回。")
	}
	if errors.Is(err, sql.ErrNoRows) {
		action.Status = "rejected"
		reply = localizedDomain(current, "This receipt no longer identifies an active delegation at that revision in this session. Refresh the original receipt.", "这张回执在当前会话中已无对应版本的有效委托，请刷新原回执。")
	} else if err != nil {
		return err
	}
	return finishDomainTx(ctx, tx, current, action, reply, nil, proposal)
}
