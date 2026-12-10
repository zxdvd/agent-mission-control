package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const (
	chatWorkInput       = "manager_chat.work"
	chatRevisionInput   = "manager_chat.revision"
	chatStopPending     = "Work instructions changed. Waiting to confirm the previous execution has stopped"
	chatStopUnconfirmed = "Previous execution could not be confirmed inactive. Reconcile it before executing revised Work"
	chatStopConfirmed   = "Previous execution stopped after the Work instructions changed"
)

const chatInputKindsSQL = "('" + chatWorkInput + "','" + chatRevisionInput + "')"

func isDistinctInput(kind string) bool {
	return kind == delegationCheckInput || kind == managerResultInput || kind == channelInput || kind == chatWorkInput || kind == chatRevisionInput
}

const ownsChatInputSQL = `EXISTS(SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
	WHERE p.scope=runs.scope AND e.kind IN ` + chatInputKindsSQL + `
	  AND (p.preferred_run=runs.id OR EXISTS(SELECT 1 FROM run_inputs i WHERE i.run_id=runs.id AND i.pending_id=p.id)))`

// QueueChatWork creates a distinct worker Run and fixed source input for one
// accepted chat action inside the caller's transaction.
func QueueChatWork(ctx context.Context, tx *sql.Tx, turnID string, request Dispatch, priorRun string, changeModel, revised bool) (Run, error) {
	return queueChatWork(ctx, tx, turnID, request, priorRun, changeModel, revised, false)
}

// QueueChatWorkInPriorSession accepts the instruction only for the original Work's registered native thread.
func QueueChatWorkInPriorSession(ctx context.Context, tx *sql.Tx, turnID string, request Dispatch, priorRun string, changeModel, revised bool) (Run, error) {
	return queueChatWork(ctx, tx, turnID, request, priorRun, changeModel, revised, true)
}

func queueChatWork(ctx context.Context, tx *sql.Tx, turnID string, request Dispatch, priorRun string, changeModel, revised, requirePriorSession bool) (Run, error) {
	request.TargetKind, request.Role, request.ProjectID = "work", "worker", ""
	if turnID == "" || request.Target == "" {
		return Run{}, invalid("chat work requires a turn and Work ID")
	}
	prior, err := priorChatWorkBinding(ctx, tx, request.Target, priorRun, requirePriorSession)
	if err != nil {
		return Run{}, err
	}
	if requirePriorSession {
		if prior.ID == "" {
			return Run{}, conflict("原 Work 没有已完成的 Worker 执行可供续用")
		}
		if prior.SessionID == "" {
			return Run{}, conflict("原 Work 最近完成的执行未登记会话")
		}
		if prior.LocationReason != "" {
			return Run{}, conflict("原执行的主机或工作目录在此处不可用")
		}
		request.SessionID = prior.SessionID
	}
	authority, chosen := carryChatWorkBinding(&request, prior, changeModel)
	d, err := prepareDispatch(ctx, tx, request, authority, chosen)
	if err != nil {
		return Run{}, err
	}
	var requiredNativeID string
	if requirePriorSession {
		session, err := checkedChatSession(ctx, tx, loadRuntime(), d, "")
		if err != nil {
			return Run{}, err
		}
		requiredNativeID = session.NativeID
	}
	if d.Profile == "" {
		// A worker's prespecified binding or policy choice wins. For a
		// native default, select the installed DSH adapter on DSH-only hosts.
		cfg := loadRuntime()
		if _, err := exec.LookPath(cfg.codex); err != nil {
			if _, err := exec.LookPath(cfg.dsh); err == nil {
				d.Profile = "dsh"
			}
		}
	}
	kind := chatWorkInput
	if revised {
		kind = chatRevisionInput
	}
	return queuePreparedChatWork(ctx, tx, turnID, kind, chatWorkInputPayload{Dispatch: d, RequiredNativeID: requiredNativeID})
}

func queuePreparedChatWork(ctx context.Context, tx *sql.Tx, turnID, kind string, input chatWorkInputPayload) (Run, error) {
	d, now := input.Dispatch, nowStamp()
	payload := marshal(input)
	event, created, err := insertEvent(ctx, tx, "manager-chat:"+turnID, kind, "", payload, true, now)
	if err != nil {
		return Run{}, err
	}
	if !created {
		return Run{}, conflict("this chat turn already has an execution input")
	}
	scope := scopeFor("work", d.Target)
	run, err := createRun(ctx, tx, d, platform.ID("R"), scope, now)
	if err != nil {
		return Run{}, err
	}
	_, err = enqueue(ctx, tx, d, scope, event, "", 0, run.ID, now)
	return run, err
}

