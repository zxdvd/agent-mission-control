package ledger

import (
	"context"
	"database/sql"
	"errors"
)

type workFact struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Summary    string `json:"summary"`
	RecordedAt string `json:"recorded_at"`
	Next       string `json:"next,omitempty"`
}

type stageFact struct {
	workFact
	Environment string `json:"environment"`
	Target      string `json:"target"`
	Title       string `json:"title"`
	Verdict     string `json:"verdict"`
	Owner       string `json:"next_owner,omitempty"`
}

type workProgress struct {
	Latest         []workFact  `json:"latest"`
	Stages         []stageFact `json:"stages"`
	NextOwner      string      `json:"next_owner"`
	NextAction     string      `json:"next_action,omitempty"`
	NextEvidenceID string      `json:"next_evidence_id,omitempty"`
	AttentionID    string      `json:"attention_id,omitempty"`
}

// Keep the latest decision, progress report and checkpoint independently. Imported notes
// have no causal link to a native session and cannot establish an outstanding decision.
func readWorkProgress(ctx context.Context, db queryer, w Work) (*workProgress, error) {
	p := &workProgress{NextOwner: "unknown", Latest: []workFact{}, Stages: []stageFact{}}
	rows, err := db.QueryContext(ctx, `WITH facts(kind,id,summary,recorded_at,next) AS (
		SELECT 'update',id,summary,created_at,'' FROM updates WHERE target_type='work' AND target_id=?1 AND NOT (actor='manager-followup' AND kind='finding')
		UNION ALL SELECT 'attention',id,question||' → '||answer,resolved_at,'' FROM attentions
		  WHERE target_type='work' AND target_id=?1 AND state='resolved' AND answer<>'' AND resolved_at IS NOT NULL
		UNION ALL SELECT 'run',id,json_extract(checkpoint,'$.summary'),updated_at,coalesce(json_extract(checkpoint,'$.next'),'')
		  FROM runs WHERE (scope='work:'||?1 OR (target_kind='work' AND target=?1)) AND json_valid(checkpoint)
		  AND json_extract(checkpoint,'$.summary') IS NOT NULL
	), ranked AS (SELECT *, row_number() OVER(PARTITION BY kind ORDER BY recorded_at DESC,id DESC) n FROM facts)
	SELECT kind,id,summary,recorded_at,next FROM ranked WHERE n=1 ORDER BY recorded_at DESC,id DESC`, w.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f workFact
		if err := rows.Scan(&f.Kind, &f.ID, &f.Summary, &f.RecordedAt, &f.Next); err != nil {
			rows.Close()
			return nil, err
		}
		p.Latest = append(p.Latest, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Report each environment and covered target separately. A more recent rollback or
	// correction replaces the older result only for the targets it actually covers.
	rows, err = db.QueryContext(ctx, `WITH scoped AS (
		SELECT v.kind,v.id,v.summary,v.observed_at,v.environment,t.target_id,coalesce(a.title,w.title,t.target_id) title,v.verdict,
            coalesce(json_extract(v.details_json,'$.next_owner'),'') owner, coalesce(json_extract(v.details_json,'$.next_action'),'') action,
			row_number() OVER(PARTITION BY v.kind,v.environment,t.target_id ORDER BY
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
	)
	SELECT kind,id,summary,observed_at,environment,target_id,title,verdict,owner,action FROM scoped WHERE n=1 ORDER BY observed_at DESC,target_id`, w.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f stageFact
		if err := rows.Scan(&f.Kind, &f.ID, &f.Summary, &f.RecordedAt, &f.Environment, &f.Target, &f.Title, &f.Verdict, &f.Owner, &f.Next); err != nil {
			rows.Close()
			return nil, err
		}
		p.Stages = append(p.Stages, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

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
			if last.Next != "" && last.Owner != "" && (len(p.Latest) == 0 || p.Latest[0].RecordedAt <= last.RecordedAt) {
				p.NextOwner, p.NextAction, p.NextEvidenceID = last.Owner, last.Next, last.ID
			}
		}
	}
	return p, nil
}
