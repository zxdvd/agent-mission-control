package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/executionchannel"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const Header = "X-PMC-Execution-Context"

var (
	ErrExecutionContext      = errors.New("a valid execution context is required")
	ErrStaleExecutionContext = errors.New("execution context belongs to an inactive attempt")
)

type Dispatch struct {
	TargetKind  string `json:"target_kind,omitempty"`
	Target      string `json:"target,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
	Role        string `json:"role,omitempty"`
	Profile     string `json:"profile,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	CWD         string `json:"cwd,omitempty"`
	Urgent      bool   `json:"urgent,omitempty"`
	RequestID   string `json:"request_id,omitempty"`
	Independent bool   `json:"independent,omitempty"`
	modelRequest
	model *ModelSelection

	ReviewUntil     string `json:"review_until,omitempty"`
	OngoingProject  bool   `json:"ongoing_project,omitempty"`
	ReturnToManager bool   `json:"return_to_manager,omitempty"`
}

type Run struct {
	LocationReason string       `json:"location_reason,omitempty"`
	WorkID         string       `json:"work_id,omitempty"`
	Waiting        *QueueStatus `json:"waiting,omitempty"`
	ID             string       `json:"id"`
	Dispatch
	ModelSelection           *ModelSelection `json:"model_selection,omitempty"`
	Status                   string          `json:"status"`
	Error                    string          `json:"error,omitempty"`
	Attach                   string          `json:"attach,omitempty"`
	ExecutionRef             string          `json:"execution_ref,omitempty"`
	ExecutionHost            string          `json:"execution_host,omitempty"`
	Attempt                  int             `json:"attempt"`
	Checkpoint               json.RawMessage `json:"checkpoint,omitempty"`
	HistoricalReview         *RunReview      `json:"historical_review,omitempty"`
	HandoffSchedule          string          `json:"handoff_schedule_id,omitempty"`
	HandoffPending           string          `json:"handoff_pending_id,omitempty"`
	NeedsReview              bool            `json:"needs_review"`
	RetryableParkedInputs    int             `json:"retryable_parked_inputs,omitempty"`
	RequeuedInputs           *int            `json:"requeued_inputs,omitempty"`
	ManualHold               bool            `json:"manual_hold"`
	RequestedAt              string          `json:"requested_at,omitempty"`
	SubmittedAt              string          `json:"submitted_at,omitempty"`
	StartedAt                string          `json:"started_at,omitempty"`
	EndedAt                  string          `json:"ended_at,omitempty"`
	CreatedAt                string          `json:"created_at"`
	UpdatedAt                string          `json:"updated_at"`
	scope, slot, contextHash string
}

// codexUsage contains only counters reported on the current attempt's stdout.
type codexUsage struct {
	Input     *uint64 `json:"input_tokens,omitempty"`
	Cached    *uint64 `json:"cached_input_tokens,omitempty"`
	Output    *uint64 `json:"output_tokens,omitempty"`
	Reasoning *uint64 `json:"reasoning_output_tokens,omitempty"`
}

func (u codexUsage) valid() bool {
	known := false
	for _, count := range []*uint64{u.Input, u.Cached, u.Output, u.Reasoning} {
		if count != nil {
			if *count > (1<<53)-1 { // Keep counts exact for JSON clients.
				return false
			}
			known = true
		}
	}
	return known && !exceeds(u.Cached, u.Input) && !exceeds(u.Reasoning, u.Output)
}

func exceeds(part, total *uint64) bool {
	return part != nil && total != nil && *part > *total
}

type Pending struct {
	Historical     bool         `json:"historical,omitempty"`
	Waiting        *QueueStatus `json:"waiting,omitempty"`
	dispatch       Dispatch
	scope          string
	retired        bool
	ID             string          `json:"id"`
	EventID        string          `json:"event_id"`
	Kind           string          `json:"kind"`
	SourceKey      string          `json:"source_key"`
	ArtifactID     string          `json:"artifact_id,omitempty"`
	Payload        json.RawMessage `json:"payload"`
	TargetKind     string          `json:"target_kind,omitempty"`
	Target         string          `json:"target,omitempty"`
	ScheduleID     string          `json:"schedule_id,omitempty"`
	State          string          `json:"state"`
	ObservedAt     string          `json:"observed_at"`
	CreatedAt      string          `json:"created_at"`
	ModelSelection *ModelSelection `json:"model_selection,omitempty"`
}

