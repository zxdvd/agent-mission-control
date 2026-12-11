package managerchat

import (
	"context"
	"database/sql"
	"errors"

	"github.com/zxdvd/agent-mission-control/internal/execution"
)

func wakeProjectOwnerTx(ctx context.Context, tx *sql.Tx, click job) error {
	r := click.Request
	grant := execution.ProjectDelegationReceipt{AcceptedTurn: r.ConfirmTurnID, Project: r.ProjectID, Revision: r.WakeDelegationRevision}
	action := ActionReceipt{Name: "wake_project_manager", Status: "rejected"}
	queued, err := execution.QueueProjectOperatorWake(ctx, tx, grant, click.TurnID)
	var reply string
	switch {
	case errors.Is(err, sql.ErrNoRows):
		reply = localizedDomain(click, "This receipt no longer identifies an active, resumable delegation at that revision in this session.", "当前会话的此回执已无对应版本、可恢复的有效委托。")
	case errors.Is(err, execution.ErrProjectWakePending):
		reply = localizedDomain(click, "The original project delegation already has active work, a pending input or a registered wait. No wake was added.", "原项目已有执行、待处理输入或已登记的等待，未增加唤醒。")
	case errors.Is(err, execution.ErrProjectWakeReviewDeadline):
		reply = localizedDomain(click, "Choose a future one-time review deadline within the original approved deadline, if any. No wake was added.", "请为本次复查选择未来时间，并遵守原委托已有的截止时间。未增加唤醒。")
	case err != nil:
		return err
	case !queued:
		reply = localizedDomain(click, "A one-time wake was already requested for this revision.", "此版本已请求过一次唤醒。")
	default:
		action.Status = "completed"
		action.Refs = []ActionReference{{Kind: "project", ID: grant.Project}}
		reply = localizedDomain(click, "A one-time wake was queued for the original project Manager under the existing delegation.", "已在现有委托内为原项目 Manager 排队一次唤醒。")
		if r.WakeReviewUntil != "" {
			reply += localizedDomain(click, " This wake may register one purposeful offline review due by "+r.WakeReviewUntil+".", " 本次唤醒可在 "+r.WakeReviewUntil+" 前安排一项有明确目的的离线复查。")
		}
	}
	return finishDomainTx(ctx, tx, click, action, reply, nil, "")
}
