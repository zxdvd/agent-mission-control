package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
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
	ExecutionReport json.RawMessage `json:"execution_report,omitempty"`
	Latest          []workFact      `json:"latest"`
	Conclusion      *workFact       `json:"conclusion,omitempty"`
	Stages          []WorkStageFact `json:"stages"`
	NextOwner       string          `json:"next_owner"`
	NextAction      string          `json:"next_action,omitempty"`
	NextEvidenceID  string          `json:"next_evidence_id,omitempty"`
	AttentionID     string          `json:"attention_id,omitempty"`
}

// Keep the latest decision, progress report and checkpoint independently. Imported notes
// have no causal link to a native session and cannot establish an outstanding decision.
func readWorkProgress(ctx context.Context, db queryer, w Work) (*workProgress, error) {
	p := &workProgress{NextOwner: "unknown", Latest: []workFact{}}
	var report []byte
	if err := db.QueryRowContext(ctx, "SELECT "+platform.ExecutionReportSQL("?"), w.ID).Scan(&report); err != nil {
		return nil, err
	}
	p.ExecutionReport = report
	// Project drafts share the finding kind but do not report observed results.
	conclusion := workFact{Kind: "update"}
	err := db.QueryRowContext(ctx, `SELECT id,summary,created_at FROM updates
		WHERE target_type='work' AND target_id=? AND kind IN ('finding','result')
		  AND NOT (actor='manager-followup' AND kind='finding') AND trim(summary)<>''
		ORDER BY created_at DESC,id DESC LIMIT 1`, w.ID).Scan(&conclusion.ID, &conclusion.Summary, &conclusion.RecordedAt)
	if err == nil {
		p.Conclusion = &conclusion
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `WITH facts(kind,id,summary,recorded_at,next,source,advances) AS (`+platform.WorkProgressFactsSQL("?1")+`), ranked AS (SELECT *, row_number() OVER(PARTITION BY kind,source ORDER BY recorded_at DESC,id DESC) n FROM facts)
	SELECT kind,id,summary,recorded_at,next,source FROM ranked WHERE n=1 ORDER BY recorded_at DESC,id DESC`, w.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f workFact
		if err := rows.Scan(&f.Kind, &f.ID, &f.Summary, &f.RecordedAt, &f.Next, &f.Source); err != nil {
			rows.Close()
			return nil, err
		}
		if f.Source == platform.MergeCheckProfile {
			// The receipt captured the Work's previous instructions. It made no new handoff.
			f.Next = ""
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
			if last.Next != "" && last.Owner != "" {
				var current bool
				if err := db.QueryRowContext(ctx, "SELECT "+platform.CurrentStageHandoffSQL("?1", "?2"), w.ID, last.RecordedAt).Scan(&current); err != nil {
					return nil, err
				}
				if current {
					p.NextOwner, p.NextAction, p.NextEvidenceID = last.Owner, last.Next, last.ID
				}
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
	rows, err := db.QueryContext(ctx, `WITH scoped AS (`+platform.WorkStageRowsSQL("?1")+`), ranked AS (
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
