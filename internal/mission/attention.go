package mission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// The user-facing actor label can be supplied by a caller. Keep a separate
// server attribution only for questions actually opened by a project owner.
const ProjectAttentionOriginMigration = `-- +goose Up
ALTER TABLE attentions ADD COLUMN opened_by_run TEXT REFERENCES runs(id) ON DELETE SET NULL;
CREATE INDEX project_attention_opened_by_run ON attentions(opened_by_run) WHERE opened_by_run IS NOT NULL;
`

type attentionEdit struct {
	TargetType       *string   `json:"target_type"`
	TargetID         *string   `json:"target_id"`
	Question         *string   `json:"question"`
	Context          *string   `json:"context"`
	Recommendation   *string   `json:"recommendation"`
	Impact           *string   `json:"impact"`
	State            *string   `json:"state"`
	Answer           *string   `json:"answer"`
	Reason           *string   `json:"reason"`
	EvidenceRefs     *[]string `json:"evidence_refs"`
	Actor            string    `json:"actor"`
	ExpectedRevision int64     `json:"expected_revision"`
}

func (s store) listAttentions(w http.ResponseWriter, r *http.Request) {
	s.list(w, r, "attentions", []string{"state", "target_type", "target_id", "actor"}, []string{"question", "context", "answer"}, "")
}

func (s store) createAttention(w http.ResponseWriter, r *http.Request) {
	var edit attentionEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusCreated, func(ctx context.Context, tx *sql.Tx) (record, error) {
		identity, err := identityFor(r, tx, edit.Actor)
		if err != nil {
			return nil, err
		}
		defaults := record{
			"id": platform.ID("AT"), "target_type": identity.targetType, "target_id": identity.targetID,
			"question": "", "context": "", "recommendation": "", "impact": "", "state": "open", "answer": "",
			"reason": "", "evidence_refs": []string{}, "actor": identity.actor, "resolved_at": nil,
		}
		item := merged(defaults, edit.fields(defaults))
		if item["state"] != "open" {
			return nil, bad("Create an open attention question before recording a decision")
		}
		if err := validateAttention(ctx, tx, item); err != nil {
			return nil, err
		}
		if identity.role == "manager" {
			owns, err := execution.IsProjectOwnerRun(ctx, tx, identity.runID)
			if err != nil {
				return nil, err
			}
			if owns {
				item["opened_by_run"] = identity.runID
			}
		}
		return add(platform.WithActor(ctx, identity.actor), tx, "attentions", "attention.opened", item["question"].(string), item)
	})
}

func (s store) patchAttention(w http.ResponseWriter, r *http.Request) {
	var edit attentionEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		current, err := get(ctx, tx, "attentions", chi.URLParam(r, "id"))
		if err != nil {
			return nil, err
		}
		identity, err := identityFor(r, tx, edit.Actor)
		if err != nil {
			return nil, err
		}
		result, _, err := saveAttention(ctx, tx, current, edit, identity)
		return result, err
	})
}

func (e attentionEdit) fields(current record) record {
	fields := stringsChanged(current, map[string]*string{
		"target_type": e.TargetType, "target_id": e.TargetID, "question": e.Question, "context": e.Context,
		"recommendation": e.Recommendation, "impact": e.Impact, "state": e.State, "answer": e.Answer, "reason": e.Reason,
	})
	if e.EvidenceRefs != nil {
		refs := dedupe(*e.EvidenceRefs)
		if !slices.Equal(refs, current["evidence_refs"].([]string)) {
			fields["evidence_refs"] = refs
		}
	}
	if e.State != nil && *e.State != current["state"] {
		switch *e.State {
		case "open":
			change(fields, current, "answer", "")
			change(fields, current, "reason", "")
			fields["resolved_at"] = nil
		case "resolved":
			change(fields, current, "reason", "")
			fields["resolved_at"] = now()
		case "withdrawn":
			change(fields, current, "answer", "")
			fields["resolved_at"] = now()
		}
	}
	return fields
}

