package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// The same live projection gates inbox delivery, consumption and the eventual write.
// The indexed event key identifies the input actually settled, independently of Run retries.
const WorkResultMigration = `-- +goose Up
CREATE VIEW manager_current_work_result AS
 SELECT result.source_key, t.id AS original_turn, t.request_json AS original, prompt.session_id, w.id AS work, w.revision,
  r.id AS run
 FROM events result
 JOIN pending_events p ON p.id=json_extract(result.payload,'$.input')
 JOIN events src ON src.id=p.event_id
 JOIN manager_chat_turns t ON t.id=substr(src.source_key,length('manager-chat:')+1)
 JOIN manager_chat_acp_prompts prompt ON prompt.turn_id=t.id
 JOIN manager_chat_acp_session binding ON binding.singleton=1 AND binding.session_id=prompt.session_id
 JOIN runs r ON r.id=json_extract(result.payload,'$.run') AND r.id=t.run_id
 JOIN run_inputs owned ON owned.run_id=r.id AND owned.pending_id=p.id
 JOIN work_items w ON w.id=t.work_id AND w.id=p.target AND w.id=r.target
 JOIN continuations c ON c.scope=p.scope AND c.run_id=r.id AND c.updated_at=w.updated_at
 WHERE result.kind='manager_chat.work_result' AND NOT result.retired
 AND result.source_key='global-work-result/'||p.id
 AND src.source_key='manager-chat:'||t.id AND src.kind IN ('manager_chat.work','manager_chat.revision') AND NOT src.retired
 AND (t.state='dispatched' OR (t.state='answered' AND t.disposition='waiting_previous_attempt')) AND json_extract(t.request_json,'$.origin') IN ('web','private')
` + settledResultGuards + `-- +goose StatementBegin
CREATE TRIGGER manager_work_result_inbox AFTER INSERT ON events WHEN NEW.kind='manager_chat.work_result'
BEGIN
 INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 SELECT 'MC_'||substr(NEW.id,3),NEW.source_key,json_object('request_id',NEW.source_key,'text',message),
  message,'queued',NEW.observed_at,NEW.observed_at
 FROM (SELECT '原委托 Work '||work||' 的 Worker '||run||' 已处理输入并留下交接。' AS message
       FROM manager_current_work_result WHERE source_key=NEW.source_key);
END;
-- +goose StatementEnd
`

// Both versions keep the same settlement, supersession and operator-takeover checks.
const settledResultGuards = ` AND r.attempt=json_extract(result.payload,'$.attempt')
 AND c.text<>'' AND c.text=w.continuation_md AND c.text=json_extract(r.checkpoint,'$.next')
` + currentSettledScope

const currentSettledScope = ` AND coalesce(json_extract(t.request_json,'$.detail_work_id'),'')=''
 AND p.state='handled' AND p.scope='work:'||w.id AND r.scope=p.scope AND r.role='worker'
 AND r.status='finished' AND NOT r.manual_hold AND NOT r.needs_review
 AND w.status='open' AND w.health<>'blocked'
 AND ` + platform.ManualStartSQL + `=''
 AND NOT EXISTS(SELECT 1 FROM runs later WHERE later.scope=p.scope AND later.id<>r.id AND
   (later.created_at>=r.created_at OR later.manual_hold OR later.needs_review OR later.status IN ('starting','running','unknown','queued')))
 AND NOT EXISTS(SELECT 1 FROM pending_events other WHERE other.scope=p.scope AND other.state IN ('queued','claimed','parked'))
 AND NOT EXISTS(SELECT 1 FROM schedules s WHERE s.target_kind='work' AND s.target=w.id AND s.state='active')
 AND NOT EXISTS(SELECT 1 FROM attentions a WHERE a.target_type='work' AND a.target_id=w.id AND a.state='open')
 AND NOT EXISTS(SELECT 1 FROM updates u WHERE u.target_type='work' AND u.target_id=w.id AND u.kind='decision' AND u.created_at>t.updated_at)
 AND NOT EXISTS(SELECT 1 FROM activity a WHERE a.object_id=w.id AND a.kind IN ('work.updated','work.completed','work.started') AND a.created_at>t.updated_at);
`

