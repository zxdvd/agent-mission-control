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

const gitlabMergeTiming = "gitlab_merged"

// A pause or completed observation increments the schedule revision after arming.
const boundMergeArmKeySQL = `'schedule:'||s.id||':'||(s.revision-(s.state IN ('paused','completed')))||':'||replace(s.timing_kind,'_merged','_merge_armed')`

func isMergeWait(kind string) bool {
	return kind == gitlabMergeTiming || kind == gerritMergeTiming
}

func mergeWaitSubjectName(kind string) string {
	if kind == gerritMergeTiming {
		return "Gerrit change"
	}
	return "GitLab MR"
}

func prepareMergeWait(ctx context.Context, tx *sql.Tx, s *Schedule, c scheduleChange, created bool, now time.Time) (bool, error) {
	// Only allow the fields for this fixed operation. A new dispatch option
	// must not silently gain authority over an existing read-only wait.
	allowed := scheduleChange{RequestID: c.RequestID, modelAuthority: c.modelAuthority, matchGitLabWatch: c.matchGitLabWatch, matchGerritWatch: c.matchGerritWatch}
	if created {
		timing, field, artifact := gitlabMergeTiming, "when_gitlab_merged", c.WhenGitLabMerged
		if c.WhenGerritMerged != nil {
			timing, field, artifact = gerritMergeTiming, "when_gerrit_merged", c.WhenGerritMerged
			allowed.WhenGerritMerged = artifact
		} else {
			allowed.WhenGitLabMerged = artifact
		}
		allowed.TargetKind, allowed.Target = c.TargetKind, c.Target
		allowed.ReturnToManager, allowed.mergeReturn = c.ReturnToManager, c.mergeReturn
		if c != allowed || c.TargetKind == nil || *c.TargetKind != "work" || c.Target == nil || artifact == nil {
			return false, invalid("a merge wait accepts target_kind=work, target, " + field + " and optional request_id or return_to_manager")
		}
		s.TargetKind, s.Target, s.Role = "work", strings.TrimSpace(*c.Target), "worker"
		s.TimingKind, s.TimingSpec, s.Timezone = timing, strings.TrimSpace(*artifact), "UTC"
		s.Prompt = "Record the confirmed GitLab merge on this Work."
		if timing == gerritMergeTiming {
			s.Prompt = "Record the confirmed Gerrit merge on this Work."
		}
	} else {
		allowed.Revision, allowed.State = c.Revision, c.State
		if !isMergeWait(s.TimingKind) || c != allowed || c.State == nil {
			return false, invalid("a merge wait only accepts a state change, revision and request_id")
		}
		if s.TimingKind == gerritMergeTiming && c.matchGerritWatch != nil && c.Revision == nil {
			return false, invalid("a Gerrit merge wait state change requires its current revision")
		}
		if *c.State == s.State {
			return false, nil
		}
		if s.State == "cancelled" {
			return false, conflict("a cancelled merge wait cannot be changed")
		}
		if s.State == "completed" {
			if s.LastDispatchAt == "" {
				if s.TimingKind == gerritMergeTiming {
					return false, conflict("the Gerrit merge wait has already ended")
				}
				return false, conflict("the GitLab merge wait has already ended")
			}
			var outstanding bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_events WHERE schedule_id=? AND state IN ('queued','parked','claimed'))`, s.ID).Scan(&outstanding); err != nil {
				return false, err
			}
			if !outstanding {
				return false, conflict("the merge follow-up has already settled")
			}
			if *c.State == "paused" {
				return false, conflict("the merge follow-up has already queued; cancel it explicitly to withdraw it")
			}
		}
		switch *c.State {
		case "cancelled", "paused":
			s.State = *c.State
			return true, nil
		case "active":
			if s.LastDispatchAt != "" {
				return false, conflict("this one-shot merge wait has already fired")
			}
			s.State = "active"
		default:
			return false, invalid("state must be active, paused or cancelled")
		}
	}
	subject := mergeWaitSubjectName(s.TimingKind)
	var uri, mode string
	err := tx.QueryRowContext(ctx, `SELECT id,uri,management_mode FROM artifacts WHERE id=COALESCE((SELECT artifact_id FROM artifact_redirects WHERE id=?),?)`, s.TimingSpec, s.TimingSpec).Scan(&s.TimingSpec, &uri, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return false, conflict("merge wait requires a registered " + subject)
	}
	if err != nil {
		return false, err
	}
	if s.TimingKind == gitlabMergeTiming && c.matchGitLabWatch != nil && !(*c.matchGitLabWatch)(uri) {
		return false, conflict("the configured GitLab Watch does not cover this MR")
	}
	managed := mode == "managed"
	if managed {
		if c.mergeReturn == nil || c.mergeReturn.GrantRevision == 0 || c.mergeReturn.Work != s.Target {
			return false, conflict("a managed review needs an explicit merge return to its continuing project Manager")
		}
		revision, err := reviewWorkRevision(ctx, tx, c.mergeReturn.Project, s.Target)
		if err != nil {
			return false, err
		}
		if revision == 0 {
			return false, conflict("managed review Work must be open in this project and without another active executor or manual hold")
		}
	}
	proof, err := currentMergeDetail(ctx, tx, s.TimingKind, s.Target, s.TimingSpec, managed)
	if err != nil {
		return false, err
	}
	if proof.merge != "open" {
		return false, conflict("merge wait requires an active Work directly linked to an eligible " + subject + " with fresh, dated, open Watch detail")
	}
	if s.TimingKind == gerritMergeTiming && (c.matchGerritWatch == nil || !proof.gerrit.coveredBy(*c.matchGerritWatch, uri)) {
		return false, conflict("the configured Gerrit Watch does not cover this change")
	}
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schedules WHERE timing_kind=? AND timing_spec=? AND target=? AND id<>? AND state IN ('active','paused'))`, s.TimingKind, s.TimingSpec, s.Target, s.ID).Scan(&exists)
	if err != nil {
		return false, err
	}
	if exists {
		if s.TimingKind == gerritMergeTiming {
			return false, conflict("a merge wait already exists for this Work and change")
		}
		return false, conflict("a merge wait already exists for this Work and MR")
	}
	revision := s.Revision
	if !created {
		revision++
	}
	kind := mergeWaitEvent(s.TimingKind, "_merge_armed")
	payload := map[string]any{"work_id": s.Target, "artifact_id": s.TimingSpec, "schedule_id": s.ID, "baseline_at": proof.providerAt}
	if c.mergeReturn != nil {
		payload["manager_return"] = c.mergeReturn
	}
	if managed {
		payload["managed_review"] = true
	}
	if s.TimingKind == gerritMergeTiming {
		payload["gerrit"] = proof.gerrit
		payload["baseline_observed_at"] = proof.observedAt
	}
	_, _, err = insertEvent(ctx, tx, mergeWaitArmKey(s.ID, revision, kind), kind, "", marshal(payload), false, stamp(now))
	return true, err
}

