package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const (
	contextReferenceLimit = 8
	contextWorkLimit      = 4
	contextArtifactLimit  = 5
	contextRunLimit       = 6
	contextEvidenceLimit  = 6
)

const contextIDPattern = `(?:A|W|R|V)[_-][A-Za-z0-9][A-Za-z0-9_-]{0,95}`

var contextLocators = regexp.MustCompile(`https?://[^\s\p{Z}<>"'，。！？；、）】]+|\b` + contextIDPattern + `\b`)
var contextFullID = regexp.MustCompile(`^` + contextIDPattern + `$`)
var shortWorkLinkID = regexp.MustCompile(`^W_[0-9a-f]{16}$`)

// An explicit reference-only qualifier applies to the read, including any ID
// or link in it. The operand remains available in facts and the action receipt.
var comparisonRead = regexp.MustCompile(`(?i)` +
	`(?:[作做](?:为|个)?|[仅只]供|用[作于]|[仅只](?:是|做)?|只读)(?:对照|对比|比较|参[考照])` +
	`|(?:别|不要|不)切换(?:当前|原来)?(?:工作|卡片|焦点)|(?:仍|继续)留在(?:原卡|当前这张)` +
	`|\b(?:for (?:comparison|reference)|as a (?:comparison|reference)|keep (?:the |my )?(?:current|original) (?:work|card|focus))\b`)

var contextEntityKinds = map[byte]string{'A': "artifact", 'W': "work", 'R': "run", 'V': "verification"}

type factQueries interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func canonicalReference(ctx context.Context, q factQueries, ref Reference) (Reference, error) {
	if !slices.Contains(browserDetailKinds, ref.Kind) || ref.ID == "" || len(ref.ID) > 96 {
		return Reference{}, sql.ErrNoRows
	}
	if ref.Kind == "mission" {
		var kind string
		err := q.QueryRowContext(ctx, `SELECT id,kind FROM missions WHERE id=?`, ref.ID).Scan(&ref.ID, &kind)
		if kind == "project" {
			ref.Kind = kind
		}
		return ref, err
	}
	record := domainRecords[ref.Kind]
	args := []any{ref.ID}
	statement := "SELECT id FROM " + record.table + " WHERE id=?" + record.condition
	if ref.Kind == "artifact" {
		statement += " UNION ALL SELECT artifact_id FROM artifact_redirects WHERE id=? LIMIT 1"
		args = append(args, ref.ID)
	}
	err := q.QueryRowContext(ctx, statement, args...).Scan(&ref.ID)
	return ref, err
}

type messageReferences struct {
	Found       []Reference `json:"found,omitempty"`
	Missing     []Reference `json:"unresolved_ids,omitempty"`
	UnknownURLs int         `json:"unresolved_url_count,omitempty"`
}

func readMessageReferences(ctx context.Context, q factQueries, message string) (messageReferences, error) {
	var result messageReferences
	for _, token := range contextLocators.FindAllString(message, contextReferenceLimit) {
		var candidate Reference
		if strings.HasPrefix(token, "http") {
			locator := strings.TrimRight(token, ".,!?;:)]}")
			id, err := ledger.ResolveArtifactURI(ctx, q, locator)
			if err == nil {
				result.Found = addReference(result.Found, Reference{Kind: "artifact", ID: id})
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return result, err
			}
			candidate = workspaceLinkReference(locator)
			if candidate.ID == "" {
				result.UnknownURLs++
				continue
			}
		} else {
			candidate = Reference{Kind: contextEntityKinds[token[0]], ID: token}
		}
		ref, err := canonicalReference(ctx, q, candidate)
		switch {
		case err == nil:
			result.Found = addReference(result.Found, ref)
		case errors.Is(err, sql.ErrNoRows):
			result.Missing = addReference(result.Missing, candidate)
		default:
			return result, err
		}
	}
	return result, nil
}

func workspaceLinkReference(locator string) Reference {
	u, err := url.Parse(locator)
	if err != nil || u.User != nil {
		return Reference{}
	}
	route, _, _ := strings.Cut(strings.TrimPrefix(u.Fragment, "/"), "?")
	parts := strings.Split(route, "/")
	if len(parts) == 2 && parts[0] == "work" && shortWorkLinkID.MatchString(parts[1]) {
		return Reference{Kind: "work", ID: parts[1]}
	}
	if len(parts) != 3 || !contextFullID.MatchString(parts[2]) || contextEntityKinds[parts[2][0]] != parts[1] {
		return Reference{}
	}
	return Reference{Kind: parts[1], ID: parts[2]}
}

