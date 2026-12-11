package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const gitlabMergeInput = "schedule.gitlab_merged"
const mergeInputKindsSQL = "('" + gitlabMergeInput + "','" + gerritMergeInput + "')"

func isMergeInput(kind string) bool {
	return kind == gitlabMergeInput || kind == gerritMergeInput
}

type mergeReceipt struct {
	manager                                     *managerReturn
	managed                                     bool
	artifact, uri, observed, merged, providerAt string
	next, acceptance                            string
	source                                      string
	patchset                                    int
}

// Replay the one scheduled input only while its linked, current detail still
// confirms the same merge. A delayed queue delivery cannot refresh old evidence.
func readMergeReceipt(ctx context.Context, q queryer, pending, kind string, gerritWatch GerritWatchMatcher) (mergeReceipt, bool, error) {
	var proof mergeReceipt
	var work, sourceAt, mergedAt, schedule, capturedBaseline, payload string
	var armRevision int
	timing := strings.TrimPrefix(kind, "schedule.")
	err := q.QueryRowContext(ctx, `SELECT w.id,w.continuation_md,w.acceptance_md,a.id,a.uri,s.id,p.schedule_revision-1,
		coalesce(json_extract(e.payload,'$.baseline_at'),''),
		coalesce(json_extract(e.payload,'$.scm_activity_at'),''),coalesce(json_extract(e.payload,'$.merged_at'),''),e.payload
		FROM pending_events p JOIN events e ON e.id=p.event_id JOIN schedules s ON s.id=p.schedule_id
		JOIN work_items w ON w.id=p.target JOIN artifacts a ON a.id=s.timing_spec
		WHERE p.id=? AND p.target_kind='work' AND p.scope='work:'||w.id AND p.role='worker'
		AND s.target_kind='work' AND s.target=w.id AND s.timing_kind=?
		AND s.state='completed' AND s.revision=p.schedule_revision AND NOT e.retired
		AND e.kind=? AND json_extract(e.payload,'$.schedule_id')=s.id
		AND json_extract(e.payload,'$.work_id')=w.id AND json_extract(e.payload,'$.merge')='merged'
		AND (s.timing_kind<>'gerrit_merged' OR e.source_key='schedule:'||s.id||':'||s.timing_kind)
		AND coalesce((SELECT artifact_id FROM artifact_redirects WHERE id=json_extract(e.payload,'$.artifact_id')),
			json_extract(e.payload,'$.artifact_id'))=a.id`, pending, timing, kind).
		Scan(&work, &proof.next, &proof.acceptance, &proof.artifact, &proof.uri, &schedule, &armRevision, &capturedBaseline, &sourceAt, &mergedAt, &payload)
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
	arm, err := readMergeWaitArm(ctx, q, timing, schedule, armRevision)
	if err != nil || arm.armedAt == "" || arm.BaselineAt != capturedBaseline ||
		arm.Managed && (arm.Return == nil || arm.Return.GrantRevision == 0 || arm.Return.Work != work) {
		return proof, false, err
	}
	proof.manager, proof.managed = arm.Return, arm.Managed
	detail, err := currentMergeDetail(ctx, q, timing, work, proof.artifact, arm.Managed)
	if err != nil {
		return proof, false, err
	}
	if detail.merge != "merged" || detail.mergedAt != mergedAt || detail.providerAt < stamp(at) || detail.mergedAt <= arm.armedAt {
		return proof, false, nil
	}
	if timing == gerritMergeTiming {
		var queued struct {
			Source  string             `json:"merge_source"`
			Subject gerritMergeSubject `json:"gerrit"`
		}
		if json.Unmarshal([]byte(payload), &queued) != nil || queued.Subject != detail.gerrit || queued.Source != detail.mergeSource ||
			!detail.gerrit.coveredBy(gerritWatch, proof.uri) || !gerritMergeFollowsBaseline(detail, arm) {
			return proof, false, nil
		}
		proof.source, proof.patchset = detail.mergeSource, detail.gerrit.Patchset
	}
	proof.merged, proof.providerAt, proof.observed = detail.mergedAt, detail.providerAt, detail.observedAt
	return proof, true, nil
}

