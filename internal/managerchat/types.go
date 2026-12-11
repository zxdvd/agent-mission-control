// Package managerchat stores the operator's Web Manager conversation and acts
// on reviewed decisions through the existing mission and execution ledgers.
package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

type Reference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type Request struct {
	DetailWorkID        string `json:"detail_work_id,omitempty"`
	AllowDispatch       bool   `json:"allow_dispatch,omitempty"`
	RequirePriorSession bool   `json:"require_prior_session,omitempty"`

	ReplyToTurn            string     `json:"reply_to_turn,omitempty"`
	RequestID              string     `json:"request_id"`
	Text                   string     `json:"text"`
	Focus                  *Reference `json:"focus,omitempty"`
	Profile                string     `json:"profile,omitempty"`
	WorkerProfile          string     `json:"worker_profile,omitempty"`
	ProjectID              string     `json:"project_id,omitempty"`
	CWD                    string     `json:"cwd,omitempty"`
	ModelPreset            string     `json:"model_preset,omitempty"`
	Model                  string     `json:"model,omitempty"`
	ModelEffort            string     `json:"model_effort,omitempty"`
	ModelReason            string     `json:"model_reason,omitempty"`
	ModelRole              string     `json:"model_role,omitempty"`
	ModelLocked            bool       `json:"model_locked,omitempty"`
	Independent            bool       `json:"independent,omitempty"`
	StopDelegationRevision int        `json:"stop_delegation_revision,omitempty"`
	WakeDelegationRevision int        `json:"wake_delegation_revision,omitempty"`
	WakeReviewUntil        string     `json:"wake_review_until,omitempty"`
	ConfirmTurnID          string     `json:"confirm_turn_id,omitempty"`

	origin     string
	secureForm string
}

// A private channel can bind its Worker independently of the Manager model.
// Web requests with one explicit profile retain it for both roles.
func (r Request) executionProfile() string {
	if r.WorkerProfile != "" {
		return r.WorkerProfile
	}
	return r.Profile
}

type storedRequest struct {
	Request
	Origin     string `json:"origin,omitempty"`
	SecureForm string `json:"secure_form,omitempty"`
}

type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (failure Failure) Error() string { return failure.Message }

type Turn struct {
	DisplayReply   string         `json:"display_reply,omitempty"`
	Worker         *workerReceipt `json:"worker,omitempty"`
	ID             string         `json:"id"`
	Sequence       int64          `json:"sequence"`
	RequestID      string         `json:"request_id"`
	Text           string         `json:"text"`
	State          string         `json:"state"`
	Reply          string         `json:"reply,omitempty"`
	Decision       DecisionKind   `json:"decision,omitempty"`
	Disposition    string         `json:"disposition,omitempty"`
	Focus          *Reference     `json:"focus,omitempty"`
	Error          *Failure       `json:"error,omitempty"`
	Action         *ActionReceipt `json:"action,omitempty"`
	ProjectID      string         `json:"project_id,omitempty"`
	ProjectTitle   string         `json:"project_title,omitempty"`
	WorkID         string         `json:"work_id,omitempty"`
	WorkTitle      string         `json:"work_title,omitempty"`
	WorkStatus     string         `json:"work_status,omitempty"`
	RunID          string         `json:"run_id,omitempty"`
	BlockingRunID  string         `json:"blocking_run_id,omitempty"`
	RunStatus      string         `json:"run_status,omitempty"`
	RunSummary     string         `json:"run_summary,omitempty"`
	RunError       string         `json:"run_error,omitempty"`
	RunNeedsReview bool           `json:"run_needs_review,omitempty"`
	CreatedAt      string         `json:"created_at"`
	UpdatedAt      string         `json:"updated_at"`

	DeferredResults   []deferredResult                    `json:"deferred_results,omitempty"`
	ProjectDelegation *execution.ProjectDelegationReceipt `json:"project_delegation,omitempty"`
	ProjectHandoff    *projectHandoff                     `json:"project_handoff,omitempty"`
	ManagerFollowup   *managerFollowup                    `json:"manager_followup,omitempty"`

	ReplyRefs []ActionReference `json:"reply_refs,omitempty"`

	attempt int64
}

// A saved PMC result can differ from the decision proposed by the agent.
type chatReceipt struct {
	ActiveProjectGrant *execution.ProjectGrant `json:"active_project_grant,omitempty"`
	TurnID             string                  `json:"turn_id"`
	Text               string                  `json:"text,omitempty"`
	Reply              string                  `json:"reply,omitempty"`
	Action             *ActionReceipt          `json:"action,omitempty"`
	WorkID             string                  `json:"work_id,omitempty"`
	RunID              string                  `json:"run_id,omitempty"`
	ProjectID          string                  `json:"project_id,omitempty"`
	Focus              *Reference              `json:"focus,omitempty"`
}