func messageNamesWork(text, id string) bool {
	for _, locator := range contextLocators.FindAllString(text, -1) {
		if locator == id || workspaceLinkReference(strings.TrimRight(locator, ".,!?;:)]}")) == (Reference{Kind: "work", ID: id}) {
			return true
		}
	}
	return false
}

// Persist the Work identified by both the operation and its result. A named
// operand of a multi-Work comparison is not a new selection.
func verifiedWorkFocus(call managerops.Input, result json.RawMessage, message string) *Reference {
	var work struct{ ID string }
	if (call.Name != "get_work" && call.Name != "move_work_group") || json.Unmarshal(result, &work) != nil || work.ID == "" || work.ID != call.Path["id"] {
		return nil
	}
	for _, locator := range contextLocators.FindAllString(message, -1) {
		ref := Reference{Kind: contextEntityKinds[locator[0]], ID: locator}
		if strings.HasPrefix(locator, "http") {
			ref = workspaceLinkReference(strings.TrimRight(locator, ".,!?;:)]}"))
		}
		if ref.Kind == "work" && ref.ID != work.ID {
			return nil
		}
	}
	return &Reference{Kind: "work", ID: work.ID}
}

func addReference(refs []Reference, ref Reference) []Reference {
	if ref.ID != "" && !slices.Contains(refs, ref) {
		return append(refs, ref)
	}
	return refs
}

// ResolveFocus carries a saved focal object across turns, including turns that created no Work.
// A sole explicit Work or Artifact locator in the message takes precedence over its drawer anchor.
func ResolveFocus(ctx context.Context, db *sql.DB, request Request, previous *Reference) (*Reference, error) {
	refs, err := readMessageReferences(ctx, db, request.Text)
	if err != nil {
		return nil, err
	}
	return chooseFocus(ctx, db, request, previous, refs)
}