type chatWorkInputPayload struct {
	Dispatch
	RequiredNativeID string          `json:"required_native_id,omitempty"`
	FailureHandoff   *failureHandoff `json:"failure_handoff,omitempty"`
}

// ChatRunSessionWait reports why an accepted strict continuation cannot currently launch.
func ChatRunSessionWait(ctx context.Context, q queryer, runID, requiredNativeID string) (*QueueStatus, error) {
	run, err := getRun(ctx, q, runID)
	if err != nil {
		return nil, err
	}
	return chatSessionWait(ctx, q, loadRuntime(), run.Dispatch, requiredNativeID)
}

func chatSessionWait(ctx context.Context, q queryer, cfg runtimeConfig, d Dispatch, requiredNativeID string) (*QueueStatus, error) {
	if requiredNativeID == "" {
		return nil, nil
	}
	_, err := checkedChatSession(ctx, q, cfg, d, requiredNativeID)
	if _, message, ok := ChatWorkError(err); ok {
		return &QueueStatus{Code: "runtime_unavailable", Message: message}, nil
	}
	return nil, err
}

func priorChatWorkBinding(ctx context.Context, tx *sql.Tx, workID, hint string, finishedOnly bool) (Run, error) {
	// A continued assignment can keep its accepted runtime and checkout
	// through refresh. A stale hint from another Work cannot transfer them.
	run, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+` FROM runs
		WHERE target_kind='work' AND target=? AND scope=? AND role='worker' AND profile<>? AND (NOT ? OR status='finished')
		ORDER BY CASE WHEN ? THEN ended_at ELSE created_at END DESC,created_at DESC,(id=?) DESC,id DESC LIMIT 1`, workID, scopeFor("work", workID), platform.MergeCheckProfile, finishedOnly, finishedOnly, hint))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, nil
	}
	return run, err
}