type Event struct {
	ID         string          `json:"id"`
	SourceKey  string          `json:"source_key"`
	Kind       string          `json:"kind"`
	ArtifactID string          `json:"artifact_id,omitempty"`
	Payload    json.RawMessage `json:"payload"`
	Actionable bool            `json:"actionable"`
	ObservedAt string          `json:"observed_at"`
}

type Session struct {
	ID        string `json:"id"`
	Harness   string `json:"harness"`
	Host      string `json:"host"`
	CWD       string `json:"cwd"`
	NativeID  string `json:"native_id,omitempty"`
	Profile   string `json:"profile"`
	StoreRef  string `json:"store_ref,omitempty"`
	Paused    bool   `json:"paused"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type checkpoint struct {
	Summary      string   `json:"summary"`
	Next         *string  `json:"next,omitempty"`
	WorkFollowup string   `json:"work_followup,omitempty"`
	After        string   `json:"after,omitempty"`
	Immediate    bool     `json:"immediate,omitempty"`
	Unprocessed  []string `json:"unprocessed,omitempty"`
	Replace      bool     `json:"replace,omitempty"`

	ReadyWork          string `json:"ready_work,omitempty"`
	ReviewPurpose      string `json:"review_purpose,omitempty"`
	ReviewWork         string `json:"review_work,omitempty"`
	ProjectDisposition string `json:"project_disposition,omitempty"`
	CheckDelegations   bool   `json:"check_delegations,omitempty"`
}

const timestamp = "2006-01-02T15:04:05.000000000Z"

func stamp(t time.Time) string { return t.UTC().Format(timestamp) }
func nowStamp() string         { return stamp(time.Now()) }

type scanner interface{ Scan(...any) error }

var runColumns = `id,target_kind,target,scope,role,profile,session_id,prompt,cwd,urgent,status,error,execution_ref,execution_host,attempt,context_hash,checkpoint,handoff_schedule,handoff_pending,slot,needs_review,manual_hold,requested_at,submitted_at,started_at,ended_at,created_at,updated_at,project_id,model_selection,` + platform.RunLocationSQL("runs")

func scanRun(s scanner) (Run, error) {
	var r Run
	var cp, model string
	err := s.Scan(&r.ID, &r.TargetKind, &r.Target, &r.scope, &r.Role, &r.Profile, &r.SessionID, &r.Prompt, &r.CWD, &r.Urgent, &r.Status, &r.Error, &r.ExecutionRef, &r.ExecutionHost, &r.Attempt, &r.contextHash, &cp, &r.HandoffSchedule, &r.HandoffPending, &r.slot, &r.NeedsReview, &r.ManualHold, &r.RequestedAt, &r.SubmittedAt, &r.StartedAt, &r.EndedAt, &r.CreatedAt, &r.UpdatedAt, &r.ProjectID, &model, &r.LocationReason)
	if err != nil {
		return r, err
	}
	r.model, err = parseModelSelection(model)
	r.ModelSelection = r.model
	r.Checkpoint = json.RawMessage(cp)
	r.Independent = isIndependentManagerScope(r.scope)
	if r.LocationReason == "" {
		r.Attach = attach(r)
	}
	if strings.HasPrefix(r.scope, "work:") {
		r.WorkID = strings.TrimPrefix(r.scope, "work:")
	} else if r.TargetKind == "work" {
		r.WorkID = r.Target
	}
	return r, err
}

const sessionColumns = `id,harness,host,cwd,native_id,profile,store_ref,paused,created_at,updated_at`

func scanSession(s scanner) (Session, error) {
	var x Session
	err := s.Scan(&x.ID, &x.Harness, &x.Host, &x.CWD, &x.NativeID, &x.Profile, &x.StoreRef, &x.Paused, &x.CreatedAt, &x.UpdatedAt)
	return x, err
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func getRun(ctx context.Context, q queryer, id string) (Run, error) {
	return scanRun(q.QueryRowContext(ctx, "SELECT "+runColumns+" FROM runs WHERE id=?", id))
}

func getSession(ctx context.Context, q queryer, id string) (Session, error) {
	return scanSession(q.QueryRowContext(ctx, "SELECT "+sessionColumns+" FROM sessions WHERE id=?", id))
}

func hashToken(token string) string {
	return executionchannel.ContextHash(token)
}

func lookupContext(ctx context.Context, q queryer, token string) (Run, string, error) {
	if len(token) != 64 {
		return Run{}, "", ErrExecutionContext
	}
	hash := hashToken(token)
	var id string
	if err := q.QueryRowContext(ctx, "SELECT run_id FROM run_contexts WHERE hash=?", hash).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrExecutionContext
		}
		return Run{}, "", err
	}
	r, err := getRun(ctx, q, id)
	if err == nil && strings.HasPrefix(r.scope, projectGrantScope) {
		var revoked bool
		err = q.QueryRowContext(ctx, "SELECT revoked FROM run_contexts WHERE hash=?", hash).Scan(&revoked)
		if err == nil && revoked {
			return r, hash, ErrStaleExecutionContext
		}
	}
	return r, hash, err
}

func activeContext(r Run, hash string) bool {
	return hash == r.contextHash && (r.Status == "starting" || r.Status == "running")
}

// Resolve associates an authenticated machine request with its original live attempt.
func Resolve(ctx context.Context, db *sql.DB, token string) (Run, error) {
	r, hash, err := lookupContext(ctx, db, token)
	if err == nil && !activeContext(r, hash) {
		err = ErrStaleExecutionContext
	}
	return r, err
}

// ContextRevoked reports whether steering explicitly withdrew this issued
// credential. The receipt survives retries, including new attempts of the Run.
func ContextRevoked(ctx context.Context, db *sql.DB, token string) (bool, error) {
	var revoked bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM run_contexts WHERE hash=? AND revoked=1)", hashToken(token)).Scan(&revoked)
	return revoked, err
}

type rejection struct {
	status        int
	code, message string
}

func (e rejection) Error() string                   { return e.message }
func reject(status int, code, message string) error { return rejection{status, code, message} }
func invalid(message string) error                  { return reject(400, "invalid_request", message) }
func conflict(message string) error                 { return reject(409, "conflict", message) }
func missing(message string) error                  { return reject(404, "not_found", message) }

func scopeFor(kind, id string) string { return kind + ":" + id }

func normalizeDispatch(ctx context.Context, tx *sql.Tx, d *Dispatch, allowInactive bool) error {
	d.Target = strings.TrimSpace(d.Target)
	if d.Independent && ((d.TargetKind != "manager" && !(d.TargetKind == "" && d.Role == "manager")) || d.SessionID != "") {
		return invalid("independent execution requires a manager target and a fresh session")
	}
	if d.Role == "" {
		d.Role = "worker"
	}
	if d.Role == "work" {
		d.Role = "worker"
	}
	if d.Role != "worker" && d.Role != "manager" {
		return invalid("role must be worker or manager")
	}
	switch d.TargetKind {
	case "":
		if d.Target != "" {
			return invalid("target_kind is required with target")
		}
		if d.Role == "manager" {
			d.TargetKind, d.Target = "manager", "default"
		}
	case "manager":
		d.Role = "manager"
		if d.Target == "" {
			d.Target = "default"
		}
	case "work":
		var state, profile string
		err := tx.QueryRowContext(ctx, "SELECT status,runtime_binding FROM work_items WHERE id=?", d.Target).Scan(&state, &profile)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("work item not found")
		}
		if err != nil {
			return err
		}
		if !allowInactive && (state == "paused" || state == "cancelled" || state == "done") {
			return conflict("work item is inactive")
		}
		if d.Profile == "" {
			d.Profile = profile
		}
	case "artifact":
		if canonical, err := scanString(tx.QueryRowContext(ctx, "SELECT artifact_id FROM artifact_redirects WHERE id=?", d.Target)); err == nil {
			d.Target = canonical
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var hidden bool
		var profile string
		err := tx.QueryRowContext(ctx, "SELECT hidden,runtime_binding FROM artifacts WHERE id=?", d.Target).Scan(&hidden, &profile)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("artifact not found")
		}
		if err != nil {
			return err
		}
		if !allowInactive && hidden {
			return conflict("artifact is hidden")
		}
		if d.Profile == "" {
			d.Profile = profile
		}
	case "mission":
		var existing string
		err := tx.QueryRowContext(ctx, "SELECT id FROM missions WHERE id=?", d.Target).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("mission not found")
		}
		if err != nil {
			return err
		}
	default:
		return invalid("target_kind must be work, artifact, mission or manager")
	}
	d.ProjectID = strings.TrimSpace(d.ProjectID)
	if d.ProjectID != "" && d.TargetKind != "manager" {
		return invalid("project_id is only valid for Manager dispatches")
	}
	if d.SessionID != "" {
		s, err := getSession(ctx, tx, d.SessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("session not found")
		}
		if err != nil {
			return err
		}
		if d.Profile == "" {
			d.Profile = s.Profile
		}
		if d.CWD == "" {
			d.CWD = s.CWD
		}
		if d.CWD != s.CWD || d.Profile != s.Profile {
			return conflict("session profile and working directory must match")
		}
		if err := validateSessionProject(ctx, tx, *d); err != nil {
			return err
		}
	}
	if d.Profile == platform.MergeCheckProfile {
		return invalid("the read-only GitLab merge check requires a merge wait")
	}
	if strings.ContainsAny(d.CWD, "\r\n\x00") {
		return invalid("invalid working directory")
	}
	return nil
}

func dispatchScope(ctx context.Context, tx *sql.Tx, d Dispatch, independent string) (string, error) {
	if d.Independent {
		return independentManagerScope + independent, nil
	}
	if d.TargetKind == "" {
		return scopeFor("independent", independent), nil
	}
	if d.TargetKind == "artifact" {
		var mode, kind, target string
		err := tx.QueryRowContext(ctx, "SELECT management_mode,primary_followup_kind,primary_followup_ref FROM artifacts WHERE id=?", d.Target).Scan(&mode, &kind, &target)
		if err != nil {
			return "", err
		}
		if mode == "managed" && kind == "work" && target != "" {
			return scopeFor(kind, target), nil
		}
	}
	return scopeFor(d.TargetKind, d.Target), nil
}

func scanList[T any](ctx context.Context, q queryer, query string, scan func(scanner) (T, error), args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func record[T any](ctx context.Context, db *sql.DB, f func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	v, err := f(tx)
	if err != nil {
		return zero, err
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return v, nil
}

func errorInfo(err error) (int, string, string) {
	var e rejection
	switch {
	case errors.As(err, &e):
		return e.status, e.code, e.message
	case errors.Is(err, ErrExecutionContext):
		return 401, "execution_context_required", err.Error()
	case errors.Is(err, ErrStaleExecutionContext):
		return 409, "stale_execution_context", err.Error()
	case errors.Is(err, sql.ErrNoRows):
		return 404, "not_found", "record not found"
	default:
		return 500, "execution_store_error", "execution storage operation failed"
	}
}

// Queue compatibility uses the concrete defaults of a request. An explicit
// session must match; a request without a session can reuse compatible history.
const runBindingSQL = `role=? AND project_id=? AND model_selection=?
    AND COALESCE(NULLIF(profile,''),CASE WHEN role='manager' THEN 'dsh' ELSE 'codex' END)=?
    AND COALESCE(NULLIF(cwd,''),?)=?
    AND (?='' OR session_id=?)`

func bindingArgs(d Dispatch, defaultCWD string) []any {
	return []any{d.Role, d.ProjectID, modelSelectionJSON(d.model), roleProfile(d), defaultCWD, effectiveCWD(d.CWD, defaultCWD), d.SessionID, d.SessionID}
}

func effectiveCWD(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func roleProfile(d Dispatch) string {
	if d.Profile != "" {
		return d.Profile
	}
	if d.Role == "manager" {
		return "dsh"
	}
	return "codex"
}

func marshal(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprint("marshal execution model: ", err))
	}
	return string(data)
}
