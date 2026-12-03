package execution

import (
	"context"
	"database/sql"
	"net/url"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type mergeSuggestion struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	WorkID      string `json:"work_id"`
	WorkTitle   string `json:"work_title"`
	ScheduleID  string `json:"schedule_id"`
	ArtifactID  string `json:"artifact_id"`
	EvidenceURL string `json:"evidence_url"`
	MergedAt    string `json:"merged_at"`
	Reason      string `json:"reason"`
}

// The observer records the transition and settles the wait in one transaction.
// Its queued input only transcribes the merge receipt; it is not acceptance work.
func readProactiveReview(ctx context.Context, db *sql.DB) ([]mergeSuggestion, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	type candidate struct{ work, title, continuation, updated, schedule, artifact, pending, armedAt string }
	candidates, err := scanList(ctx, tx, `SELECT w.id,w.title,w.continuation_md,w.updated_at,s.id,s.timing_spec,p.id,arm.observed_at
		FROM schedules s JOIN pending_events p ON p.schedule_id=s.id AND p.schedule_revision=s.revision
		JOIN events e ON e.id=p.event_id AND e.source_key='schedule:'||s.id||':gitlab_merged' AND json_valid(e.payload)
		JOIN events arm ON arm.source_key='schedule:'||s.id||':'||(s.revision-1)||':gitlab_merge_armed'
			AND arm.kind='schedule.gitlab_merge_armed' AND NOT arm.retired AND json_valid(arm.payload)
			AND json_extract(arm.payload,'$.schedule_id')=s.id AND json_extract(arm.payload,'$.work_id')=s.target
			AND json_extract(arm.payload,'$.artifact_id')=s.timing_spec
		JOIN work_items w ON w.id=s.target
		WHERE s.timing_kind='gitlab_merged' AND s.state='completed' AND s.last_dispatch_at<>''
		AND (p.state='queued' OR (p.state='handled' AND EXISTS(SELECT 1 FROM run_inputs i JOIN runs r ON r.id=i.run_id
			WHERE i.pending_id=p.id AND r.profile=? AND r.status='finished' AND r.target_kind='work' AND r.target=w.id)))
		AND w.status='open' AND w.health<>'blocked' AND trim(w.continuation_md)<>''
		AND EXISTS(SELECT 1 FROM artifact_links l WHERE l.work_id=w.id AND l.artifact_id=s.timing_spec AND l.relation='produces')
		AND NOT EXISTS(SELECT 1 FROM artifact_links l WHERE l.work_id<>w.id AND l.artifact_id=s.timing_spec AND l.relation='produces')
		ORDER BY w.id,s.timing_spec,s.id,p.id`, func(s scanner) (candidate, error) {
		var c candidate
		err := s.Scan(&c.work, &c.title, &c.continuation, &c.updated, &c.schedule, &c.artifact, &c.pending, &c.armedAt)
		return c, err
	}, platform.MergeCheckProfile)
	if err != nil {
		return nil, err
	}
	items := []mergeSuggestion{}
	seen := map[string]bool{}
	for _, c := range candidates {
		proof, ok, err := readMergeReceipt(ctx, tx, c.pending, gitlabMergeInput, nil)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		merged, mergeErr := time.Parse(time.RFC3339Nano, proof.merged)
		armed, armErr := time.Parse(time.RFC3339Nano, c.armedAt)
		updated, err := time.Parse(time.RFC3339Nano, c.updated)
		if mergeErr != nil || armErr != nil || err != nil || updated.After(armed) || merged.Before(time.Now().Add(-platform.SCMActivityWindow())) {
			continue
		}
		step, err := platform.ReadWorkNextStep(ctx, tx, c.work, c.continuation)
		if err != nil {
			return nil, err
		}
		if step == nil || step.Kind != "merged" || step.ArtifactID != c.artifact || step.Source != "detail" {
			continue
		}
		handoff, err := time.Parse(time.RFC3339Nano, step.HandoffAt)
		if err != nil || handoff.After(armed) {
			continue
		}
		arranged, err := workArrangedSinceWait(ctx, tx, c.work, c.schedule, c.pending, c.armedAt)
		if err != nil {
			return nil, err
		}
		id := "gitlab-merged:" + url.QueryEscape(c.work) + ":" + url.QueryEscape(c.artifact) + ":" + proof.merged
		if arranged || seen[id] {
			continue
		}
		seen[id] = true
		items = append(items, mergeSuggestion{ID: id, Kind: "gitlab_merge_wait_satisfied", WorkID: c.work, WorkTitle: c.title,
			ScheduleID: c.schedule, ArtifactID: c.artifact, EvidenceURL: proof.uri, MergedAt: proof.merged,
			Reason: "原工作登记等待的 GitLab MR 已合入，可以核对原交接中的下一步。"})
	}
	return items, tx.Commit()
}

