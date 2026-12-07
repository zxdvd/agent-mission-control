package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

type deskResume struct {
	ExecutionReport  json.RawMessage `json:"execution_report,omitempty"`
	CreatedAt        string          `json:"created_at"`
	compareLifecycle bool
	mergeReceiptRun  string
	ID               string          `json:"id"`
	Title            string          `json:"title"`
	Continuation     string          `json:"continuation"`
	Reason           string          `json:"reason"`
	Evidence         *resumeEvidence `json:"evidence,omitempty"`
	NextStep         *WorkNextStep   `json:"next_step,omitempty"`
}

type resumeEvidence struct {
	Kind                string `json:"kind"`
	ID                  string `json:"id"`
	Summary             string `json:"summary"`
	Fact                string `json:"fact"`
	Value               string `json:"value,omitempty"`
	RecordedAt          string `json:"recorded_at,omitempty"`
	ChangedWhileWaiting bool   `json:"changed_while_waiting,omitempty"`
}

func readDeskResume(ctx context.Context, tx *sql.Tx) ([]deskResume, error) {
	rows, err := tx.QueryContext(ctx, WorkCandidateSQL+`
		, resumable AS MATERIALIZED (
			SELECT id, title, reason, updated_at, merge_receipt, receipt_id, ended_handoff, stage_next, handoff_at, stage_at, created_at,
				CASE WHEN stage_next<>'' THEN stage_next WHEN ended_handoff THEN '' ELSE saved_next END AS continuation
			FROM work_handoffs WHERE NOT attention AND manual_start='' AND state NOT IN ('running','queued')
		), work_artifacts AS MATERIALIZED (
			SELECT l.work_id, l.artifact_id FROM resumable w JOIN artifact_links l ON l.work_id=w.id
			JOIN artifacts a ON a.id=l.artifact_id WHERE a.hidden=0
			UNION
			SELECT w.id, a.id FROM resumable w JOIN artifacts a
				ON a.primary_followup_kind='work' AND a.primary_followup_ref=w.id AND a.management_mode='managed'
			WHERE a.hidden=0
		), recent_verifications AS NOT MATERIALIZED (
			SELECT id, source_work FROM verifications
			WHERE julianday(observed_at) BETWEEN julianday('now','-7 days') AND julianday('now')
		), work_verifications(work_id, verification_id) AS (
			SELECT w.id, v.id FROM resumable w JOIN recent_verifications v ON v.source_work=w.id
			UNION
			SELECT w.id, v.id FROM resumable w JOIN verification_targets t ON t.target_kind='work' AND t.target_id=w.id
			JOIN recent_verifications v ON v.id=t.verification_id
			UNION
			SELECT l.work_id, v.id FROM work_artifacts l
			JOIN verification_targets t ON t.target_kind='artifact' AND t.target_id=l.artifact_id
			JOIN recent_verifications v ON v.id=t.verification_id
		), evidence(work_id, kind, id, summary, fact, value, recorded_at) AS (
			SELECT w.id, 'update', u.id, u.summary, CASE WHEN u.actor='manager-followup' AND u.kind='finding' THEN 'manager_draft' ELSE 'update' END, '', u.created_at
			FROM resumable w JOIN updates u ON u.target_type='work' AND u.target_id=w.id
			WHERE (u.kind<>'progress' OR json_array_length(u.evidence_refs)>0)
				AND julianday(u.created_at)>=julianday('now','-7 days')
			UNION ALL
			SELECT w.id,'attention',a.id,a.question||' → '||a.answer,'decision','',a.resolved_at FROM resumable w
                JOIN attentions a ON a.target_type='work' AND a.target_id=w.id AND a.state='resolved'
                WHERE a.answer<>'' AND julianday(a.resolved_at)>=julianday('now','-7 days')
            UNION ALL
            SELECT w.id,'run',r.id,json_extract(r.checkpoint,'$.summary'),CASE WHEN r.profile=? THEN r.profile ELSE 'checkpoint' END,'',r.updated_at FROM resumable w
                JOIN runs r ON r.scope='work:'||w.id OR (r.target_kind='work' AND r.target=w.id)
                WHERE json_valid(r.checkpoint) AND json_extract(r.checkpoint,'$.summary') IS NOT NULL AND julianday(r.updated_at)>=julianday('now','-7 days')
            UNION ALL
            SELECT l.work_id, 'verification', v.id, v.summary, v.kind, '', v.observed_at
			FROM work_verifications l JOIN verifications v ON v.id=l.verification_id
			UNION ALL
			SELECT l.work_id, 'artifact', a.id, a.title, e.kind,
				CASE WHEN e.kind='artifact.ci' THEN json_extract(e.payload,'$.current.status')
					WHEN e.kind IN ('artifact.review','artifact.merge') THEN json_extract(e.payload,'$.current')
					WHEN e.kind='artifact.feedback' THEN
						CASE WHEN json_extract(e.payload,'$.previous') IS NULL THEN 'new' ELSE 'updated' END
				END,
				e.observed_at
			FROM work_artifacts l JOIN artifacts a ON a.id=l.artifact_id JOIN events e ON e.artifact_id=a.id
			WHERE a.kind IN ('gitlab_mr','gerrit_change') AND NOT e.retired
				AND e.kind IN ('artifact.revision','artifact.base_revision','artifact.review','artifact.merge','artifact.ci','artifact.feedback')
				AND (json_extract(e.payload,'$.previous') IS NOT NULL OR json_extract(e.payload,'$.prior_observation')=1)
				AND json_extract(e.payload,'$.current') IS NOT NULL
				AND julianday(e.observed_at)>=julianday('now','-7 days')
			UNION ALL
			SELECT w.id, 'artifact', a.id, a.title, 'linked_change', '', ''
			FROM resumable w JOIN work_artifacts l ON l.work_id=w.id JOIN artifacts a ON a.id=l.artifact_id
			WHERE w.continuation<>'' AND a.kind IN ('gitlab_mr','gerrit_change')
		), ranked AS (
			SELECT *, max(CASE WHEN kind='verification' THEN recorded_at END) OVER (PARTITION BY work_id) AS verified_at,
				row_number() OVER (PARTITION BY work_id
				ORDER BY julianday(recorded_at) DESC, recorded_at DESC, id DESC, fact) AS position
			FROM evidence
		)
		SELECT `+ExecutionReportSQL("w.id")+`,w.created_at, w.id, substr(w.title,1,240), substr(w.continuation,1,240), w.reason, w.stage_next='',
			CASE WHEN w.merge_receipt THEN w.receipt_id ELSE '' END,
			coalesce(e.kind,''), coalesce(e.id,''), coalesce(substr(e.summary,1,240),''), coalesce(e.fact,''),
			coalesce(e.value,''), coalesce(e.recorded_at,''),
			coalesce(e.kind='artifact' AND e.recorded_at>w.updated_at AND e.recorded_at > CASE w.reason
				WHEN 'schedule' THEN (SELECT max(s.updated_at) FROM schedules s
					WHERE s.target_kind='work' AND s.target=w.id AND s.state='active')
				WHEN 'external' THEN (SELECT max(a.updated_at) FROM artifacts a
					WHERE a.primary_followup_kind='work' AND a.primary_followup_ref=w.id AND a.management_mode='managed' AND a.hidden=0)
			END AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.scope='work:'||w.id AND r.updated_at>=e.recorded_at)
			AND NOT EXISTS (SELECT 1 FROM pending_events p WHERE p.scope='work:'||w.id AND p.updated_at>=e.recorded_at), 0)
		FROM resumable w LEFT JOIN ranked e ON e.work_id=w.id AND e.position=1
		WHERE w.continuation<>'' OR (e.id IS NOT NULL AND (
			w.reason IN ('schedule','reconcile','parked') OR (NOT w.ended_handoff AND NOT w.merge_receipt
				AND (w.reason='external' OR e.verified_at IS NOT NULL))))
		ORDER BY w.created_at DESC, w.id DESC
		LIMIT 3`, MergeCheckProfile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []deskResume{}
	for rows.Next() {
		var row deskResume
		var evidence resumeEvidence
		var report []byte
		if err := rows.Scan(&report, &row.CreatedAt, &row.ID, &row.Title, &row.Continuation, &row.Reason, &row.compareLifecycle, &row.mergeReceiptRun,
			&evidence.Kind, &evidence.ID, &evidence.Summary, &evidence.Fact, &evidence.Value,
			&evidence.RecordedAt, &evidence.ChangedWhileWaiting); err != nil {
			return nil, err
		}
		row.ExecutionReport = report
		if evidence.ID != "" {
			evidence.Value = resumeChangeValue(evidence.Fact, evidence.Value)
			row.Evidence = &evidence
		}
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range items {
		if !items[i].compareLifecycle {
			continue
		}
		row := &items[i]
		if row.mergeReceiptRun == "" {
			row.NextStep, err = ReadWorkNextStep(ctx, tx, row.ID, row.Continuation)
		} else {
			row.NextStep, err = readDeskMergeReceiptStep(ctx, tx, *row)
		}
		if err != nil {
			return nil, err
		}
	}
	return items, nil
}

func readDeskMergeReceiptStep(ctx context.Context, tx *sql.Tx, row deskResume) (*WorkNextStep, error) {
	var artifact, armedAt string
	err := tx.QueryRowContext(ctx, `SELECT s.timing_spec, arm.observed_at
		FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id
		JOIN schedules s ON s.id=p.schedule_id JOIN events e ON e.id=p.event_id
		JOIN events arm ON arm.source_key='schedule:'||s.id||':'||(p.schedule_revision-1)||':'||replace(s.timing_kind,'_merged','_merge_armed')
		WHERE i.run_id=? AND s.target_kind='work' AND s.target=?
		  AND s.timing_kind IN ('gitlab_merged','gerrit_merged') AND e.kind='schedule.'||s.timing_kind AND NOT e.retired
		  AND NOT arm.retired`, row.mergeReceiptRun, row.ID).Scan(&artifact, &armedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	step, err := readWorkNextStep(ctx, tx, row.ID, row.Continuation, artifact)
	if err != nil || step == nil || step.Kind != "merged" {
		return nil, err
	}
	// An already armed wait must not replace a later instruction when it settles.
	armed, err := time.Parse(time.RFC3339Nano, armedAt)
	handoff, _ := time.Parse(time.RFC3339Nano, step.HandoffAt)
	if err != nil || handoff.After(armed) {
		return nil, nil
	}
	return step, nil
}

func resumeChangeValue(fact, value string) string {
	switch fact {
	case "artifact.merge":
		if slices.Contains([]string{"open", "merged", "closed", "abandoned"}, value) {
			return value
		}
	case "artifact.review":
		if slices.Contains([]string{"not_requested", "pending", "feedback", "approved"}, value) {
			return value
		}
	case "artifact.feedback":
		if value == "new" || value == "updated" {
			return value
		}
	case "artifact.ci":
		switch value {
		case "success", "passed":
			return "passed"
		case "failed", "failure", "error":
			return "failed"
		case "pending", "running", "skipped":
			return value
		case "canceled", "cancelled":
			return "cancelled"
		}
	}
	return ""
}