func mergeWaitEvent(timing, suffix string) string {
	return "schedule." + strings.TrimSuffix(timing, "_merged") + suffix
}

func mergeWaitArmKey(schedule string, revision int, kind string) string {
	return fmt.Sprintf("schedule:%s:%d:%s", schedule, revision, strings.TrimPrefix(kind, "schedule."))
}

type mergeDetail struct {
	merge, providerAt, mergedAt, observedAt string
	mergeSource                             string
	gerrit                                  gerritMergeSubject
}

const managedMergeTargetSQL = `(a.management_mode='managed' AND a.primary_followup_kind='work' AND a.primary_followup_ref=l.work_id)`

func matchesMergeWaitTarget(ctx context.Context, q queryer, work, artifact string, managed bool) (bool, error) {
	var valid bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifacts a JOIN artifact_links l ON l.artifact_id=a.id
		WHERE a.id=? AND l.work_id=? AND NOT a.hidden
		AND CASE WHEN ? THEN `+managedMergeTargetSQL+` ELSE a.management_mode='tracked' END)`, artifact, work, managed).Scan(&valid)
	return valid, err
}

func currentMergeDetail(ctx context.Context, q queryer, timing, work, artifact string, managed bool) (mergeDetail, error) {
	if valid, err := matchesMergeWaitTarget(ctx, q, work, artifact, managed); err != nil || !valid {
		return mergeDetail{}, err
	}
	if timing == gerritMergeTiming {
		return gerritMergeDetail(ctx, q, work, artifact)
	}
	return gitlabMergeDetail(ctx, q, work, artifact)
}

// gitlabMergeDetail reports dated Watch detail for this exact Work-MR link.
// Unknown, stale or contradictory facts cannot arm a wait or authorize a result.
func gitlabMergeDetail(ctx context.Context, q queryer, work, artifact string) (mergeDetail, error) {
	var proof mergeDetail
	var lastOpen, listedMergedSince string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(json_extract(a.snapshot_json,'$.merge'),''),a.external_updated_at,
      COALESCE(json_extract(a.snapshot_json,'$.merged_at'),''),a.observed_at,
      COALESCE(json_extract(a.snapshot_json,'$.gitlab_last_open_at'),''),
      CASE WHEN json_extract(a.snapshot_json,'$.discovered_merge')='merged'
        THEN COALESCE(json_extract(a.snapshot_json,'$.discovered_merge_since'),json_extract(a.snapshot_json,'$.discovered_merge_updated_at'),'')
        ELSE '' END FROM artifacts a
		WHERE a.id=? AND a.kind='gitlab_mr' AND NOT a.hidden AND a.observation_supported
      AND a.sync_status='synced' AND json_extract(a.snapshot_json,'$.provider')='gitlab'
      AND (`+platform.SCMActionDetailActivitySQL("a")+`) IS NOT NULL
      AND COALESCE(json_extract(a.snapshot_json,'$.discovered_updated_at'),'')<=a.external_updated_at
      AND EXISTS(SELECT 1 FROM artifact_links l JOIN work_items w ON w.id=l.work_id
	      WHERE l.artifact_id=a.id AND w.id=? AND w.status IN ('open','backlog'))`, artifact, work).
		Scan(&proof.merge, &proof.providerAt, &proof.mergedAt, &proof.observedAt, &lastOpen, &listedMergedSince)
	if errors.Is(err, sql.ErrNoRows) {
		return mergeDetail{}, nil
	}
	if err != nil {
		return mergeDetail{}, err
	}
	now := time.Now()
	provider, err := time.Parse(time.RFC3339Nano, proof.providerAt)
	observed, observeErr := time.Parse(time.RFC3339Nano, proof.observedAt)
	if err != nil || observeErr != nil || provider.After(now) || proof.merge == "open" && provider.Before(now.Add(-platform.SCMActivityWindow())) || observed.Before(platform.SCMDetailFreshnessCutoff(now, proof.merge == "merged")) || observed.After(now) {
		return mergeDetail{}, nil
	}
	proof.providerAt, proof.observedAt = stamp(provider), stamp(observed)
	if proof.merge == "merged" {
		merged, err := time.Parse(time.RFC3339Nano, proof.mergedAt)
		if err != nil || merged.After(provider) || merged.IsZero() {
			return mergeDetail{}, nil
		}
		// A later activity update does not change when the MR actually merged.
		// A dated open at/after, or a dated merged listing before, contradicts that instant.
		if lastOpen != "" {
			open, err := time.Parse(time.RFC3339Nano, lastOpen)
			if err != nil || !merged.After(open) {
				return mergeDetail{}, nil
			}
		}
		if listedMergedSince != "" {
			listed, err := time.Parse(time.RFC3339Nano, listedMergedSince)
			if err != nil || merged.After(listed) {
				return mergeDetail{}, nil
			}
		}
		proof.mergedAt = stamp(merged)
	}
	return proof, nil
}

