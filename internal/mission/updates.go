package mission

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type updateInput struct {
	TargetType   string   `json:"target_type"`
	TargetID     string   `json:"target_id"`
	Kind         string   `json:"kind"`
	Summary      string   `json:"summary"`
	EvidenceRefs []string `json:"evidence_refs"`
	Actor        string   `json:"actor"`
	RunID        string   `json:"run_id"`
}

type identity struct {
	unattributedRun bool
	role            string
	actor           string
	runID           string
	targetType      string
	targetID        string
}

func identityFor(r *http.Request, tx *sql.Tx, actor string) (identity, error) {
	ctx := r.Context()
	known := platform.Actor(ctx)
	result := identity{actor: actor, unattributedRun: r.Header.Get("X-PMC-Execution-Context") != "" && !strings.HasPrefix(known, "R_")}
	if known != "" {
		result.actor = known
	}
	if !strings.HasPrefix(known, "R_") {
		return result, nil
	}
	var kind, target string
	if err := tx.QueryRowContext(ctx, "SELECT target_kind,target,role FROM runs WHERE id=?", known).Scan(&kind, &target, &result.role); err != nil {
		return identity{}, err
	}
	result.runID = known
	if _, supported := targets[kind]; supported && target != "" {
		result.targetType, result.targetID = kind, target
	}
	return result, nil
}

func (s store) listUpdates(w http.ResponseWriter, r *http.Request) {
	s.queryUpdates(w, r, "")
}

func (s store) queryUpdates(w http.ResponseWriter, r *http.Request, forcedKind string) {
	filters := []string{"target_type", "target_id", "actor", "run_id"}
	if forcedKind != "" {
		source := `(SELECT id,target_type,target_id,kind,summary,evidence_refs,actor,run_id,created_at,'' completion_note FROM updates WHERE kind IN ('highlight','result')
        UNION ALL SELECT 'completed-'||a.id,'work',a.object_id,'work.completed',a.summary,'[]',a.actor,'',a.created_at,
            coalesce((SELECT u.summary FROM updates u WHERE u.target_type='work' AND u.target_id=a.object_id AND u.kind='result'
                AND u.created_at<=a.created_at ORDER BY u.created_at DESC,u.id DESC LIMIT 1),'')
        FROM activity a WHERE ` + platform.WorkCompletionSQL + `)`
		s.list(w, r, source, filters, []string{"summary"}, "")
		return
	}
	s.list(w, r, "updates", append(filters, "kind"), []string{"summary"}, "")
}

func (s store) createUpdate(w http.ResponseWriter, r *http.Request) {
	var input updateInput
	if !platform.Decode(w, r, &input) {
		return
	}
	s.write(w, r, http.StatusCreated, func(ctx context.Context, tx *sql.Tx) (record, error) {
		identity, err := identityFor(r, tx, input.Actor)
		if err != nil {
			return nil, err
		}
		return addUpdate(ctx, tx, input, identity)
	})
}

// RecordWorkProgress appends a factual note in the caller's settlement transaction.
func RecordWorkProgress(ctx context.Context, tx *sql.Tx, work, text string) error {
	_, err := addUpdate(ctx, tx, updateInput{TargetType: "work", TargetID: work, Kind: "progress", Summary: text}, identity{actor: platform.Actor(ctx)})
	return err
}

func addUpdate(ctx context.Context, tx *sql.Tx, input updateInput, identity identity) (record, error) {
	if strings.TrimSpace(input.Summary) == "" {
		return nil, bad("summary is required")
	}
	if input.Kind == "" {
		input.Kind = "progress"
	}
	if !platform.IsExecutionReport(input.Kind) && !oneOf(input.Kind, "progress", "fact", "finding", "evidence", "result", "decision", "highlight") {
		return nil, bad("unknown update kind: " + input.Kind)
	}
	if input.TargetType == "" && input.TargetID == "" {
		input.TargetType, input.TargetID = identity.targetType, identity.targetID
	}
	if identity.runID != "" {
		if input.RunID != "" && input.RunID != identity.runID {
			return nil, bad("run_id must match the current execution")
		}
		input.RunID = identity.runID
	} else if input.RunID != "" {
		if err := reference(ctx, tx, "runs", input.RunID, "run"); err != nil {
			return nil, err
		}
	}
	if platform.IsExecutionReport(input.Kind) {
		if input.TargetType != "work" || input.TargetID == "" || strings.TrimSpace(identity.actor) == "" {
			return nil, bad("execution reports require the original Work and reporting executor")
		}
		if identity.unattributedRun || (input.RunID != "" && (identity.role != "worker" || identity.targetType != "work" || identity.targetID != input.TargetID)) {
			return nil, bad("execution report must belong to the current Worker and Work")
		}
	}
	refs := dedupe(input.EvidenceRefs)
	if err := validateEvidence(ctx, tx, refs); err != nil {
		return nil, err
	}
	fields := record{
		"id": platform.ID("U"), "target_type": input.TargetType, "target_id": input.TargetID, "kind": input.Kind,
		"summary": input.Summary, "evidence_refs": refs, "actor": identity.actor, "run_id": input.RunID,
	}
	if err := validateTarget(ctx, tx, fields); err != nil {
		return nil, err
	}
	item, err := add(ctx, tx, "updates", "", "", fields)
	if err != nil {
		return nil, err
	}
	if identity.role == "manager" && input.TargetType == "work" && oneOf(input.Kind, "finding", "result") {
		if err := execution.RecordProjectWorkEvidence(ctx, tx, identity.runID, input.TargetID); err != nil {
			return nil, err
		}
	}
	objectID := item["target_id"].(string)
	if objectID == "" {
		objectID = item["id"].(string)
	}
	ctx = platform.WithActor(ctx, identity.actor)
	if err := platform.Activity(ctx, tx, "update."+input.Kind, objectID, input.Summary); err != nil {
		return nil, err
	}
	return item, nil
}

var evidenceTables = map[string]string{
	"A": "artifacts", "AT": "attentions", "E": "events", "M": "missions", "P": "plans",
	"PE": "plan_entries", "R": "runs", "S": "schedules", "U": "updates", "V": "verifications", "W": "work_items",
}

func validateEvidence(ctx context.Context, tx *sql.Tx, refs []string) error {
	if len(refs) > 100 {
		return bad("evidence_refs supports up to 100 objects per record")
	}
	for _, ref := range refs {
		kind, _, _ := strings.Cut(ref, "_")
		table := evidenceTables[kind]
		if table == "" {
			return bad("evidence_refs must contain PMC object IDs: " + ref)
		}
		if kind == "A" {
			var err error
			ref, err = canonicalArtifact(ctx, tx, ref)
			if err != nil {
				return err
			}
		}
		if err := reference(ctx, tx, table, ref, "evidence"); err != nil {
			return err
		}
	}
	return nil
}

func dedupe(refs []string) []string {
	unique := make([]string, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if !seen[ref] {
			unique = append(unique, ref)
			seen[ref] = true
		}
	}
	return unique
}