func chooseFocus(ctx context.Context, q factQueries, request Request, previous *Reference, refs messageReferences) (*Reference, error) {
	if request.DetailWorkID != "" {
		ref, err := canonicalReference(ctx, q, Reference{Kind: "work", ID: request.DetailWorkID})
		return &ref, err
	}
	var anchor *Reference
	if request.Focus != nil {
		canonical, err := canonicalReference(ctx, q, *request.Focus)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &Failure{Code: "invalid_focus", Message: "The selected workspace record could not be found"}
		}
		if err != nil {
			return nil, err
		}
		anchor = &canonical
	}
	var candidates []Reference
	for _, ref := range refs.Found {
		if ref.Kind == "artifact" || ref.Kind == "work" {
			candidates = append(candidates, ref)
		}
	}
	if len(candidates) == 1 && len(refs.Missing) == 0 && !comparisonRead.MatchString(request.Text) {
		return &candidates[0], nil
	}
	if anchor != nil || previous == nil {
		return anchor, nil
	}
	canonical, err := canonicalReference(ctx, q, *previous)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if canonical.Kind == "work" && request.ProjectID != "" && request.ReplyToTurn == "" {
		owner, err := execution.ChatWorkProject(ctx, q, canonical.ID)
		if err != nil {
			return nil, err
		}
		if owner != "" && owner != request.ProjectID {
			project, err := canonicalReference(ctx, q, Reference{Kind: "project", ID: request.ProjectID})
			if err == nil {
				return &project, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
	}
	return &canonical, nil
}

func retainsWorkContext(focus *Reference) bool {
	return focus == nil || focus.Kind == "work" || focus.Kind == "artifact"
}

func retainsWorkAssignment(focus *Reference, workID string) bool {
	return retainsWorkContext(focus) && (focus == nil || focus.Kind != "work" || focus.ID == workID)
}

type conversationFacts struct {
	ProjectFailure       json.RawMessage    `json:"project_manager_failure,omitempty"`
	ProjectGroupSample   map[string]any     `json:"project_group_sample,omitempty"`
	WorkingDirectoryName string             `json:"verified_working_directory_name,omitempty"`
	ReadAt               string             `json:"read_at"`
	Focus                *Reference         `json:"focus,omitempty"`
	References           messageReferences  `json:"message_references"`
	CurrentWorkID        string             `json:"current_work_id,omitempty"`
	CurrentRunID         string             `json:"current_run_id,omitempty"`
	Projects             []projectFact      `json:"projects,omitempty"`
	Work                 []workFact         `json:"work,omitempty"`
	Artifacts            []artifactFact     `json:"artifacts,omitempty"`
	Runs                 []runFact          `json:"runs,omitempty"`
	Verifications        []verificationFact `json:"verifications,omitempty"`
	Details              []detailFact       `json:"details,omitempty"`
}

type detailFact struct {
	Reference
	Label              string                      `json:"label,omitempty"`
	State              string                      `json:"state,omitempty"`
	NextDueAt          string                      `json:"next_due_at,omitempty"`
	LastDispatchAt     string                      `json:"last_dispatch_at,omitempty"`
	Target             string                      `json:"target,omitempty"`
	TimingKind         string                      `json:"timing_kind,omitempty"`
	TimingSpec         string                      `json:"timing_spec,omitempty"`
	Revision           int                         `json:"revision,omitempty"`
	MergeFollowupState string                      `json:"merge_followup_state,omitempty"`
	MergeWaitOutcome   *execution.MergeWaitOutcome `json:"merge_wait_outcome,omitempty"`
	LatestRun          *execution.ScheduleRun      `json:"latest_run,omitempty"`
}

type projectFact struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type artifactMarkers struct {
	Revision                 string          `json:"revision,omitempty"`
	BaseRevision             string          `json:"base_revision,omitempty"`
	ChangeID                 string          `json:"change_id,omitempty"`
	ChangeNumber             int             `json:"change_number,omitempty"`
	IID                      int             `json:"iid,omitempty"`
	ExternalCreatedAt        string          `json:"external_created_at,omitempty"`
	DiscoveredUpdatedAt      string          `json:"discovered_updated_at,omitempty"`
	DiscoveredMergeUpdatedAt string          `json:"discovered_merge_updated_at,omitempty"`
	CI                       json.RawMessage `json:"ci,omitempty"`
}

type artifactFact struct {
	ID                string          `json:"id"`
	Title             string          `json:"title"`
	Kind              string          `json:"kind"`
	URI               string          `json:"uri,omitempty"`
	Project           string          `json:"project,omitempty"`
	ObservedAt        string          `json:"observed_at,omitempty"`
	CheckedAt         string          `json:"checked_at,omitempty"`
	ExternalUpdatedAt string          `json:"external_updated_at,omitempty"`
	SyncStatus        string          `json:"sync_status"`
	Delivery          json.RawMessage `json:"delivery"`
	Markers           artifactMarkers `json:"detail_markers"`
	WorkIDs           []string        `json:"linked_work_ids,omitempty"`
}

type workFact struct {
	ID                     string                     `json:"id"`
	Title                  string                     `json:"title"`
	Status                 string                     `json:"status"`
	Outcome                string                     `json:"outcome,omitempty"`
	Continuation           string                     `json:"continuation_md,omitempty"`
	HistoricalContinuation string                     `json:"historical_continuation_md,omitempty"`
	NextStep               *platform.WorkNextStep     `json:"next_step,omitempty"`
	MissionID              string                     `json:"mission_id,omitempty"`
	Operational            string                     `json:"operational,omitempty"`
	OperationalReason      string                     `json:"operational_reason,omitempty"`
	NextDueAt              string                     `json:"next_due_at,omitempty"`
	UpdatedAt              string                     `json:"updated_at"`
	ArtifactIDs            []string                   `json:"linked_artifact_ids,omitempty"`
	ArtifactIDsTruncated   bool                       `json:"linked_artifact_ids_truncated"`
	LinkedArtifacts        linkedWorkArtifactEvidence `json:"linked_artifacts"`
	StageEvidence          ledger.WorkStageEvidence   `json:"recorded_stage_evidence"`
	RecentUpdates          []updateFact               `json:"recent_updates,omitempty"`
}

type updateFact struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	RunID     string `json:"run_id,omitempty"`
	CreatedAt string `json:"created_at"`
}

// RunReplyReceipt is delivery metadata for the original message of a dispatch.
// Provider message IDs, recipients and message bodies stay with the transport.
type RunReplyReceipt struct {
	Kind       string `json:"kind"`
	SentAt     string `json:"sent_at,omitempty"`
	HasReplyID bool   `json:"has_reply_id"`
}

