package platform

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// WorkNextStep describes linked lifecycle evidence newer than a saved handoff.
// It does not settle the Work or change the recorded instructions.
type WorkNextStep struct {
	Kind          string `json:"kind"`
	ArtifactID    string `json:"artifact_id"`
	ArtifactTitle string `json:"artifact_title"`
	Source        string `json:"source"`
	RecordedAt    string `json:"recorded_at"`
	HandoffAt     string `json:"handoff_at"`
	Merged        int    `json:"merged"`
	Open          int    `json:"open"`
	Closed        int    `json:"closed"`
	Unknown       int    `json:"unknown"`
}

type workContinuationReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// WorkHandoffSaved records when Work instructions last changed independently of metadata edits.
const WorkHandoffSaved = "work.continuation_saved"

// MergeCheckProfile identifies PMC's read-only merge receipts in Run history.
const MergeCheckProfile = "pmc-readonly"

// ReadWorkNextStep compares the recorded handoff with changes this Work produces
// or explicitly follows. Related and reference-only artifacts remain available as evidence.
func ReadWorkNextStep(ctx context.Context, db workContinuationReader, workID, continuation string) (*WorkNextStep, error) {
	return readWorkNextStep(ctx, db, workID, continuation, "")
}

func readWorkNextStep(ctx context.Context, db workContinuationReader, workID, continuation, artifactID string) (*WorkNextStep, error) {
	if strings.TrimSpace(continuation) == "" {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `WITH linked(id) AS (
		SELECT artifact_id FROM artifact_links WHERE work_id=? AND relation='produces'
		UNION SELECT id FROM artifacts WHERE primary_followup_kind='work' AND primary_followup_ref=? AND management_mode='managed'
	), lifecycle AS (
		SELECT a.id, substr(a.title,1,240) AS title, `+SCMEffectiveMergeSQL("a")+` AS state,
			CASE WHEN a.kind='gitlab_mr' AND json_extract(a.snapshot_json,'$.provider')='gitlab'
				THEN coalesce(json_extract(a.snapshot_json,'$.merged_at'),'') ELSE '' END AS merged_at,
			`+SCMEffectiveMergeSourceSQL("a")+` AS source, a.external_updated_at, a.observed_at,
			`+SCMDiscoveryMergeSQL("a")+` AS list_state,
			`+SCMDetailMergeSQL("a")+` AS detail_state,
			coalesce(json_extract(a.snapshot_json,'$.discovered_merge_since'),json_extract(a.snapshot_json,'$.discovered_merge_updated_at'),'') AS listed_at
		FROM linked l JOIN artifacts a ON a.id=l.id
		WHERE a.hidden=0 AND a.kind IN ('gitlab_mr','gerrit_change')
	)
	SELECT a.id, a.title, a.state, a.source, coalesce(a.state=a.detail_state,0), a.external_updated_at, a.observed_at, a.merged_at,
		CASE WHEN a.state=a.list_state THEN a.listed_at ELSE '' END,
		coalesce((SELECT e.observed_at FROM events e WHERE e.artifact_id=a.id AND e.kind='artifact.merge' AND NOT e.retired
			AND json_extract(e.payload,'$.current')=a.state ORDER BY julianday(e.observed_at) DESC,e.observed_at DESC LIMIT 1),''),
		coalesce((SELECT e.observed_at FROM events e WHERE e.artifact_id=a.id AND e.kind='artifact.merge' AND NOT e.retired
			AND json_extract(e.payload,'$.current')<>a.state ORDER BY julianday(e.observed_at) DESC,e.observed_at DESC LIMIT 1),''),
		coalesce((SELECT created_at FROM activity WHERE object_id=w.id AND kind='`+WorkHandoffSaved+`' ORDER BY id DESC LIMIT 1),
			(SELECT updated_at FROM continuations WHERE scope='work:'||w.id AND text=w.continuation_md),w.updated_at)
	FROM lifecycle a JOIN work_items w ON w.id=? ORDER BY a.id`, workID, workID, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var step WorkNextStep
	var latest time.Time
	for rows.Next() {
		var id, title, state, source, providerAt, observedAt, mergedAt, listedAt, eventAt, differentAt, handoffAt string
		var detailMatches bool
		if err := rows.Scan(&id, &title, &state, &source, &detailMatches, &providerAt, &observedAt, &mergedAt, &listedAt, &eventAt, &differentAt, &handoffAt); err != nil {
			return nil, err
		}
		switch state {
		case "open":
			step.Open++
			continue
		case "merged":
			step.Merged++
		case "closed", "abandoned":
			step.Closed++
		default:
			step.Unknown++
			continue
		}
		if artifactID != "" && id != artifactID {
			continue
		}
		at, source := workLifecycleTime(source, providerAt, observedAt, listedAt, eventAt, differentAt, detailMatches)
		// The first detail may follow an unrelated edit to an already merged MR.
		// Prefer its dated transition when it predates the available lifecycle evidence.
		if state == "merged" && detailMatches && mergedAt != "" {
			merged, mergeErr := time.Parse(time.RFC3339Nano, mergedAt)
			updated, updateErr := time.Parse(time.RFC3339Nano, providerAt)
			if mergeErr == nil && updateErr == nil && !merged.After(updated) && merged.Before(at) {
				at, source = merged, "detail"
			}
		}
		handoff, err := time.Parse(time.RFC3339Nano, handoffAt)
		if err == nil && at.After(handoff) && at.After(latest) {
			latest = at
			step.Kind, step.ArtifactID, step.ArtifactTitle, step.Source = state, id, title, source
			step.RecordedAt, step.HandoffAt = at.UTC().Format(time.RFC3339Nano), handoffAt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if latest.IsZero() {
		return nil, nil
	}
	return &step, nil
}

func workLifecycleTime(source, providerAt, observedAt, listedAt, eventAt, differentAt string, detailMatches bool) (time.Time, string) {
	listed, _ := time.Parse(time.RFC3339Nano, listedAt)
	if !detailMatches {
		return listed, source
	}
	provider, _ := time.Parse(time.RFC3339Nano, providerAt)
	observed, _ := time.Parse(time.RFC3339Nano, eventAt)
	if observed.IsZero() {
		observed, _ = time.Parse(time.RFC3339Nano, observedAt)
	}
	// The provider timestamp can advance for unrelated activity. A refresh
	// must not make an unchanged, already-observed lifecycle look new.
	if provider.IsZero() || (!observed.IsZero() && observed.Before(provider)) {
		provider = observed
	}
	different, _ := time.Parse(time.RFC3339Nano, differentAt)
	// When sources agree, prefer the earlier proof of the same lifecycle
	// unless another detail observation establishes an intervening state.
	if source == "discovery" {
		if provider.After(different) && provider.Before(listed) {
			return provider, "detail"
		}
		return listed, source
	}
	if listed.After(different) && listed.Before(provider) {
		return listed, "discovery"
	}
	return provider, source
}
