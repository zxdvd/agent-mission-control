package ledger

import (
	"context"
	"database/sql"
	"errors"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type workFact struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Summary    string `json:"summary"`
	RecordedAt string `json:"recorded_at"`
	Next       string `json:"next,omitempty"`
	Source     string `json:"source,omitempty"`
}

// WorkStageFact is a recorded deployment or acceptance for one target and environment.
type WorkStageFact struct {
	workFact
	Environment  string `json:"environment"`
	TargetKind   string `json:"target_kind"`
	Target       string `json:"target"`
	Title        string `json:"title"`
	Verdict      string `json:"verdict"`
	Revision     string `json:"revision,omitempty"`
	BaseRevision string `json:"base_revision,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Owner        string `json:"next_owner,omitempty"`
}

// WorkStageEvidence gives scoped target/environment counts alongside recorded examples.
type WorkStageEvidence struct {
	Preview                   []WorkStageFact `json:"preview"`
	DeploymentCount           int             `json:"deployment_count"`
	AcceptanceCount           int             `json:"acceptance_count"`
	WorkTargetAcceptanceCount int             `json:"work_target_acceptance_count"`
	PreviewTruncated          bool            `json:"preview_truncated"`
}

type workProgress struct {
	Latest         []workFact      `json:"latest"`
	Stages         []WorkStageFact `json:"stages"`
	NextOwner      string          `json:"next_owner"`
	NextAction     string          `json:"next_action,omitempty"`
	NextEvidenceID string          `json:"next_evidence_id,omitempty"`
	AttentionID    string          `json:"attention_id,omitempty"`
}

// Keep the latest decision, progress report and checkpoint independently. Imported notes
// have no causal link to a native session and cannot establish an outstanding decision.
func readWorkProgress(ctx context.Context, db queryer, w Work) (*workProgress, error) {
	p := &workProgress{NextOwner: "unknown", Latest: []workFact{}}
	rows, err := db.QueryContext(ctx, `WITH facts(kind,id,summary,recorded_at,next,source) AS (
		SELECT 'update',id,summary,created_at,'','' FROM updates WHERE target_type='work' AND target_id=?1 AND NOT (actor='manager-followup' AND kind='finding')
		UNION ALL SELECT 'attention',id,question||' → '||answer,resolved_at,'','' FROM attentions
		  WHERE target_type='work' AND target_id=?1 AND state='resolved' AND answer<>'' AND resolved_at IS NOT NULL
		UNION ALL SELECT 'run',id,json_extract(checkpoint,'$.summary'),updated_at,coalesce(json_extract(checkpoint,'$.next'),''),
		  CASE WHEN profile=?2 THEN profile ELSE '' END
		  FROM runs WHERE (scope='work:'||?1 OR (target_kind='work' AND target=?1)) AND json_valid(checkpoint)
		  AND json_extract(checkpoint,'$.summary') IS NOT NULL
	), ranked AS (SELECT *, row_number() OVER(PARTITION BY kind,source ORDER BY recorded_at DESC,id DESC) n FROM facts)
	SELECT kind,id,summary,recorded_at,next,source FROM ranked WHERE n=1 ORDER BY recorded_at DESC,id DESC`, w.ID, platform.MergeCheckProfile)
	if err != nil {
		return nil, err
	}
	var latestHandoff string
	for rows.Next() {
		var f workFact
		if err := rows.Scan(&f.Kind, &f.ID, &f.Summary, &f.RecordedAt, &f.Next, &f.Source); err != nil {
			rows.Close()
			return nil, err
		}
		if f.Source == platform.MergeCheckProfile {
			// The receipt captured the Work's previous instructions. It made no new handoff.
			f.Next = ""
		} else if latestHandoff == "" {
			latestHandoff = f.RecordedAt
		}
		p.Latest = append(p.Latest, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	stages, err := ReadWorkStageEvidence(ctx, db, w.ID, -1)
	if err != nil {
		return nil, err
	}
	p.Stages = stages.Preview

	if w.Status == "done" || w.Status == "cancelled" {
		p.NextOwner = "closed"
		return p, nil
	}
	err = db.QueryRowContext(ctx, "SELECT id,question FROM attentions WHERE state='open' AND target_type='work' AND target_id=? ORDER BY updated_at DESC,id DESC LIMIT 1", w.ID).Scan(&p.AttentionID, &p.NextAction)
	switch {
	case err == nil:
		p.NextOwner = "human"
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	case w.Operational == "running" || w.Operational == "queued":
		p.NextOwner = "agent"
	default:
		// A later decision, checkpoint or acceptance can invalidate an earlier release handoff.
		if len(p.Stages) > 0 {
			last := p.Stages[0]
			if last.Next != "" && last.Owner != "" && latestHandoff <= last.RecordedAt {
				p.NextOwner, p.NextAction, p.NextEvidenceID = last.Owner, last.Next, last.ID
			}
		}
	}
	return p, nil
}

// ReadWorkStageEvidence returns recorded deployment and acceptance for their exact
// targets and environments. The counts are target/environment records across the
// scope. A positive preview limit applies per kind; a nonpositive one fetches all stages.
func ReadWorkStageEvidence(ctx context.Context, db queryer, workID string, limit int) (WorkStageEvidence, error) {
	result := WorkStageEvidence{Preview: []WorkStageFact{}}
	rows, err := db.QueryContext(ctx, `WITH scoped AS (
		SELECT v.kind,v.id,v.summary,v.observed_at,v.environment,t.target_kind,t.target_id,coalesce(a.title,w.title,t.target_id) title,v.verdict,
			v.subject_revision,v.base_revision,v.scope,
			coalesce(json_extract(v.details_json,'$.next_owner'),'') owner, coalesce(json_extract(v.details_json,'$.next_action'),'') action,
			row_number() OVER(PARTITION BY v.kind,v.environment,t.target_kind,t.target_id ORDER BY
				(v.kind='deployment' AND v.verdict IN ('confirmed','rolled_back','withdrawn')) DESC,v.observed_at DESC,v.created_at DESC,v.id DESC) n
		FROM verification_targets t JOIN verifications v ON v.id=t.verification_id
		LEFT JOIN artifacts a ON t.target_kind='artifact' AND a.id=t.target_id
		LEFT JOIN work_items w ON t.target_kind='work' AND w.id=t.target_id
		WHERE v.kind IN ('deployment','acceptance') AND
			(w.id=?1 OR v.source_work=?1 OR EXISTS (
				SELECT 1 FROM verifications original JOIN verification_targets ot ON ot.verification_id=original.id
				WHERE original.source_work=?1 AND original.kind=v.kind AND original.environment=v.environment
					AND ot.target_kind=t.target_kind AND ot.target_id=t.target_id)
			 OR EXISTS(SELECT 1 FROM artifact_links l WHERE l.work_id=?1 AND l.artifact_id=a.id AND l.relation IN ('produces','covers')))
			AND NOT EXISTS (SELECT 1 FROM verifications s JOIN verification_targets st ON st.verification_id=s.id
				WHERE s.supersedes=v.id AND st.target_kind=t.target_kind AND st.target_id=t.target_id)
	), ranked AS (
		SELECT *, row_number() OVER (PARTITION BY kind ORDER BY
			(kind='acceptance' AND target_kind='work' AND target_id=?1) DESC,observed_at DESC,target_id,id) AS preview_rank,
			sum(kind='deployment') OVER () AS deployment_count, sum(kind='acceptance') OVER () AS acceptance_count,
			sum(kind='acceptance' AND target_kind='work' AND target_id=?1) OVER () AS work_target_acceptance_count
		FROM scoped WHERE n=1
	)
	SELECT kind,id,summary,observed_at,environment,target_kind,target_id,title,verdict,subject_revision,base_revision,scope,owner,action,
		deployment_count,acceptance_count,work_target_acceptance_count FROM ranked WHERE ?2<=0 OR preview_rank<=?2 ORDER BY observed_at DESC,target_id,id`, workID, limit)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var f WorkStageFact
		if err := rows.Scan(&f.Kind, &f.ID, &f.Summary, &f.RecordedAt, &f.Environment, &f.TargetKind, &f.Target, &f.Title, &f.Verdict,
			&f.Revision, &f.BaseRevision, &f.Scope, &f.Owner, &f.Next,
			&result.DeploymentCount, &result.AcceptanceCount, &result.WorkTargetAcceptanceCount); err != nil {
			return result, err
		}
		result.Preview = append(result.Preview, f)
	}
	result.PreviewTruncated = len(result.Preview) < result.DeploymentCount+result.AcceptanceCount
	return result, rows.Err()
}