// A later arrangement may predate the merge itself. Compare to the immutable
// arm receipt. When an operator has added evidence, prefer silence to parsing it.
func workArrangedSinceWait(ctx context.Context, tx *sql.Tx, work, schedule, pending, armed string) (bool, error) {
	var arranged bool
	err := tx.QueryRowContext(ctx, `WITH work_artifacts AS (
		SELECT a.id,a.uri FROM artifact_links l JOIN artifacts a ON a.id=l.artifact_id
		WHERE l.work_id=?1 AND l.relation IN ('produces','covers')
	) SELECT EXISTS(
		SELECT 1 FROM schedules WHERE id<>?2 AND ((target_kind='work' AND target=?1) OR (target_kind='artifact' AND target IN (SELECT id FROM work_artifacts)))
		  AND (state IN ('active','paused') OR coalesce(julianday(updated_at)>=julianday(?4),1))
		UNION ALL SELECT 1 FROM pending_events WHERE id<>?3 AND (scope='work:'||?1 OR (target_kind='work' AND target=?1) OR (target_kind='artifact' AND target IN (SELECT id FROM work_artifacts)))
		  AND (state IN ('queued','claimed','parked') OR coalesce(julianday(updated_at)>=julianday(?4),1))
		UNION ALL SELECT 1 FROM runs r WHERE (scope='work:'||?1 OR (target_kind='work' AND target=?1) OR (target_kind='artifact' AND target IN (SELECT id FROM work_artifacts)))
		  AND NOT (profile=?5 AND status='finished' AND EXISTS(SELECT 1 FROM run_inputs i WHERE i.run_id=r.id AND i.pending_id=?3))
		  AND (status IN ('starting','running','unknown','queued') OR needs_review OR manual_hold OR coalesce(julianday(updated_at)>=julianday(?4),1))
		UNION ALL SELECT 1 FROM updates WHERE ((target_type='work' AND target_id=?1)
			OR (target_type='artifact' AND target_id IN (SELECT id FROM work_artifacts))) AND coalesce(julianday(created_at)>=julianday(?4),1)
		UNION ALL SELECT 1 FROM attentions WHERE ((target_type='work' AND target_id=?1)
			OR (target_type='artifact' AND target_id IN (SELECT id FROM work_artifacts))) AND (state='open' OR coalesce(julianday(updated_at)>=julianday(?4),1))
		UNION ALL SELECT 1 FROM work_dependencies d LEFT JOIN work_items dep ON dep.id=d.target
		  WHERE d.work_id=?1 AND coalesce(dep.status,'')<>'done'
		UNION ALL SELECT 1 FROM plan_entries WHERE ((target_type='work' AND target_id=?1)
			OR (target_type='artifact' AND target_id IN (SELECT id FROM work_artifacts))) AND coalesce(julianday(updated_at)>=julianday(?4),1)
		UNION ALL SELECT 1 FROM verifications v WHERE (source_work=?1 OR subject_artifact_id IN (SELECT id FROM work_artifacts) OR subject_uri IN (SELECT uri FROM work_artifacts) OR EXISTS(
			SELECT 1 FROM verification_targets t WHERE t.verification_id=v.id AND ((t.target_kind='work' AND t.target_id=?1) OR (t.target_kind='artifact' AND t.target_id IN (SELECT id FROM work_artifacts)))))
		  AND (coalesce(julianday(created_at)>=julianday(?4),1) OR coalesce(julianday(observed_at)>=julianday(?4),1)
		       OR ((verdict NOT IN ('passed','failed','confirmed','approved','rejected','rolled_back','withdrawn','cancelled')
		            OR coalesce(json_extract(details_json,'$.next_action'),'')<>'')
		           AND NOT EXISTS(SELECT 1 FROM verifications next WHERE next.supersedes=v.id
		             AND next.source_work=v.source_work AND next.subject_uri=v.subject_uri
		             AND NOT EXISTS(SELECT 1 FROM verification_targets old WHERE old.verification_id=v.id AND NOT EXISTS(
		               SELECT 1 FROM verification_targets replacement WHERE replacement.verification_id=next.id
		                 AND replacement.target_kind=old.target_kind AND replacement.target_id=old.target_id)))))
	)`, work, schedule, pending, armed, platform.MergeCheckProfile).Scan(&arranged)
	return arranged, err
}