func runMergeFollowup(ctx context.Context, tx *sql.Tx, input queuedInput, gerritWatch GerritWatchMatcher) error {
	started := nowStamp()
	receipt, confirmed, err := readMergeReceipt(ctx, tx, input.id, input.kind, gerritWatch)
	if err != nil {
		return err
	}
	if receipt.managed {
		valid, err := validManagedMergeOwner(ctx, tx, receipt.artifact, *receipt.manager, false)
		if err != nil {
			return err
		}
		if !valid {
			_, err = tx.ExecContext(ctx, "UPDATE pending_events SET state='cancelled',updated_at=? WHERE id=? AND state='queued'", started, input.id)
			return err
		}
	}
	if !confirmed {
		// Keep the same input and give ready Work a turn while Watch refreshes the evidence.
		_, err = tx.ExecContext(ctx, "UPDATE pending_events SET updated_at=? WHERE id=?", stamp(time.Now().Add(30*time.Second)), input.id)
		return err
	}
	summary := fmt.Sprintf("已核对 Watch 保存的 GitLab MR 详情 %s（%s）。合并时间 %s，来源更新时间 %s，PMC 观察时间 %s。", receipt.uri, receipt.artifact, receipt.merged, receipt.providerAt, receipt.observed)
	prompt := "核对关联 GitLab MR 的合并记录并交接给原工作。"
	if input.kind == gerritMergeInput {
		source := "Gerrit REST submitted"
		if receipt.source == "ssh_submit_approval" {
			source = "Gerrit SSH SUBM"
		}
		summary = fmt.Sprintf("已核对 Watch 保存的 Gerrit Change 详情 %s（%s，Patch Set %d）。%s 合并时间 %s，来源更新时间 %s，PMC 观察时间 %s。", receipt.uri, receipt.artifact, receipt.patchset, source, receipt.merged, receipt.providerAt, receipt.observed)
		prompt = "核对关联 Gerrit Change 的合并记录并交接给原工作。"
	}
	if strings.TrimSpace(receipt.acceptance) != "" {
		summary += " 原事项的验收要求为「" + receipt.acceptance + "」。"
	}
	id := platform.ID("R")
	ended := nowStamp()
	cp := checkpoint{Summary: summary}
	if receipt.next != "" {
		cp.Next = &receipt.next
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO runs
		(id,target_kind,target,scope,role,profile,prompt,status,attempt,requested_at,started_at,ended_at,created_at,updated_at,checkpoint)
		VALUES(?,'work',?,?,'worker',?,?,'finished',1,(SELECT created_at FROM pending_events WHERE id=?),?,?,?,?,?)`,
		id, input.Target, input.scope, platform.MergeCheckProfile, prompt, input.id,
		started, ended, started, ended, marshal(cp))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO run_inputs(run_id,pending_id) VALUES(?,?)", id, input.id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE pending_events SET state='handled',updated_at=? WHERE id=?", ended, input.id); err != nil {
		return err
	}
	if receipt.manager != nil && receipt.manager.Work == input.Target {
		result := managerResult{managerReturn: *receipt.manager, Input: input.id, Child: id, ChildAttempt: 1, ManagedMerge: receipt.managed}
		if err := enqueueManagerResult(ctx, tx, result, input.schedule, input.revision, ended); err != nil {
			return err
		}
	}
	return platform.Activity(platform.WithActor(ctx, id), tx, "run.finished", id, summary)
}

func validManagedMergeReturn(ctx context.Context, tx *sql.Tx, schedule string, ref managerReturn) (bool, error) {
	artifact, err := optionalString(tx.QueryRowContext(ctx, `SELECT timing_spec FROM schedules WHERE id=? AND target=? AND state='completed'`, schedule, ref.Work))
	if err != nil || artifact == "" {
		return false, err
	}
	return validManagedMergeOwner(ctx, tx, artifact, ref, true)
}

func validManagedMergeOwner(ctx context.Context, tx *sql.Tx, artifact string, ref managerReturn, allowOwnChild bool) (bool, error) {
	if valid, err := matchesMergeWaitTarget(ctx, tx, ref.Work, artifact, true); err != nil || !valid {
		return false, err
	}
	parent, native, err := ref.destination(ctx, tx)
	if err != nil || native == "" {
		return false, err
	}
	// Observation and delivery to the same owner tolerate that grant's verified
	// child. Writing the original Work receipt requires a free Work scope.
	ownerScope := ""
	if allowOwnChild {
		ownerScope = parent.scope
	}
	revision, err := reviewWorkRevisionWithChild(ctx, tx, ref.Project, ref.Work, ownerScope, ref.GrantRevision)
	return revision > 0, err
}
