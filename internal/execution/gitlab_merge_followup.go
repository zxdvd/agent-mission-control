package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const gitlabMergeInput = "schedule.gitlab_merged"

type gitlabMergeReceipt struct {
	artifact, uri, observed, merged, providerAt string
	next, acceptance                            string
}

// Replay the one scheduled input only while its linked, current detail still
// confirms the same merge. A delayed queue delivery cannot refresh old evidence.
func readGitLabMergeReceipt(ctx context.Context, q queryer, pending string) (gitlabMergeReceipt, bool, error) {
	var proof gitlabMergeReceipt
	var work, sourceAt, mergedAt, schedule, capturedBaseline string
	var armRevision int
	err := q.QueryRowContext(ctx, `SELECT w.id,w.continuation_md,w.acceptance_md,a.id,a.uri,s.id,p.schedule_revision-1,
		coalesce(json_extract(e.payload,'$.baseline_at'),''),
		coalesce(json_extract(e.payload,'$.scm_activity_at'),''),coalesce(json_extract(e.payload,'$.merged_at'),'')
		FROM pending_events p JOIN events e ON e.id=p.event_id JOIN schedules s ON s.id=p.schedule_id
		JOIN work_items w ON w.id=p.target JOIN artifacts a ON a.id=s.timing_spec
		WHERE p.id=? AND p.target_kind='work' AND p.scope='work:'||w.id AND p.role='worker'
		AND s.target_kind='work' AND s.target=w.id AND s.timing_kind='gitlab_merged'
		AND s.state='completed' AND s.revision=p.schedule_revision AND NOT e.retired
		AND e.kind=? AND json_extract(e.payload,'$.schedule_id')=s.id
		AND json_extract(e.payload,'$.work_id')=w.id AND json_extract(e.payload,'$.merge')='merged'
		AND coalesce((SELECT artifact_id FROM artifact_redirects WHERE id=json_extract(e.payload,'$.artifact_id')),
			json_extract(e.payload,'$.artifact_id'))=a.id`, pending, gitlabMergeInput).
		Scan(&work, &proof.next, &proof.acceptance, &proof.artifact, &proof.uri, &schedule, &armRevision, &capturedBaseline, &sourceAt, &mergedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return proof, false, nil
	}
	if err != nil {
		return proof, false, err
	}
	at, err := time.Parse(time.RFC3339Nano, sourceAt)
	if err != nil {
		return proof, false, nil
	}
	detail, err := gitlabMergeDetail(ctx, q, work, proof.artifact)
	if err != nil {
		return proof, false, err
	}
	if detail.merge != "merged" || detail.mergedAt != mergedAt || detail.providerAt < stamp(at) {
		return proof, false, nil
	}
	arm, err := readGitLabMergeArm(ctx, q, schedule, armRevision)
	if err != nil || arm.armedAt == "" || detail.mergedAt <= arm.armedAt || arm.baselineAt != capturedBaseline {
		return proof, false, err
	}
	proof.merged, proof.providerAt, proof.observed = detail.mergedAt, detail.providerAt, detail.observedAt
	return proof, true, nil
}

func runGitLabMergeFollowup(ctx context.Context, tx *sql.Tx, input queuedInput) error {
	started := nowStamp()
	receipt, confirmed, err := readGitLabMergeReceipt(ctx, tx, input.id)
	if err != nil {
		return err
	}
	if !confirmed {
		// Keep the same input and give ready Work a turn while Watch refreshes the evidence.
		_, err = tx.ExecContext(ctx, "UPDATE pending_events SET updated_at=? WHERE id=?", stamp(time.Now().Add(30*time.Second)), input.id)
		return err
	}
	summary := fmt.Sprintf("已核对 Watch 保存的 GitLab MR 详情 %s（%s）。合并时间 %s，来源更新时间 %s，PMC 观察时间 %s。", receipt.uri, receipt.artifact, receipt.merged, receipt.providerAt, receipt.observed)
	if strings.TrimSpace(receipt.acceptance) != "" {
		summary += " 原事项的验收要求为「" + receipt.acceptance + "」。"
	}
	id := platform.ID("R")
	ended := nowStamp()
	_, err = tx.ExecContext(ctx, `INSERT INTO runs
		(id,target_kind,target,scope,role,profile,prompt,status,attempt,requested_at,started_at,ended_at,created_at,updated_at,checkpoint)
		VALUES(?,'work',?,?,'worker',?,?,'finished',1,(SELECT created_at FROM pending_events WHERE id=?),?,?,?,?,?)`,
		id, input.Target, input.scope, platform.MergeCheckProfile, "核对关联 GitLab MR 的合并记录并交接给原工作。", input.id,
		started, ended, started, ended, marshal(checkpoint{Summary: summary, Next: receipt.next}))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO run_inputs(run_id,pending_id) VALUES(?,?)", id, input.id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='handled',updated_at=? WHERE id=?", ended, input.id); err != nil {
		return err
	}
	return platform.Activity(platform.WithActor(ctx, id), tx, "run.finished", id, summary)
}