type mergeWaitArm struct {
	Return             *managerReturn `json:"manager_return,omitempty"`
	Managed            bool           `json:"managed_review,omitempty"`
	armedAt            string
	BaselineAt         string             `json:"baseline_at"`
	BaselineObservedAt string             `json:"baseline_observed_at"`
	Gerrit             gerritMergeSubject `json:"gerrit"`
}

// Reuse the immutable arm receipt at both release and claim; resuming creates
// a new baseline and moves the boundary past all time spent paused.
func readMergeWaitArm(ctx context.Context, q queryer, timing, schedule string, revision int) (mergeWaitArm, error) {
	var arm mergeWaitArm
	var payload string
	kind := mergeWaitEvent(timing, "_merge_armed")
	err := q.QueryRowContext(ctx, `SELECT observed_at,payload FROM events WHERE source_key=? AND kind=?`, mergeWaitArmKey(schedule, revision, kind), kind).Scan(&arm.armedAt, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return mergeWaitArm{}, nil
	}
	if err != nil {
		return mergeWaitArm{}, err
	}
	if err := json.Unmarshal([]byte(payload), &arm); err != nil {
		return mergeWaitArm{}, nil
	}
	baseline, baselineErr := time.Parse(time.RFC3339Nano, arm.BaselineAt)
	armed, armedErr := time.Parse(time.RFC3339Nano, arm.armedAt)
	if baselineErr != nil || armedErr != nil || baseline.IsZero() || armed.IsZero() || baseline.After(armed) {
		return mergeWaitArm{}, nil
	}
	arm.BaselineAt, arm.armedAt = stamp(baseline), stamp(armed)
	return arm, nil
}

