package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// A slash is outside the public chat request ID alphabet. The immutable event
// key identifies one attempt; committing a terminal fact also commits its turn.
const ProjectManagerFailureMigration = `-- +goose Up
-- +goose StatementBegin
CREATE TRIGGER manager_project_failure_inbox AFTER INSERT ON events
WHEN NEW.kind='manager.project_failed'
BEGIN
 INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 SELECT 'MC_'||substr(NEW.id,3),NEW.source_key,
   json_object('request_id',NEW.source_key,'text',message,'focus',json_object('kind','run','id',run)),
   message,'queued',NEW.observed_at,NEW.observed_at
 FROM (SELECT NEW.payload->>'$.run_id' AS run,
   '后台项目 Manager '||(NEW.payload->>'$.run_id')||' 第 '||(NEW.payload->>'$.attempt')||' 次执行已结束并失败，待核对。'||
   coalesce('接回 Work '||(receipt.payload->>'$.work_id')||' 的 Worker 回执 '||(receipt.payload->>'$.child_run_id')||'。','') AS message
   FROM (SELECT NEW.payload->>'$.result_input_id' AS input)
   LEFT JOIN pending_events p ON p.id=input LEFT JOIN events receipt ON receipt.id=p.event_id);
END;
-- +goose StatementEnd
`

// Older SQLite readers parse persisted triggers even when querying another table.
const ProjectManagerFailureReaderMigration = `-- +goose Up
DROP TRIGGER manager_project_failure_inbox;
-- +goose StatementBegin
CREATE TRIGGER manager_project_failure_inbox AFTER INSERT ON events
WHEN NEW.kind='manager.project_failed'
BEGIN
 INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 SELECT 'MC_'||substr(NEW.id,3),NEW.source_key,
   json_object('request_id',NEW.source_key,'text',message,'focus',json_object('kind','run','id',run)),
   message,'queued',NEW.observed_at,NEW.observed_at
 FROM (SELECT json_extract(NEW.payload,'$.run_id') AS run,
   '后台项目 Manager '||json_extract(NEW.payload,'$.run_id')||' 第 '||json_extract(NEW.payload,'$.attempt')||' 次执行已结束并失败，待核对。'||
   coalesce('接回 Work '||json_extract(receipt.payload,'$.work_id')||' 的 Worker 回执 '||json_extract(receipt.payload,'$.child_run_id')||'。','') AS message
   FROM (SELECT json_extract(NEW.payload,'$.result_input_id') AS input)
   LEFT JOIN pending_events p ON p.id=input LEFT JOIN events receipt ON receipt.id=p.event_id);
END;
-- +goose StatementEnd
`

func (r Request) isProjectFailure() bool {
	return strings.HasPrefix(r.RequestID, "project-manager-failure/")
}