func validateAttention(ctx context.Context, tx *sql.Tx, item record) error {
	if strings.TrimSpace(item["question"].(string)) == "" {
		return bad("question is required")
	}
	state := item["state"].(string)
	answer, reason := strings.TrimSpace(item["answer"].(string)), strings.TrimSpace(item["reason"].(string))
	switch state {
	case "open":
		if answer != "" || reason != "" {
			return bad("An open question has no answer or withdrawal reason")
		}
	case "resolved":
		if answer == "" || reason != "" {
			return bad("A resolved question requires an answer")
		}
	case "withdrawn":
		if reason == "" || answer != "" {
			return bad("A withdrawn question requires a reason")
		}
	default:
		return bad("state must be open, resolved, or withdrawn")
	}
	if err := validateTarget(ctx, tx, item); err != nil {
		return err
	}
	return validateEvidence(ctx, tx, item["evidence_refs"].([]string))
}

func saveAttention(ctx context.Context, tx *sql.Tx, current record, edit attentionEdit, identity identity) (record, record, error) {
	if err := checkRevision(current, edit.ExpectedRevision); err != nil {
		return nil, nil, err
	}
	ctx = platform.WithActor(ctx, identity.actor)
	fields := edit.fields(current)
	item := merged(current, fields)
	if err := validateAttention(ctx, tx, item); err != nil {
		return nil, nil, err
	}
	keepCanonicalTarget(fields, current, item)
	if len(fields) == 0 {
		return current, nil, nil
	}
	if identity.actor != "" {
		fields["actor"] = identity.actor
	}
	state := item["state"].(string)
	terminalChange := state != "open" && (fields["state"] != nil || fields["answer"] != nil || fields["reason"] != nil || fields["evidence_refs"] != nil)
	action := "attention.updated"
	if terminalChange {
		action = ""
	} else if fields["state"] == "open" {
		action = "attention.reopened"
	}
	result, err := amend(ctx, tx, "attentions", action, item["question"].(string), current, fields)
	if err != nil || !terminalChange {
		return result, nil, err
	}
	decisionText := item["answer"].(string)
	if state == "withdrawn" {
		decisionText = item["reason"].(string)
	}
	decision, err := addUpdate(ctx, tx, updateInput{
		TargetType: "attention", TargetID: result["id"].(string), Kind: "decision",
		Summary: decisionText, EvidenceRefs: item["evidence_refs"].([]string),
	}, identity)
	return result, decision, err
}

type decisionInput struct {
	AttentionID      string   `json:"attention_id"`
	ExpectedRevision int64    `json:"expected_revision"`
	State            string   `json:"state"`
	Answer           string   `json:"answer"`
	Reason           string   `json:"reason"`
	EvidenceRefs     []string `json:"evidence_refs"`
}

type decisionBatch struct {
	RequestID string          `json:"request_id"`
	Actor     string          `json:"actor"`
	Decisions []decisionInput `json:"decisions"`
	Updates   []updateInput   `json:"updates"`
}

func (s store) recordDecisions(w http.ResponseWriter, r *http.Request) {
	var input decisionBatch
	if !platform.Decode(w, r, &input) {
		return
	}
	if count := len(input.Decisions) + len(input.Updates); count < 1 || count > 100 {
		fail(w, bad("A batch must contain 1 to 100 decisions and updates in total"))
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		identity, err := identityFor(r, tx, input.Actor)
		if err != nil {
			return nil, err
		}
		input.Actor = identity.actor
		return saveDecisionBatch(ctx, tx, input, identity)
	})
}