type ReasoningInput struct {
	replyWorks           *turnReplyWorks
	ExpressionPreference string          `json:"expression_preference,omitempty"`
	ArtifactForWork      json.RawMessage `json:"artifact_for_work,omitempty"`

	QuotedReply     *chatReceipt `json:"quoted_turn,omitempty"`
	attempt         int64
	failureGrant    *execution.ProjectFailureGrant
	workResult      *workResult
	deferred        *deferredOffers
	privateReplies  PrivateReplies
	historyBefore   int64  // Upper bound for an on-demand Work scope check, including quoted turns.
	workerInput     string // Per-assignment event identity within an originating user turn.
	previousReceipt *chatReceipt
	TurnID          string          `json:"turn_id"`
	Message         Request         `json:"message"`
	History         []Turn          `json:"history,omitempty"`
	CurrentFocus    *Reference      `json:"current_focus,omitempty"`
	CurrentWorkID   string          `json:"current_work_id,omitempty"`
	CurrentRunID    string          `json:"current_run_id,omitempty"`
	Facts           json.RawMessage `json:"facts,omitempty"`
}

type DecisionKind string

const (
	ReplyDecision         DecisionKind = "reply"
	ClarifyDecision       DecisionKind = "clarify"
	HoldDecision          DecisionKind = "hold"
	CreateProjectDecision DecisionKind = "create_project"
	CreateWorkDecision    DecisionKind = "create_work"
	UpdateWorkDecision    DecisionKind = "update_work"
	ContinueWorkDecision  DecisionKind = "continue_work"
	DelegateWorkDecision  DecisionKind = "delegate_work"
	DomainDecision        DecisionKind = "domain_action"
)

type workGroupProposal struct {
	WorkID  string `json:"work_id"`
	GroupID string `json:"group_id"`
}

type Decision struct {
	ReplyWorkIDs            []string `json:"reply_work_ids,omitempty"`
	replyRefs               []ActionReference
	RetainStageIDs          []string           `json:"retain_stage_ids,omitempty"`
	ProjectDelegationChange string             `json:"project_delegation_change,omitempty"`
	ResumeStageIDs          []string           `json:"resume_stage_ids,omitempty"`
	Assignments             []workerAssignment `json:"assignments,omitempty"`
	FollowupStages          []workerStage      `json:"followup_stages,omitempty"`
	StageID                 string             `json:"stage_id,omitempty"`

	GroupProposal         *workGroupProposal `json:"group_proposal,omitempty"`
	cardOnlyClarification bool

	RequirePriorSession bool `json:"require_prior_session,omitempty"`

	Kind         DecisionKind      `json:"kind"`
	Reply        string            `json:"reply"`
	WorkID       string            `json:"work_id,omitempty"`
	Title        string            `json:"title,omitempty"`
	Outcome      string            `json:"outcome,omitempty"`
	Instruction  string            `json:"instruction,omitempty"`
	Resume       bool              `json:"resume,omitempty"`
	ChangeModel  bool              `json:"change_model,omitempty"`
	ModelPreset  string            `json:"model_preset,omitempty"`
	ModelRole    string            `json:"model_role,omitempty"`
	Model        string            `json:"model,omitempty"`
	ModelEffort  string            `json:"model_effort,omitempty"`
	ModelReason  string            `json:"model_reason,omitempty"`
	Operation    *managerops.Input `json:"-"`
	projectDraft json.RawMessage

	artifactWorkDraft json.RawMessage
}

type Links struct {
	Clarify       bool
	ProjectID     string
	WorkID        string
	WorkTitle     string
	RunID         string
	BlockingRunID string
	Disposition   string
	Message       string
}

type Reasoner interface {
	Decide(context.Context, ReasoningInput) (Decision, error)
}

// OriginReader can check the original binding in the same transaction as a Work write.
type OriginReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// PrivateReplies resolves a reply only through the original bound private inbox row.
type PrivateReplies interface {
	AllowsReply(context.Context, OriginReader, string) (bool, error)
	QueueReply(context.Context, *sql.Tx, string, string) error
	DeliverReply(context.Context, string) (string, error)
}

type Config struct {
	PrivateReplies        PrivateReplies
	GlobalACP             bool // Use the persistent DSH conversation for interactive global turns.
	ExpressionPreferences func() string
	Reasoner              Reasoner
	ResolveFocus          func(context.Context, *sql.DB, Request, *Reference) (*Reference, error)
	LoadFacts             func(context.Context, *sql.DB, ReasoningInput) (json.RawMessage, error)
	ApplyAction           func(context.Context, *sql.Tx, ReasoningInput, Decision) (Links, error)
	Hold                  bool
}