type workResult struct {
	Failure         json.RawMessage     `json:"failure,omitempty"`
	Attempt         int                 `json:"attempt,omitempty"`
	RequestedReview bool                `json:"requested_review,omitempty"`
	RetainOnly      bool                `json:"retain_only,omitempty"`
	OtherDeliveries []settledAssignment `json:"other_deliveries,omitempty"`
	AvailableStages []availableStage    `json:"available_stages,omitempty"`
	Work            string              `json:"work_id"`
	Run             string              `json:"run_id,omitempty"`
	Request         string              `json:"original_request"`
	Assignment      string              `json:"completed_assignment,omitempty"`
	Summary         string              `json:"summary,omitempty"`
	Next            string              `json:"worker_next,omitempty"`
	Card            *workFact           `json:"card,omitempty"`
	sourceKey       string
	originalTurn    string
	private         bool
	session         string
	revision        int
}

func (r Request) isScheduledReview() bool { return strings.HasPrefix(r.RequestID, "global-schedule/") }
func (r Request) isAssignmentFailure() bool {
	return strings.HasPrefix(r.RequestID, execution.GlobalAssignmentFailurePrefix)
}
func (r Request) isOriginWorkReview() bool {
	return r.isScheduledReview() || r.isAssignmentFailure() || strings.HasPrefix(r.RequestID, "global-work-result/")
}
func (r Request) reviewView() string {
	if r.isAssignmentFailure() {
		return "manager_current_assignment_failure"
	}
	if r.isScheduledReview() {
		return "manager_current_scheduled_review"
	}
	return "manager_current_work_result"
}

