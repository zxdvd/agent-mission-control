// Package managerchat stores the operator's Web Manager conversation and acts
// on reviewed decisions through the existing Work and Run ledger.
package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
)

type Reference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type Request struct {
	RequestID   string     `json:"request_id"`
	Text        string     `json:"text"`
	Focus       *Reference `json:"focus,omitempty"`
	Profile     string     `json:"profile,omitempty"`
	ProjectID   string     `json:"project_id,omitempty"`
	CWD         string     `json:"cwd,omitempty"`
	ModelPreset string     `json:"model_preset,omitempty"`
	Model       string     `json:"model,omitempty"`
	ModelEffort string     `json:"model_effort,omitempty"`
	ModelReason string     `json:"model_reason,omitempty"`
	ModelRole   string     `json:"model_role,omitempty"`
	ModelLocked bool       `json:"model_locked,omitempty"`
	Independent bool       `json:"independent,omitempty"`
}

type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (failure Failure) Error() string { return failure.Message }

type Turn struct {
	ID             string       `json:"id"`
	Sequence       int64        `json:"sequence"`
	RequestID      string       `json:"request_id"`
	Text           string       `json:"text"`
	State          string       `json:"state"`
	Reply          string       `json:"reply,omitempty"`
	Decision       DecisionKind `json:"decision,omitempty"`
	Disposition    string       `json:"disposition,omitempty"`
	Focus          *Reference   `json:"focus,omitempty"`
	Error          *Failure     `json:"error,omitempty"`
	WorkID         string       `json:"work_id,omitempty"`
	WorkTitle      string       `json:"work_title,omitempty"`
	WorkStatus     string       `json:"work_status,omitempty"`
	RunID          string       `json:"run_id,omitempty"`
	BlockingRunID  string       `json:"blocking_run_id,omitempty"`
	RunStatus      string       `json:"run_status,omitempty"`
	RunSummary     string       `json:"run_summary,omitempty"`
	RunError       string       `json:"run_error,omitempty"`
	RunNeedsReview bool         `json:"run_needs_review,omitempty"`
	CreatedAt      string       `json:"created_at"`
	UpdatedAt      string       `json:"updated_at"`

	attempt int64
}

type ReasoningInput struct {
	TurnID        string          `json:"turn_id"`
	Message       Request         `json:"message"`
	History       []Turn          `json:"history"`
	CurrentFocus  *Reference      `json:"current_focus,omitempty"`
	CurrentWorkID string          `json:"current_work_id,omitempty"`
	CurrentRunID  string          `json:"current_run_id,omitempty"`
	Facts         json.RawMessage `json:"facts,omitempty"`
}

type DecisionKind string

const (
	ReplyDecision        DecisionKind = "reply"
	ClarifyDecision      DecisionKind = "clarify"
	HoldDecision         DecisionKind = "hold"
	CreateWorkDecision   DecisionKind = "create_work"
	UpdateWorkDecision   DecisionKind = "update_work"
	ContinueWorkDecision DecisionKind = "continue_work"
)

type Decision struct {
	Kind        DecisionKind `json:"kind"`
	Reply       string       `json:"reply"`
	WorkID      string       `json:"work_id,omitempty"`
	Title       string       `json:"title,omitempty"`
	Outcome     string       `json:"outcome,omitempty"`
	Instruction string       `json:"instruction,omitempty"`
	Resume      bool         `json:"resume,omitempty"`
	ChangeModel bool         `json:"change_model,omitempty"`
	ModelPreset string       `json:"model_preset,omitempty"`
	Model       string       `json:"model,omitempty"`
	ModelEffort string       `json:"model_effort,omitempty"`
	ModelReason string       `json:"model_reason,omitempty"`
}

type Links struct {
	WorkID        string
	RunID         string
	BlockingRunID string
	Disposition   string
	Message       string
}

type Reasoner interface {
	Decide(context.Context, ReasoningInput) (Decision, error)
}

type Config struct {
	Reasoner     Reasoner
	ResolveFocus func(context.Context, *sql.DB, Request, *Reference) (*Reference, error)
	LoadFacts    func(context.Context, *sql.DB, ReasoningInput) (json.RawMessage, error)
	ApplyAction  func(context.Context, *sql.Tx, ReasoningInput, Decision) (Links, error)
	Hold         bool
}