// Codex resume accepts thread names as well as UUIDs. An unknown name can start a new thread.
var codexThreadUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func checkedChatSession(ctx context.Context, q queryer, cfg runtimeConfig, d Dispatch, requiredNativeID string) (Session, error) {
	s, err := getSession(ctx, q, d.SessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return s, conflict("原 Work 的会话登记已找不到")
	}
	if err != nil {
		return s, err
	}
	switch {
	case s.Profile != "codex" || s.Harness != "codex" || d.Profile != "codex":
		return s, conflict("目前只有 Codex 支持严格沿用原生线程")
	case s.Paused:
		return s, conflict("原会话已暂停")
	case s.Host == "" || s.Host != cfg.host:
		return s, conflict("原会话与当前执行主机不匹配")
	case s.StoreRef != cfg.store(d.Profile):
		return s, conflict("原会话与当前原生存储位置不匹配")
	case s.CWD == "" || s.CWD != d.CWD:
		return s, conflict("原会话与执行工作目录不匹配")
	case s.NativeID == "":
		return s, conflict("缺少可用的原生线程回报")
	case !codexThreadUUID.MatchString(s.NativeID):
		return s, conflict("原生线程登记缺少完整的 Codex UUID，无法严格续用")
	case requiredNativeID != "" && s.NativeID != requiredNativeID:
		return s, conflict("会话登记的原生线程已变更")
	}
	var review bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs WHERE session_id=? AND (needs_review OR status='unknown'))`, s.ID).Scan(&review); err != nil {
		return s, err
	}
	if review {
		return s, conflict("原会话有执行仍待核对")
	}
	model, err := pinnedModel(ctx, q, s.ID)
	if err == nil && !sameExecutionModel(d.model, model) {
		return s, conflict("原会话与本次执行的模型、推理强度或 Worker 入口不匹配")
	}
	return s, err
}

func carryChatWorkBinding(request *Dispatch, prior Run, changeModel bool) (modelAuthority, bool) {
	if prior.ID == "" {
		return modelAuthority{}, false
	}
	if request.CWD == "" {
		request.CWD = prior.CWD
	}
	profile := roleProfile(prior.Dispatch)
	if prior.Profile == "" && prior.ModelSelection == nil && prior.Attempt == 0 {
		return modelAuthority{}, false
	}
	if request.Profile == "" && request.ModelPreset == "" {
		request.Profile = profile
	}
	selection := prior.ModelSelection
	if selection != nil && selection.Locked {
		if !changeModel {
			return modelAuthority{locked: selection}, false
		}
		request.ModelLocked = true
	}
	if request.modelRequest.concrete() || request.ModelRole != "" ||
		(request.Profile != "" && request.Profile != profile) || (selection == nil && request.ModelLocked) {
		return modelAuthority{}, false
	}
	if selection != nil {
		copy := *selection
		copy.Locked = copy.Locked || request.ModelLocked
		copy.Source = "work_continuation"
		copy.ModelRole = request.ModelRole
		if request.ModelReason != "" {
			copy.Reason = request.ModelReason
		}
		request.model = &copy
	}
	return modelAuthority{}, true
}

// ChatWorkProject reads the same project ownership used for execution defaults.
func ChatWorkProject(ctx context.Context, q queryer, work string) (string, error) {
	project, _, err := workProject(ctx, q, work)
	return project, err
}

// ReadChatWorkExecution finds a blocking execution first, or the latest
// Worker receipt when the Work has no blocking execution.
func ReadChatWorkExecution(ctx context.Context, tx *sql.Tx, workID string) (Run, error) {
	run, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+` FROM runs
		WHERE scope=? AND role='worker'
		ORDER BY (status IN ('queued','starting','running','unknown') OR needs_review OR manual_hold) DESC,
		(status='queued'),created_at DESC,id DESC LIMIT 1`, scopeFor("work", workID)))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, nil
	}
	return run, err
}

func chatStopRequested(run Run) bool {
	return run.Error == chatStopPending || run.Error == chatStopUnconfirmed
}

// SteerChatWork invalidates old Work instructions and the live worker's
// ability to write back through its issued context. It does not treat a
// hold, a missing runtime receipt or a requested stop as proof of inactivity.
func SteerChatWork(ctx context.Context, tx *sql.Tx, workID string) (string, error) {
	scope, now := scopeFor("work", workID), nowStamp()
	runs, err := scanList(ctx, tx, "SELECT "+runColumns+` FROM runs
		WHERE scope=? AND role='worker' AND (
			status IN ('queued','starting','running','unknown') OR needs_review OR manual_hold
			OR EXISTS(SELECT 1 FROM schedules s WHERE s.id=runs.handoff_schedule AND s.state='active')
			OR EXISTS(SELECT 1 FROM pending_events p WHERE p.state IN ('queued','claimed','parked')
			  AND (p.id=runs.handoff_pending OR (p.schedule_id<>'' AND p.schedule_id=runs.handoff_schedule)))
		)
		ORDER BY (status='queued'),created_at,id`, scanRun, scope)
	if err != nil {
		return "", err
	}
	// Superseded instructions stay in history. Independent provider facts
	// and timers remain available for reconciliation or later claim.
	if _, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
		WHERE scope=? AND target_kind='work' AND target=? AND role='worker' AND state IN ('queued','claimed','parked')
		AND event_id IN (SELECT id FROM events WHERE kind='manual' OR kind IN `+chatInputKindsSQL+`)`, now, scope, workID); err != nil {
		return "", err
	}
	blocker := ""
	for _, run := range runs {
		if run.Status == "queued" {
			if run.TargetKind == "work" && run.Target == workID {
				if _, err := cancelQueued(ctx, tx, run); err != nil {
					return "", err
				}
			}
			continue
		}
		if err := disarmHandoffs(ctx, tx, run, now); err != nil {
			return "", err
		}
		if run.HandoffSchedule != "" || run.HandoffPending != "" {
			// An already started agent-authored handoff belongs to the stale
			// instructions as well. Keep its identity and immutable capture.
			if _, err := tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=?
				WHERE state='claimed' AND (id=? OR (schedule_id<>'' AND schedule_id=?))`,
				now, run.HandoffPending, run.HandoffSchedule); err != nil {
				return "", err
			}
		}
		if !attemptMayBeActive(run) && !run.NeedsReview && !run.ManualHold {
			continue
		}
		if blocker == "" {
			blocker = run.ID
		}
		if !attemptMayBeActive(run) || chatStopRequested(run) || run.Error == cancellationPending {
			continue
		}
		if err := setManualHold(ctx, tx, run, true, now); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET context_hash='',error=?,updated_at=? WHERE id=?", chatStopPending, now, run.ID); err != nil {
			return "", err
		}
		if err := platform.Activity(ctx, tx, "run.steering_stop_requested", run.ID, "Manager Chat revised the Work instructions and requested the earlier execution to stop"); err != nil {
			return "", err
		}
	}
	return blocker, nil
}

// CheckChatWorkWrite rejects a superseded worker context within the same
// transaction as a Work mutation.
func CheckChatWorkWrite(ctx context.Context, tx *sql.Tx, token string) error {
	if token == "" {
		return nil
	}
	run, _, err := lookupContext(ctx, tx, token)
	if errors.Is(err, ErrExecutionContext) {
		return nil
	}
	if err != nil {
		return err
	}
	if chatStopRequested(run) || run.Error == chatStopConfirmed || run.contextHash == "" {
		return fmt.Errorf("%w: the Work instructions changed", ErrStaleExecutionContext)
	}
	return nil
}

func observeChatWorkStop(ctx context.Context, db *sql.DB, cfg runtimeConfig, run Run) error {
	if cfg.disabled {
		return nil
	}
	defer lockRunMutation(run.ID)()
	current, err := getRun(ctx, db, run.ID)
	if err != nil || current.Attempt != run.Attempt || current.Error != chatStopPending || !attemptMayBeActive(current) {
		return err
	}
	terminal, err := cfg.inspect(ctx, current)
	if err == nil && terminal.State == "live" {
		err = cfg.stop(ctx, current)
		if err == nil {
			terminal, err = cfg.inspect(ctx, current)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || terminal.State != "finished" {
		requested, _ := time.Parse(timestamp, current.UpdatedAt)
		if err == nil && terminal.State == "live" && time.Since(requested) < 15*time.Second {
			return nil
		}
		_, err := db.ExecContext(ctx, `UPDATE runs SET error=?,needs_review=1,updated_at=?
			WHERE id=? AND attempt=? AND manual_hold=1 AND error=?`, chatStopUnconfirmed, nowStamp(), current.ID, current.Attempt, chatStopPending)
		return err
	}
	return settleChatWorkStop(ctx, db, current, terminal, cfg.evidence(current))
}

// Only exact terminal evidence or the attempt owner knowing it never
// launched can release the scope without operator reconciliation.
func settleChatWorkStop(ctx context.Context, db *sql.DB, run Run, terminal terminal, evidence runtimeEvidence) error {
	_, err := record(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		current, err := getRun(ctx, tx, run.ID)
		if err != nil || current.Attempt != run.Attempt || !chatStopRequested(current) || !attemptMayBeActive(current) {
			return struct{}{}, err
		}
		now := nowStamp()
		if err := setManualHold(ctx, tx, current, false, now); err != nil {
			return struct{}{}, err
		}
		// A checkpoint written before the steering transaction and positive
		// natural completion can still settle its original fixed inputs.
		_, mismatch, err := observeRequiredThread(ctx, tx, current, evidence)
		if err != nil {
			return struct{}{}, err
		}
		if !mismatch && terminal.ExitCode != nil && *terminal.ExitCode == 0 && evidence.completed &&
			!evidence.failed && evidence.nativeID != "" && len(current.Checkpoint) != 0 {
			return struct{}{}, finishRun(ctx, tx, current, terminal.Address, current.SubmittedAt, current.StartedAt, now)
		}
		if err := parkRunInputs(ctx, tx, current.ID, now); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='cancelled',error=?,slot='',needs_review=0,ended_at=?,updated_at=? WHERE id=?`,
			chatStopConfirmed, now, now, current.ID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, platform.Activity(ctx, tx, "run.steered", current.ID, "Confirmed that the previous execution cannot continue under the outdated Work instructions")
	})
	return err
}

// ChatWorkError returns the actionable error information for a rejected
// execution admission. Storage errors remain private.
func ChatWorkError(err error) (string, string, bool) {
	var failure rejection
	if !errors.As(err, &failure) {
		return "", "", false
	}
	return failure.code, failure.message, true
}