type runFact struct {
	RegisteredSessionID string `json:"registered_session_id,omitempty"`

	ID                string            `json:"id"`
	TargetKind        string            `json:"target_kind"`
	Target            string            `json:"target"`
	Role              string            `json:"role"`
	Profile           string            `json:"profile"`
	CWD               string            `json:"cwd"`
	OriginalReplies   []RunReplyReceipt `json:"feishu_original_replies,omitempty"`
	Status            string            `json:"status"`
	FailureReason     string            `json:"failure_reason,omitempty"`
	NeedsReview       bool              `json:"needs_review"`
	ManualHold        bool              `json:"manual_hold"`
	CheckpointSummary string            `json:"checkpoint_summary,omitempty"`
	CheckpointNext    string            `json:"checkpoint_next,omitempty"`
	StartedAt         string            `json:"started_at,omitempty"`
	EndedAt           string            `json:"ended_at,omitempty"`
	UpdatedAt         string            `json:"updated_at"`
}

type verificationFact struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Target       string `json:"target,omitempty"`
	Revision     string `json:"revision,omitempty"`
	BaseRevision string `json:"base_revision,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Environment  string `json:"environment,omitempty"`
	Verdict      string `json:"verdict"`
	Independence string `json:"independence"`
	Summary      string `json:"summary,omitempty"`
	ObservedAt   string `json:"observed_at"`
}

type RunReplyReader func(ctx context.Context, tx *sql.Tx, requestingTurn, runID string) ([]RunReplyReceipt, error)

// WithRunReplyFacts lets the channel resolve same-message receipts under the
// requesting turn's binding in the same read transaction as the Run.
func WithRunReplyFacts(read RunReplyReader) func(context.Context, *sql.DB, ReasoningInput) (json.RawMessage, error) {
	return func(ctx context.Context, db *sql.DB, input ReasoningInput) (json.RawMessage, error) {
		return loadFacts(ctx, db, input, read)
	}
}

// LoadFacts reads a bounded projection of the explicitly mentioned and associated
// workspace records from a single current database snapshot. It never refreshes an SCM provider.
func LoadFacts(ctx context.Context, db *sql.DB, input ReasoningInput) (json.RawMessage, error) {
	return loadFacts(ctx, db, input, nil)
}

func loadFacts(ctx context.Context, db *sql.DB, input ReasoningInput, read RunReplyReader) (json.RawMessage, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	facts := conversationFacts{ReadAt: time.Now().UTC().Format(time.RFC3339Nano), CurrentWorkID: input.CurrentWorkID, CurrentRunID: input.CurrentRunID}
	if input.Message.isProjectFailure() {
		facts.ProjectFailure, err = projectFailureFact(ctx, tx, input.Message.RequestID)
		if err != nil {
			return nil, err
		}
	}
	facts.WorkingDirectoryName, err = execution.ManagerDirectoryName(ctx, tx, input.Message.ProjectID, input.Message.CWD)
	if err != nil {
		return nil, err
	}
	if input.Message.DetailWorkID == "" {
		facts.References, err = readMessageReferences(ctx, tx, input.Message.Text)
		if err != nil {
			return nil, err
		}
	}
	facts.Focus, err = chooseFocus(ctx, tx, input.Message, input.CurrentFocus, facts.References)
	if err != nil {
		return nil, err
	}
	if !retainsWorkAssignment(facts.Focus, facts.CurrentWorkID) {
		facts.CurrentWorkID, facts.CurrentRunID = "", ""
	}
	refs := make([]Reference, 0, 16)
	if facts.Focus != nil {
		refs = addReference(refs, *facts.Focus)
	}
	for _, ref := range facts.References.Found {
		refs = addReference(refs, ref)
	}
	refs = addReference(refs, Reference{Kind: "work", ID: facts.CurrentWorkID})
	refs = addReference(refs, Reference{Kind: "run", ID: facts.CurrentRunID})
	for i := len(input.History) - 1; i >= max(0, len(input.History)-contextReferenceLimit); i-- {
		refs = addReference(refs, Reference{Kind: "work", ID: input.History[i].WorkID})
		refs = addReference(refs, Reference{Kind: "run", ID: input.History[i].RunID})
		if previous := input.History[i].Focus; previous != nil {
			canonical, err := canonicalReference(ctx, tx, *previous)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if err == nil {
				refs = addReference(refs, canonical)
			}
		}
	}
	if err := facts.populate(ctx, tx, refs, input.Message); err != nil {
		return nil, err
	}
	if input.historyBefore > 0 && facts.Focus != nil && facts.Focus.Kind == "project" {
		facts.ProjectGroupSample, err = mission.ReadProjectWorkGroups(ctx, tx, facts.Focus.ID, contextReferenceLimit)
		if err != nil {
			return nil, err
		}
	}
	if read != nil && input.TurnID != "" {
		for i := range facts.Runs {
			run := &facts.Runs[i]
			ref := Reference{Kind: "run", ID: run.ID}
			if !slices.Contains(facts.References.Found, ref) && (facts.Focus == nil || *facts.Focus != ref) {
				continue
			}
			run.OriginalReplies, err = read(ctx, tx, input.TurnID, run.ID)
			if err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(facts)
}

func (f *conversationFacts) populate(ctx context.Context, q factQueries, refs []Reference, request Request) error {
	for i := 0; i < len(refs); i++ {
		ref := refs[i]
		var err error
		switch ref.Kind {
		case "project":
			if len(f.Projects) >= contextReferenceLimit {
				continue
			}
			var project projectFact
			err = q.QueryRowContext(ctx, `SELECT id,substr(title,1,240),status FROM missions WHERE id=? AND kind='project'`, ref.ID).
				Scan(&project.ID, &project.Title, &project.Status)
			if err == nil {
				f.Projects = append(f.Projects, project)
			}
		case "work":
			if len(f.Work) >= contextWorkLimit {
				continue
			}
			var work workFact
			work, err = readWorkFact(ctx, q, ref.ID)
			if err == nil {
				f.Work = append(f.Work, work)
				for _, artifact := range work.LinkedArtifacts.OpenPreview {
					refs = addReference(refs, Reference{Kind: "artifact", ID: artifact.ID})
				}
				for _, artifact := range work.LinkedArtifacts.Preview {
					refs = addReference(refs, Reference{Kind: "artifact", ID: artifact.ID})
				}
				var runs []string
				runs, err = factIDs(ctx, q, `SELECT id FROM runs WHERE target_kind='work' AND target=? ORDER BY updated_at DESC,id DESC LIMIT 3`, ref.ID)
				for _, id := range runs {
					refs = addReference(refs, Reference{Kind: "run", ID: id})
				}
			}
		case "artifact":
			if len(f.Artifacts) >= contextArtifactLimit {
				continue
			}
			var artifact artifactFact
			artifact, err = readArtifactFact(ctx, q, ref.ID)
			if err == nil {
				f.Artifacts = append(f.Artifacts, artifact)
				if f.Focus != nil && f.Focus.Kind == "artifact" && f.Focus.ID == artifact.ID {
					for _, id := range artifact.WorkIDs {
						refs = addReference(refs, Reference{Kind: "work", ID: id})
					}
				}
			}
		case "run":
			if len(f.Runs) >= contextRunLimit {
				continue
			}
			var run runFact
			run, err = readRunFact(ctx, q, ref.ID, request)
			if err == nil {
				f.Runs = append(f.Runs, run)
			}
		case "verification":
			if len(f.Verifications) >= contextEvidenceLimit {
				continue
			}
			var entry verificationFact
			entry, err = readVerificationFact(ctx, q, ref.ID, "")
			if err == nil {
				f.Verifications = append(f.Verifications, entry)
			}
		case "mission", "plan", "attention", "update", "schedule":
			if len(f.Details) >= contextReferenceLimit {
				continue
			}
			var detail detailFact
			detail, err = readDetailFact(ctx, q, ref)
			if err == nil {
				f.Details = append(f.Details, detail)
			}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	for _, artifact := range f.Artifacts {
		if len(f.Verifications) >= contextEvidenceLimit {
			break
		}
		ids, err := factIDs(ctx, q, `SELECT v.id FROM verification_targets t JOIN verifications v ON v.id=t.verification_id
			WHERE t.target_kind='artifact' AND t.target_id=? ORDER BY v.observed_at DESC,v.id DESC LIMIT 2`, artifact.ID)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if len(f.Verifications) >= contextEvidenceLimit || slices.ContainsFunc(f.Verifications, func(verification verificationFact) bool { return verification.ID == id }) {
				continue
			}
			entry, err := readVerificationFact(ctx, q, id, artifact.ID)
			if err != nil {
				return err
			}
			f.Verifications = append(f.Verifications, entry)
		}
	}
	return nil
}

func readDetailFact(ctx context.Context, q factQueries, ref Reference) (detailFact, error) {
	fact := detailFact{Reference: ref}
	state, next := "''", "''"
	switch ref.Kind {
	case "mission", "plan":
		state = "status"
	case "attention":
		state = "state"
	case "schedule":
		schedule, err := execution.GetScheduleView(ctx, q, ref.ID)
		if err != nil {
			return fact, err
		}
		fact.State, fact.NextDueAt = schedule.State, schedule.NextDueAt
		fact.Label = domainDisplay(schedule.Prompt, 240)
		if fact.Label == "" {
			fact.Label = domainDisplay(schedule.Target, 240)
		}
		if mergeWaitChange(schedule.TimingKind) != "" {
			fact.TimingKind, fact.TimingSpec, fact.Target = schedule.TimingKind, schedule.TimingSpec, schedule.Target
			fact.Revision, fact.MergeWaitOutcome = schedule.Revision, schedule.MergeWaitOutcome
			fact.LastDispatchAt = schedule.LastDispatchAt
			fact.MergeFollowupState, fact.LatestRun = schedule.MergeFollowupState, schedule.LatestRun
		}
		return fact, nil
	}
	record := domainRecords[ref.Kind]
	var label string
	err := q.QueryRowContext(ctx, "SELECT substr("+record.label+",1,320),"+state+","+next+" FROM "+record.table+" WHERE id=?", ref.ID).
		Scan(&label, &fact.State, &fact.NextDueAt)
	fact.Label = domainDisplay(label, 240)
	return fact, err
}

func readArtifactFact(ctx context.Context, q factQueries, id string) (artifactFact, error) {
	a, err := ledger.GetArtifactDelivery(ctx, q, id, "production")
	if err != nil {
		return artifactFact{}, err
	}
	f := artifactFact{ID: a.ID, Title: boundedText(a.Title, 240), Kind: a.Kind, URI: safeArtifactURI(a.URI), Project: boundedText(a.Project, 240),
		ObservedAt: a.ObservedAt, CheckedAt: a.CheckedAt, ExternalUpdatedAt: a.ExternalUpdatedAt, SyncStatus: a.SyncStatus}
	f.Delivery, err = json.Marshal(a.Delivery)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(a.Snapshot, &f.Markers); err != nil {
		return f, err
	}
	// CI is provider-controlled. Keep only the exact revision, status and numeric pipeline ID.
	var ci struct {
		ID       int    `json:"id,omitempty"`
		Revision string `json:"revision,omitempty"`
		Status   string `json:"status,omitempty"`
	}
	if len(f.Markers.CI) > 0 && f.Markers.Revision != "" && json.Unmarshal(f.Markers.CI, &ci) == nil && ci.Revision == f.Markers.Revision && ci.Status != "" {
		f.Markers.CI, _ = json.Marshal(ci)
	} else {
		f.Markers.CI = nil
	}
	f.WorkIDs, err = factIDs(ctx, q, `SELECT work_id FROM artifact_links WHERE artifact_id=? UNION
		SELECT w.id FROM artifacts a JOIN work_items w ON w.id=a.primary_followup_ref
		WHERE a.id=? AND a.primary_followup_kind='work' ORDER BY 1 LIMIT 4`, a.ID, a.ID)
	return f, err
}

func readWorkFact(ctx context.Context, q factQueries, id string) (workFact, error) {
	var f workFact
	err := q.QueryRowContext(ctx, platform.WorkOperationalSQL+`SELECT w.id,substr(w.title,1,240),w.status,substr(w.outcome,1,900),
		w.continuation_md,coalesce(w.mission_id,''),c.state,c.reason,c.next_due_at,w.updated_at
		FROM work_items w JOIN categorized c ON c.id=w.id WHERE w.id=?`, id).Scan(&f.ID, &f.Title, &f.Status, &f.Outcome,
		&f.Continuation, &f.MissionID, &f.Operational, &f.OperationalReason, &f.NextDueAt, &f.UpdatedAt)
	if err != nil {
		return f, err
	}
	if f.Status == "open" {
		f.NextStep, err = platform.ReadWorkNextStep(ctx, q, id, f.Continuation)
		if err != nil {
			return f, err
		}
	}
	f.Continuation = boundedText(f.Continuation, 900)
	if f.NextStep != nil {
		f.HistoricalContinuation, f.Continuation = f.Continuation, ""
	}
	f.LinkedArtifacts, err = readLinkedWorkArtifacts(ctx, q, id)
	if err != nil {
		return f, err
	}
	// Preserve the original IDs as the same bounded preview, with an explicit limit signal.
	for _, artifact := range f.LinkedArtifacts.Preview {
		f.ArtifactIDs = append(f.ArtifactIDs, artifact.ID)
	}
	f.ArtifactIDsTruncated = f.LinkedArtifacts.PreviewTruncated
	f.StageEvidence, err = ledger.ReadWorkStageEvidence(ctx, q, id, contextEvidenceLimit/2)
	if err != nil {
		return f, err
	}
	for i := range f.StageEvidence.Preview {
		stage := &f.StageEvidence.Preview[i]
		stage.Title = boundedText(stage.Title, 240)
		stage.Summary = boundedText(stage.Summary, 500)
		stage.Next, stage.Owner = "", ""
	}
	rows, err := q.QueryContext(ctx, `SELECT id,kind,substr(summary,1,500),run_id,created_at FROM updates
		WHERE target_type='work' AND target_id=? ORDER BY created_at DESC,id DESC LIMIT 2`, id)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var update updateFact
		if err := rows.Scan(&update.ID, &update.Kind, &update.Summary, &update.RunID, &update.CreatedAt); err != nil {
			return f, err
		}
		f.RecentUpdates = append(f.RecentUpdates, update)
	}
	return f, rows.Err()
}

func readRunFact(ctx context.Context, q factQueries, id string, request Request) (runFact, error) {
	var f runFact
	var diagnostic string
	err := q.QueryRowContext(ctx, `SELECT id,target_kind,target,role,profile,cwd,status,needs_review,manual_hold,started_at,ended_at,updated_at,
		CASE WHEN json_valid(checkpoint) THEN coalesce(substr(json_extract(checkpoint,'$.summary'),1,1200),'') ELSE '' END,
		CASE WHEN profile<>? AND json_valid(checkpoint) THEN coalesce(substr(json_extract(checkpoint,'$.next'),1,500),'') ELSE '' END,
        CASE WHEN target_kind='work' AND target=? AND role='worker' AND status='finished'
          THEN coalesce((SELECT id FROM sessions WHERE id=runs.session_id AND native_id<>''),'') ELSE '' END,
        CASE WHEN NOT ? AND target_kind='work' AND target=NULLIF(?,'') AND role='worker' AND status='failed' THEN error ELSE '' END
        FROM runs WHERE id=?`, platform.MergeCheckProfile, request.DetailWorkID, request.AllowDispatch, request.DetailWorkID, id).Scan(&f.ID, &f.TargetKind, &f.Target, &f.Role, &f.Profile, &f.CWD, &f.Status, &f.NeedsReview, &f.ManualHold, &f.StartedAt, &f.EndedAt,
		&f.UpdatedAt, &f.CheckpointSummary, &f.CheckpointNext, &f.RegisteredSessionID, &diagnostic)
	f.FailureReason = execution.WorkerFailureReason(diagnostic)
	return f, err
}

func readVerificationFact(ctx context.Context, q factQueries, id, target string) (verificationFact, error) {
	f := verificationFact{Target: target}
	err := q.QueryRowContext(ctx, `SELECT id,kind,subject_revision,base_revision,scope,environment,verdict,independence,substr(summary,1,500),observed_at
		FROM verifications WHERE id=?`, id).Scan(&f.ID, &f.Kind, &f.Revision, &f.BaseRevision, &f.Scope, &f.Environment, &f.Verdict, &f.Independence,
		&f.Summary, &f.ObservedAt)
	return f, err
}

func factIDs(ctx context.Context, q factQueries, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, rows.Err()
}

func safeArtifactURI(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	u.RawQuery, u.ForceQuery = "", false
	if !strings.HasPrefix(u.Fragment, "/c/") || strings.ContainsAny(u.Fragment, "?#") {
		u.Fragment, u.RawFragment = "", ""
	}
	return u.String()
}

func boundedText(value string, limit int) string {
	for index := range value {
		if limit == 0 {
			return value[:index]
		}
		limit--
	}
	return value
}