func loadWorkResult(ctx context.Context, q *sql.Tx, input ReasoningInput) (ReasoningInput, error) {
	var fact workResult
	var raw string
	err := q.QueryRowContext(ctx, `SELECT original_turn,original,session_id,work,revision,run
		FROM `+input.Message.reviewView()+` WHERE source_key=?`, input.Message.RequestID).
		Scan(&fact.originalTurn, &raw, &fact.session, &fact.Work, &fact.revision, &fact.Run)
	if err != nil {
		return input, err
	}
	var original storedRequest
	if err := json.Unmarshal([]byte(raw), &original); err != nil {
		return input, err
	}
	fact.sourceKey = input.Message.RequestID
	fact.private = original.Origin == "private"
	if err := fact.checkOrigin(ctx, q, input.privateReplies); err != nil {
		return input, err
	}
	key := "delegated_work_result"
	if input.Message.isAssignmentFailure() {
		key = "failed_worker_assignment"
		var failure string
		if err := q.QueryRowContext(ctx, `SELECT json_extract(payload,'$.failure'),json_extract(payload,'$.attempt')
			FROM events WHERE source_key=?`, fact.sourceKey).Scan(&failure, &fact.Attempt); err != nil {
			return input, err
		}
		fact.Failure = json.RawMessage(failure)
	} else if input.Message.isScheduledReview() {
		key = "scheduled_work_review"
		card, err := readWorkFact(ctx, q, fact.Work)
		if err != nil {
			return input, err
		}
		fact.Card = &card
	} else {
		run, err := readRunFact(ctx, q, fact.Run, input.Message)
		if err != nil {
			return input, err
		}
		fact.Summary, fact.Next = run.CheckpointSummary, run.CheckpointNext
		if err := q.QueryRowContext(ctx, `SELECT prompt,coalesce(json_extract(checkpoint,'$.next'),'')='' FROM runs WHERE id=?`, fact.Run).Scan(&fact.Assignment, &fact.RetainOnly); err != nil {
			return input, err
		}
		if !fact.private {
			err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM manager_requested_assignment_returns ask
				JOIN events src ON src.source_key=ask.source_key JOIN pending_events p ON p.event_id=src.id
				WHERE ask.original_turn=? AND ask.work=? AND ask.run=? AND p.id=?)`, fact.originalTurn, fact.Work, fact.Run,
				strings.TrimPrefix(fact.sourceKey, "global-work-result/")).Scan(&fact.RequestedReview)
			if err != nil {
				return input, err
			}
		}
		fact.Assignment = historyExcerpt(fact.Assignment, 2400)
		fact.OtherDeliveries, err = readSettledAssignments(ctx, q, fact.originalTurn, fact.Work)
		if err != nil {
			return input, err
		}
		fact.AvailableStages, err = availableResultStages(ctx, q, fact)
		if err != nil {
			return input, err
		}
	}
	fact.Request = original.Text
	input.Message.Profile = original.Profile
	input.Message.Model = original.Model
	input.Message.ModelPreset = original.ModelPreset
	input.Message.ModelRole = original.ModelRole
	input.Message.ModelEffort = original.ModelEffort
	input.workResult = &fact
	facts := map[string]any{key: fact}
	if input.deferred != nil && !input.Message.isScheduledReview() {
		if ids, err := input.deferred.offer(ctx, q, input, fact.Work); err == nil && len(ids) > 0 {
			facts["deferred_stages"] = ids
		}
	}
	input.Facts, err = json.Marshal(facts)
	return input, err
}

func (fact workResult) allows(kind DecisionKind, scheduled bool) bool {
	switch kind {
	case ReplyDecision:
		return true
	case UpdateWorkDecision:
		return !fact.RetainOnly || fact.RequestedReview
	case ContinueWorkDecision:
		return !scheduled && !fact.RetainOnly
	default:
		return false
	}
}

func (fact workResult) checkOrigin(ctx context.Context, q OriginReader, private PrivateReplies) error {
	if !fact.private {
		return nil
	}
	if private != nil {
		ok, err := private.AllowsReply(ctx, q, fact.originalTurn)
		if err != nil || ok {
			return err
		}
	}
	return sql.ErrNoRows
}

func validResultInstruction(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= maxMessageRunes && !strings.ContainsRune(s, 0) && !containsPrivateValue(s)
}

func currentWorkReview(ctx context.Context, tx *sql.Tx, in ReasoningInput) (bool, error) {
	f := in.workResult
	var revision int
	err := tx.QueryRowContext(ctx, "SELECT revision FROM "+in.Message.reviewView()+" WHERE source_key=? AND work=? AND session_id=? AND original_turn=? AND run=?", in.Message.RequestID, f.Work, f.session, f.originalTurn, f.Run).Scan(&revision)
	if err == nil {
		err = f.checkOrigin(ctx, tx, in.privateReplies)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && revision == f.revision, err
}

// Keep a background receipt on the one card it can verify. A Worker next step is evidence.
// Recheck in the very transaction that commits the card and chat response.
func saveResultNext(ctx context.Context, tx *sql.Tx, input ReasoningInput, decision Decision) (Links, error) {
	fact := input.workResult
	if fact == nil || decision.WorkID != fact.Work {
		return Links{}, errors.New("invalid result handoff decision")
	}
	current, err := currentWorkReview(ctx, tx, input)
	if err != nil {
		return Links{}, err
	}
	if !current {
		return Links{WorkID: fact.Work, Disposition: "superseded", Message: "交接已变化，保留原卡现状。"}, nil
	}
	if decision.Kind == ContinueWorkDecision && !input.Message.isScheduledReview() {
		return dispatchResultStage(ctx, tx, input.TurnID, *fact, decision)
	}
	if decision.Kind != UpdateWorkDecision || !validResultInstruction(decision.Instruction) {
		return Links{}, errors.New("invalid result handoff decision")
	}
	if fact.RequestedReview {
		if err := mission.RecordWorkProgress(ctx, tx, fact.Work, strings.TrimSpace(decision.Instruction)); err != nil {
			return Links{}, err
		}
		return Links{WorkID: fact.Work, Disposition: "review_recorded", Message: "已将核对结果记回原工作。"}, nil
	}
	if err := ledger.SaveWorkContinuation(ctx, tx, fact.Work, strings.TrimSpace(decision.Instruction), fact.revision); err != nil {
		return Links{}, err
	}
	return Links{WorkID: fact.Work, Disposition: "handoff_saved", Message: "已将下一步写回原 Work " + fact.Work + "。"}, nil
}