// Load the saved assignment alongside current ownership and the existing Work
// and Run facts. A receipt's arrival establishes neither external effects nor
// completion of the project Manager's step.
func projectFailureFact(ctx context.Context, q factQueries, key string) (json.RawMessage, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT json_object(
		'terminal',json(e.payload),'ended_at',e.observed_at,'failed_step',r.prompt,
		'delegation_result',json_remove(receipt.payload,'$.parent_native_id'),
		'result_input_state',p.state,
		'original_assignment',coalesce(parent.prompt,r.prompt),
		'delegated_instruction',d.prompt,'delegated_input_state',d.state,
		'needs_review',json(iif(r.needs_review,'true','false')),
		'external_effects_without_receipt','unknown',
		'recent_run_update_ids',(SELECT json_group_array(id) FROM (
			SELECT id FROM updates WHERE run_id=r.id ORDER BY created_at DESC,id DESC LIMIT ?)))
		FROM events e JOIN runs r ON r.id=e.payload->>'$.run_id'
		LEFT JOIN pending_events p ON p.id=e.payload->>'$.result_input_id'
		LEFT JOIN events receipt ON receipt.id=p.event_id
		LEFT JOIN runs parent ON parent.id=receipt.payload->>'$.parent_run_id'
		LEFT JOIN pending_events d ON d.id=receipt.payload->>'$.delegated_input_id'
		WHERE e.kind='manager.project_failed' AND e.source_key=?`, contextEvidenceLimit, key).Scan(&raw)
	return json.RawMessage(raw), err
}

func (r Request) isGrantFailure() bool {
	return strings.HasPrefix(r.RequestID, execution.GrantFailurePrefix)
}

func loadGrantFailure(ctx context.Context, tx *sql.Tx, in ReasoningInput) (ReasoningInput, error) {
	g, err := execution.CurrentProjectFailureGrant(ctx, tx, in.Message.RequestID)
	if err != nil {
		return in, err
	}
	var original storedRequest
	if err = json.Unmarshal([]byte(g.OriginRequest), &original); err != nil {
		return in, err
	}
	in.Message.Profile, in.Message.ModelRole, in.Message.ModelPreset = original.Profile, original.ModelRole, original.ModelPreset
	in.Message.Model, in.Message.ModelEffort = original.Model, original.ModelEffort
	evidence, err := projectFailureFact(ctx, tx, in.Message.RequestID)
	if err != nil {
		return in, err
	}
	work, err := readWorkFact(ctx, tx, g.Work)
	if err != nil {
		return in, err
	}
	child, err := readRunFact(ctx, tx, g.Child, in.Message)
	if err != nil {
		return in, err
	}
	in.failureGrant = &g
	in.Facts, err = json.Marshal(map[string]any{"project_manager_failure": evidence, "project_delegation": g, "work": []workFact{work}, "runs": []runFact{child}})
	return in, err
}

func (s *Service) finishGrantFailure(ctx context.Context, current job, in ReasoningInput, d Decision) error {
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		g, err := execution.CurrentProjectFailureGrant(ctx, tx, in.Message.RequestID)
		action := ActionReceipt{Name: "review_project_failure", Status: "rejected"}
		if errors.Is(err, sql.ErrNoRows) || err == nil && (g.Session != in.failureGrant.Session || g.WorkRevision != in.failureGrant.WorkRevision) {
			return struct{}{}, finishDomainTx(ctx, tx, current, action, "原委托或工作已变更，已保留已有回执。", nil, "")
		}
		if err != nil {
			return struct{}{}, err
		}
		if d.Kind == ReplyDecision && validResultInstruction(d.Reply) {
			action.Status = "completed"
			return struct{}{}, finishDomainTx(ctx, tx, current, action, d.Reply, nil, "")
		}
		ctx = platform.WithActor(ctx, "manager-chat:"+current.TurnID)
		if d.Kind == ContinueWorkDecision && d.WorkID == g.Work && validResultInstruction(d.Instruction) {
			run, err := g.QueueRemainingWork(ctx, tx, in.Message.RequestID, current.TurnID, d.Instruction, *in.failureGrant)
			if errors.Is(err, sql.ErrNoRows) {
				return struct{}{}, finishDomainTx(ctx, tx, current, action, "未派出续办。请核对原卡最新证据、执行归属和已有安排。", nil, "")
			}
			if err != nil {
				return struct{}{}, err
			}
			action = ActionReceipt{Name: "continue_work", Status: "completed", Refs: []ActionReference{{Kind: "work", ID: g.Work}, {Kind: "run", ID: run.ID}}}
			return struct{}{}, finishDomainTx(ctx, tx, current, action, "已受理原卡剩余工作。", nil, "")
		}
		if d.Kind != UpdateWorkDecision || d.WorkID != g.Work || !validResultInstruction(d.Instruction) {
			return struct{}{}, finishDomainTx(ctx, tx, current, action, "此操作不适用于原工作的失败交接。", nil, "")
		}
		if err = mission.RecordWorkProgress(ctx, tx, g.Work, d.Instruction); err != nil {
			return struct{}{}, err
		}
		action = ActionReceipt{Name: "create_update", Status: "completed", Refs: []ActionReference{{Kind: "work", ID: g.Work}}}
		return struct{}{}, finishDomainTx(ctx, tx, current, action, "原卡已记录："+NotificationExcerpt(d.Instruction, 240), nil, "")
	})
	return err
}