func saveDecisionBatch(ctx context.Context, tx *sql.Tx, input decisionBatch, identity identity) (record, error) {
	fingerprint, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	if input.RequestID != "" {
		prior, exists, err := lookupReceipt(ctx, tx, input.RequestID, string(fingerprint))
		if err != nil || exists {
			return prior, err
		}
	}
	decisions, err := applyDecisions(ctx, tx, input.Decisions, identity)
	if err != nil {
		return nil, err
	}
	updates := make([]record, 0, len(input.Updates))
	for i, update := range input.Updates {
		actor := identity
		if actor.runID == "" && update.Actor != "" {
			actor.actor = update.Actor
		}
		item, err := addUpdate(ctx, tx, update, actor)
		if err != nil {
			return nil, fmt.Errorf("updates[%d]: %w", i, err)
		}
		updates = append(updates, item)
	}
	result := record{"decisions": decisions, "updates": updates, "atomic": true}
	if input.RequestID != "" {
		result["request_id"] = input.RequestID
		encoded, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO decision_receipts(request_id,fingerprint,response) VALUES(?,?,?)", input.RequestID, string(fingerprint), string(encoded))
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func lookupReceipt(ctx context.Context, tx *sql.Tx, requestID, fingerprint string) (record, bool, error) {
	var stored, response string
	err := tx.QueryRowContext(ctx, "SELECT fingerprint,response FROM decision_receipts WHERE request_id=?", requestID).Scan(&stored, &response)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if stored != fingerprint {
		return nil, true, conflict("request_id_conflict", "request_id has already been used for a different batch", nil)
	}
	var result record
	err = json.Unmarshal([]byte(response), &result)
	return result, true, err
}

func applyDecisions(ctx context.Context, tx *sql.Tx, inputs []decisionInput, identity identity) ([]record, error) {
	decisions := make([]record, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for i, input := range inputs {
		result, err := applyDecision(ctx, tx, input, identity, seen)
		if err != nil {
			return nil, fmt.Errorf("decisions[%d] (%s): %w", i, input.AttentionID, err)
		}
		seen[input.AttentionID] = true
		decisions = append(decisions, result)
	}
	return decisions, nil
}

func applyDecision(ctx context.Context, tx *sql.Tx, input decisionInput, identity identity, seen map[string]bool) (record, error) {
	if input.AttentionID == "" || seen[input.AttentionID] {
		return nil, bad("attention_id must identify a different question in each decision")
	}
	if !oneOf(input.State, "resolved", "withdrawn") {
		return nil, bad("A decision state must be resolved or withdrawn")
	}
	if (input.State == "resolved" && input.Reason != "") || (input.State == "withdrawn" && input.Answer != "") {
		return nil, bad("Use answer for a resolution and reason for a withdrawal")
	}
	current, err := get(ctx, tx, "attentions", input.AttentionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing()
	}
	if err != nil {
		return nil, err
	}
	if err := checkRevision(current, input.ExpectedRevision); err != nil {
		return nil, err
	}
	if current["state"] != "open" {
		return nil, conflict("attention_closed", "This question is already closed", current)
	}
	edit := attentionEdit{State: &input.State, Answer: &input.Answer, Reason: &input.Reason, ExpectedRevision: input.ExpectedRevision}
	if input.EvidenceRefs != nil {
		edit.EvidenceRefs = &input.EvidenceRefs
	}
	result, decision, err := saveAttention(ctx, tx, current, edit, identity)
	if err != nil {
		return nil, err
	}
	if decision != nil {
		result["decision_update_id"] = decision["id"]
	}
	return result, nil
}

// AnswerOpenQuestion records a quoted answer only while the displayed revision is current.
func AnswerOpenQuestion(ctx context.Context, tx *sql.Tx, id string, revision int64, answer string) (bool, error) {
	current, err := get(ctx, tx, "attentions", id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current["state"] != "open" || current["revision"] != revision {
		return false, nil
	}
	resolved := "resolved"
	_, _, err = saveAttention(ctx, tx, current, attentionEdit{State: &resolved, Answer: &answer, ExpectedRevision: revision}, identity{actor: "feishu"})
	return err == nil, err
}