func mergeWaitOutcomeKey(timing, schedule string) string {
	return "schedule:" + schedule + ":" + strings.TrimSuffix(timing, "_merged") + "_merge_before_arm"
}

// MergeWaitOutcome is the evidence that ended a wait without dispatching.
type MergeWaitOutcome struct {
	Reason        string `json:"reason"`
	ArtifactID    string `json:"artifact_id"`
	WorkID        string `json:"work_id"`
	MergedAt      string `json:"merged_at"`
	BaselineAt    string `json:"baseline_at"`
	ArmedAt       string `json:"armed_at"`
	SCMActivityAt string `json:"scm_activity_at"`
	ObservedAt    string `json:"observed_at"`
	MergeSource   string `json:"merge_source,omitempty"`
}

// ObserveGitLabMerge settles only an explicitly armed wait. Watch detail, the
// schedule transition and its receipt commit together.
func ObserveGitLabMerge(ctx context.Context, tx *sql.Tx, artifact string) error {
	return settleMergeWait(ctx, tx, gitlabMergeTiming, artifact)
}

func settleMergeWait(ctx context.Context, tx *sql.Tx, timing, artifact string) error {
	schedules, err := scanList(ctx, tx, "SELECT "+scheduleColumns+` FROM schedules s WHERE timing_kind=? AND timing_spec=? AND state='active'`, scanSchedule, timing, artifact)
	if err != nil {
		return err
	}
	for _, s := range schedules {
		arm, err := readMergeWaitArm(ctx, tx, timing, s.ID, s.Revision)
		if err != nil {
			return err
		}
		if arm.armedAt == "" || arm.Managed && (arm.Return == nil || arm.Return.GrantRevision == 0 || arm.Return.Work != s.Target) {
			continue
		}
		proof, err := currentMergeDetail(ctx, tx, timing, s.Target, artifact, arm.Managed)
		if err != nil {
			return err
		}
		if proof.merge != "merged" || proof.mergedAt <= arm.BaselineAt ||
			timing == gerritMergeTiming && !gerritMergeFollowsBaseline(proof, arm) {
			continue
		}
		now := nowStamp()
		if arm.Managed {
			valid, err := validManagedMergeOwner(ctx, tx, artifact, *arm.Return, true)
			if err != nil {
				return err
			}
			if !valid {
				if _, err := changeSchedule(ctx, tx, s.ID, scheduleChange{State: stringPointer("cancelled")}, time.Now()); err != nil {
					return err
				}
				continue
			}
		}
		dispatchedAt := ""
		subject := mergeWaitSubjectName(timing)
		if proof.mergedAt <= arm.armedAt {
			kind := mergeWaitEvent(timing, "_merge_before_arm")
			outcome := MergeWaitOutcome{Reason: "merged_before_arm", ArtifactID: artifact, WorkID: s.Target,
				MergedAt: proof.mergedAt, BaselineAt: arm.BaselineAt, ArmedAt: arm.armedAt, SCMActivityAt: proof.providerAt, ObservedAt: proof.observedAt, MergeSource: proof.mergeSource}
			_, created, err := insertEvent(ctx, tx, mergeWaitOutcomeKey(timing, s.ID), kind, artifact, marshal(outcome), false, now)
			if err != nil {
				return err
			}
			if created {
				if err := platform.Activity(ctx, tx, kind, s.ID, subject+" merged at or before the wait was armed"); err != nil {
					return err
				}
			}
		} else {
			// The pending input uses the transitioned schedule revision. The
			// immutable arm receipt belongs to the immediately preceding revision.
			payload := map[string]any{"schedule_id": s.ID, "work_id": s.Target, "artifact_id": artifact, "merge": "merged",
				"merged_at": proof.mergedAt, "baseline_at": arm.BaselineAt, "scm_activity_at": proof.providerAt}
			if timing == gerritMergeTiming {
				payload["gerrit"] = proof.gerrit
				payload["merge_source"] = proof.mergeSource
			}
			event, created, err := insertEvent(ctx, tx, "schedule:"+s.ID+":"+timing, "schedule."+timing, "", marshal(payload), true, now)
			if err != nil {
				return err
			}
			if !created {
				continue
			}
			if _, err := enqueue(ctx, tx, s.Dispatch, scopeFor("work", s.Target), event, s.ID, s.Revision+1, "", now); err != nil {
				return err
			}
			provider := "GitLab"
			if timing == gerritMergeTiming {
				provider = "Gerrit"
			}
			if err := platform.Activity(ctx, tx, "schedule."+timing, s.ID, "Confirmed "+provider+" merge queued for "+s.Target); err != nil {
				return err
			}
			dispatchedAt = now
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schedules SET state='completed',revision=revision+1,last_dispatch_at=?,updated_at=? WHERE id=?`, dispatchedAt, now, s.ID); err != nil {
			return err
		}
	}
	return nil
}

// RecheckMergeWaitScope handles loss of a direct link or eligibility in the
// transaction that changes it. A later relink, unhide or Work reopen cannot
// restore an authorization that was withdrawn.
func RecheckMergeWaitScope(ctx context.Context, tx *sql.Tx, work, artifact string) error {
	query := `SELECT s.id,s.state,w.status,EXISTS(SELECT 1 FROM artifacts a JOIN artifact_links l ON l.artifact_id=a.id
      WHERE l.work_id=s.target AND a.id=s.timing_spec AND NOT a.hidden
        AND CASE WHEN EXISTS(SELECT 1 FROM events e WHERE json_extract(e.payload,'$.managed_review')=1
          AND e.source_key=` + boundMergeArmKeySQL + `)
          THEN ` + managedMergeTargetSQL + ` ELSE a.management_mode='tracked' END
        AND a.kind=CASE WHEN s.timing_kind='gerrit_merged' THEN 'gerrit_change' ELSE 'gitlab_mr' END)
      FROM schedules s JOIN work_items w ON w.id=s.target WHERE s.timing_kind IN ('gitlab_merged','gerrit_merged')
      AND (s.state IN ('active','paused') OR s.state='completed' AND EXISTS (
        SELECT 1 FROM pending_events p WHERE p.schedule_id=s.id AND p.state IN ('queued','claimed','parked')))`
	var args []any
	if work != "" {
		query += " AND s.target=?"
		args = append(args, work)
	}
	if artifact != "" {
		query += " AND s.timing_spec=?"
		args = append(args, artifact)
	}
	type scope struct {
		id, state, workState string
		linked               bool
	}
	matches, err := scanList(ctx, tx, query, func(row scanner) (scope, error) {
		var s scope
		err := row.Scan(&s.id, &s.state, &s.workState, &s.linked)
		return s, err
	}, args...)
	if err != nil {
		return err
	}
	for _, s := range matches {
		state := "cancelled"
		if s.linked {
			switch s.workState {
			case "open", "backlog":
				continue
			case "paused":
				if s.state != "completed" {
					state = "paused"
				}
			}
		}
		if state == s.state {
			continue
		}
		if _, err := changeSchedule(ctx, tx, s.id, scheduleChange{State: &state}, time.Now()); err != nil {
			return err
		}
	}
	return nil
}

func cancelProjectManagedMergeWaits(ctx context.Context, tx *sql.Tx, scope string, revision int) error {
	ids, err := scanList(ctx, tx, `SELECT s.id FROM schedules s JOIN events e ON e.source_key=`+boundMergeArmKeySQL+`
		JOIN runs owner ON owner.id=json_extract(e.payload,'$.manager_return.parent_run_id')
		WHERE owner.scope=? AND json_extract(e.payload,'$.managed_review')=1 AND json_extract(e.payload,'$.manager_return.grant_revision')=?
		AND (s.state IN ('active','paused') OR s.state='completed' AND EXISTS(SELECT 1 FROM pending_events p
			WHERE p.schedule_id=s.id AND p.state IN ('queued','claimed','parked')))`, scanString, scope, revision)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := changeSchedule(ctx, tx, id, scheduleChange{State: stringPointer("cancelled")}, time.Now()); err != nil {
			return err
		}
	}
	return nil
}

func repointMergeWaits(ctx context.Context, tx *sql.Tx, from, to string) error {
	// A second alias may already have an independent wait for this same Work.
	// Keep its canonical wait and release no duplicate input.
	duplicates, err := scanList(ctx, tx, `SELECT s.id FROM schedules s WHERE s.timing_kind IN ('gitlab_merged','gerrit_merged')
        AND s.timing_spec IN (?,?) AND (s.state IN ('active','paused') OR s.state='completed' AND EXISTS(
          SELECT 1 FROM pending_events p WHERE p.schedule_id=s.id AND p.state IN ('queued','claimed','parked')))
        AND EXISTS(SELECT 1 FROM schedules other WHERE other.timing_kind=s.timing_kind AND other.target=s.target
          AND other.timing_spec IN (?,?) AND other.timing_spec<>s.timing_spec
          AND (EXISTS(SELECT 1 FROM pending_events p WHERE p.schedule_id=other.id AND p.state='handled')
            OR s.timing_spec=? AND (other.state IN ('active','paused') OR other.state='completed' AND other.last_dispatch_at<>'')))`, scanString, from, to, from, to, from)
	if err != nil {
		return err
	}
	for _, id := range duplicates {
		if _, err := changeSchedule(ctx, tx, id, scheduleChange{State: stringPointer("cancelled")}, time.Now()); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE schedules SET timing_spec=?,updated_at=? WHERE timing_kind IN ('gitlab_merged','gerrit_merged') AND timing_spec=?`, to, nowStamp(), from)
	return err
}

// GitLabMergeWaitMigration indexes exact MR lookups by Watch and accepted details.
const GitLabMergeWaitMigration = `-- +goose Up
CREATE INDEX schedules_gitlab_merge_idx ON schedules(timing_spec,target,state) WHERE timing_kind='gitlab_merged';
`

// GitLabMergeWaitRevisionMigration protects outstanding inputs from revisions
// read before older versions queued them. It preserves the original arm event.
const GitLabMergeWaitRevisionMigration = `-- +goose Up
CREATE TEMP TABLE legacy_gitlab_merge_inputs AS
SELECT p.id AS pending_id, s.id AS schedule_id
FROM pending_events p JOIN schedules s ON s.id=p.schedule_id JOIN events e ON e.id=p.event_id
WHERE s.timing_kind='gitlab_merged' AND s.state='completed' AND s.last_dispatch_at<>''
  AND p.state IN ('queued','claimed','parked') AND p.schedule_revision=s.revision
  AND e.kind='schedule.gitlab_merged' AND e.source_key='schedule:'||s.id||':gitlab_merged';
UPDATE schedules SET revision=revision+1 WHERE id IN (SELECT schedule_id FROM legacy_gitlab_merge_inputs);
UPDATE pending_events SET schedule_revision=schedule_revision+1 WHERE id IN (SELECT pending_id FROM legacy_gitlab_merge_inputs);
DROP TABLE legacy_gitlab_merge_inputs;
`
