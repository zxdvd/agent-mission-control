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

func prepareGitLabMergeWait(ctx context.Context, tx *sql.Tx, s *Schedule, c scheduleChange, created bool, now time.Time) (bool, error) {
	// Only allow the fields for this fixed operation. A new dispatch option
	// must not silently gain authority over an existing read-only wait.
	allowed := scheduleChange{RequestID: c.RequestID, modelAuthority: c.modelAuthority, matchGitLabWatch: c.matchGitLabWatch}
	if created {
		allowed.TargetKind, allowed.Target, allowed.WhenGitLabMerged = c.TargetKind, c.Target, c.WhenGitLabMerged
		if c != allowed || c.TargetKind == nil || *c.TargetKind != "work" || c.Target == nil || c.WhenGitLabMerged == nil {
			return false, invalid("a merge wait accepts target_kind=work, target, when_gitlab_merged and optional request_id")
		}
		s.TargetKind, s.Target, s.Role = "work", strings.TrimSpace(*c.Target), "worker"
		s.TimingKind, s.TimingSpec, s.Timezone = "gitlab_merged", strings.TrimSpace(*c.WhenGitLabMerged), "UTC"
		s.Prompt = "Record the confirmed GitLab merge on this Work."
	} else {
		allowed.Revision, allowed.State = c.Revision, c.State
		if s.TimingKind != "gitlab_merged" || c != allowed || c.State == nil {
			return false, invalid("a merge wait only accepts a state change, revision and request_id")
		}
		if *c.State == s.State {
			return false, nil
		}
		if s.State == "cancelled" {
			return false, conflict("a cancelled merge wait cannot be changed")
		}
		if s.State == "completed" {
			var outstanding bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_events WHERE schedule_id=? AND state IN ('queued','parked','claimed'))`, s.ID).Scan(&outstanding); err != nil {
				return false, err
			}
			if !outstanding {
				return false, conflict("the merge follow-up has already settled")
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
	var uri string
	err := tx.QueryRowContext(ctx, `SELECT id,uri FROM artifacts WHERE id=COALESCE((SELECT artifact_id FROM artifact_redirects WHERE id=?),?)`, s.TimingSpec, s.TimingSpec).Scan(&s.TimingSpec, &uri)
	if errors.Is(err, sql.ErrNoRows) {
		return false, conflict("merge wait requires a registered GitLab MR")
	}
	if err != nil {
		return false, err
	}
	if c.matchGitLabWatch != nil && !(*c.matchGitLabWatch)(uri) {
		return false, conflict("the configured GitLab Watch does not cover this MR")
	}
	merge, baseline, _, err := gitlabMergeDetail(ctx, tx, s.Target, s.TimingSpec)
	if err != nil {
		return false, err
	}
	if merge != "open" {
		return false, conflict("merge wait requires an active Work directly linked to a visible tracked GitLab MR with fresh, dated, open Watch detail")
	}
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schedules WHERE timing_kind='gitlab_merged' AND timing_spec=? AND target=? AND id<>? AND state IN ('active','paused'))`, s.TimingSpec, s.Target, s.ID).Scan(&exists)
	if err != nil {
		return false, err
	}
	if exists {
		return false, conflict("a merge wait already exists for this Work and MR")
	}
	revision := s.Revision
	if !created {
		revision++
	}
	_, _, err = insertEvent(ctx, tx, armKey(s.ID, revision), "schedule.gitlab_merge_armed", "", marshal(map[string]string{"work_id": s.Target, "artifact_id": s.TimingSpec, "schedule_id": s.ID, "baseline_at": baseline}), false, stamp(now))
	return true, err
}

func armKey(schedule string, revision int) string {
	return fmt.Sprintf("schedule:%s:%d:gitlab_merge_armed", schedule, revision)
}

// gitlabMergeDetail reports dated Watch detail for this exact Work-MR link.
// Unknown, stale or contradictory facts cannot arm a wait or authorize a result.
func gitlabMergeDetail(ctx context.Context, q queryer, work, artifact string) (merge, providerAt, mergedAt string, err error) {
	var observed, lastOpen, listedMergedSince string
	err = q.QueryRowContext(ctx, `SELECT COALESCE(json_extract(a.snapshot_json,'$.merge'),''),a.external_updated_at,
      COALESCE(json_extract(a.snapshot_json,'$.merged_at'),''),a.observed_at,
      COALESCE(json_extract(a.snapshot_json,'$.gitlab_last_open_at'),''),
      CASE WHEN json_extract(a.snapshot_json,'$.discovered_merge')='merged'
        THEN COALESCE(json_extract(a.snapshot_json,'$.discovered_merge_since'),json_extract(a.snapshot_json,'$.discovered_merge_updated_at'),'')
        ELSE '' END FROM artifacts a
      WHERE a.id=? AND a.kind='gitlab_mr' AND a.management_mode='tracked' AND NOT a.hidden AND a.observation_supported
      AND a.sync_status='synced' AND json_extract(a.snapshot_json,'$.provider')='gitlab'
      AND (`+platform.SCMActionDetailActivitySQL("a")+`) IS NOT NULL
      AND COALESCE(json_extract(a.snapshot_json,'$.discovered_updated_at'),'')<=a.external_updated_at
      AND EXISTS(SELECT 1 FROM artifact_links l JOIN work_items w ON w.id=l.work_id
          WHERE l.artifact_id=a.id AND w.id=? AND w.status IN ('open','backlog'))`, artifact, work).Scan(&merge, &providerAt, &mergedAt, &observed, &lastOpen, &listedMergedSince)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	now := time.Now()
	provider, err := time.Parse(time.RFC3339Nano, providerAt)
	checked, checkErr := time.Parse(time.RFC3339Nano, observed)
	if err != nil || checkErr != nil || provider.After(now) || merge == "open" && provider.Before(now.Add(-platform.SCMActivityWindow())) || checked.Before(platform.SCMDetailFreshnessCutoff(now, merge == "merged")) || checked.After(now) {
		return "", "", "", nil
	}
	providerAt = stamp(provider)
	if merge == "merged" {
		merged, err := time.Parse(time.RFC3339Nano, mergedAt)
		if err != nil || merged.After(provider) || merged.IsZero() {
			return "", "", "", nil
		}
		mergedAt = stamp(merged)
		// A later activity update does not change when the MR actually merged.
		// A dated open at/after, or a dated merged listing before, contradicts that instant.
		if mergedAt <= lastOpen || listedMergedSince != "" && mergedAt > listedMergedSince {
			return "", "", "", nil
		}
	}
	return merge, providerAt, mergedAt, nil
}

// Reuse the immutable arm receipt at both release and claim; resuming creates
// a new baseline and moves the boundary past all time spent paused.
func gitlabMergeAfterArm(ctx context.Context, q queryer, schedule string, revision int, mergedAt string) (baseline string, confirmed bool, err error) {
	var armed string
	err = q.QueryRowContext(ctx, `SELECT observed_at,json_extract(payload,'$.baseline_at') FROM events WHERE source_key=? AND kind='schedule.gitlab_merge_armed'`, armKey(schedule, revision)).Scan(&armed, &baseline)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return baseline, mergedAt > armed && mergedAt > baseline, nil
}

// ObserveGitLabMerge releases only an explicitly armed wait. The accepted Watch
// snapshot, release receipt and Work input commit together, including on replay.
func ObserveGitLabMerge(ctx context.Context, tx *sql.Tx, artifact string) error {
	schedules, err := scanList(ctx, tx, "SELECT "+scheduleColumns+` FROM schedules WHERE timing_kind='gitlab_merged' AND timing_spec=? AND state='active'`, scanSchedule, artifact)
	if err != nil {
		return err
	}
	for _, s := range schedules {
		merge, providerAt, mergedAt, err := gitlabMergeDetail(ctx, tx, s.Target, artifact)
		if err != nil {
			return err
		}
		if merge != "merged" {
			continue
		}
		baseline, confirmed, err := gitlabMergeAfterArm(ctx, tx, s.ID, s.Revision, mergedAt)
		if err != nil {
			return err
		}
		if !confirmed {
			continue
		}
		now := nowStamp()
		payload := marshal(map[string]string{"schedule_id": s.ID, "work_id": s.Target, "artifact_id": artifact, "merge": "merged", "merged_at": mergedAt, "baseline_at": baseline, "scm_activity_at": providerAt})
		event, created, err := insertEvent(ctx, tx, "schedule:"+s.ID+":gitlab_merged", gitlabMergeInput, "", payload, true, now)
		if err != nil {
			return err
		}
		if created {
			if _, err = enqueue(ctx, tx, s.Dispatch, scopeFor("work", s.Target), event, s.ID, s.Revision, "", now); err != nil {
				return err
			}
			if err = platform.Activity(ctx, tx, gitlabMergeInput, s.ID, "Confirmed GitLab merge queued for "+s.Target); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE schedules SET state='completed',last_dispatch_at=?,updated_at=? WHERE id=?`, now, now, s.ID); err != nil {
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
      WHERE l.work_id=s.target AND a.id=s.timing_spec AND a.kind='gitlab_mr' AND NOT a.hidden AND a.management_mode='tracked')
      FROM schedules s JOIN work_items w ON w.id=s.target WHERE s.timing_kind='gitlab_merged'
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
				state = "paused"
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

func repointMergeWaits(ctx context.Context, tx *sql.Tx, from, to string) error {
	// A second alias may already have an independent wait for this same Work.
	// Keep its canonical wait and release no duplicate input.
	duplicates, err := scanList(ctx, tx, `SELECT s.id FROM schedules s WHERE s.timing_kind='gitlab_merged'
        AND s.timing_spec IN (?,?) AND (s.state IN ('active','paused') OR s.state='completed' AND EXISTS(
          SELECT 1 FROM pending_events p WHERE p.schedule_id=s.id AND p.state IN ('queued','claimed','parked')))
        AND EXISTS(SELECT 1 FROM schedules other WHERE other.timing_kind='gitlab_merged' AND other.target=s.target
          AND other.timing_spec IN (?,?) AND other.timing_spec<>s.timing_spec
          AND (EXISTS(SELECT 1 FROM pending_events p WHERE p.schedule_id=other.id AND p.state='handled')
            OR s.timing_spec=? AND other.state IN ('active','paused','completed')))`, scanString, from, to, from, to, from)
	if err != nil {
		return err
	}
	for _, id := range duplicates {
		if _, err := changeSchedule(ctx, tx, id, scheduleChange{State: stringPointer("cancelled")}, time.Now()); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE schedules SET timing_spec=?,updated_at=? WHERE timing_kind='gitlab_merged' AND timing_spec=?`, to, nowStamp(), from)
	return err
}

// GitLabMergeWaitMigration indexes exact MR lookups by Watch and accepted details.
const GitLabMergeWaitMigration = `-- +goose Up
CREATE INDEX schedules_gitlab_merge_idx ON schedules(timing_spec,target,state) WHERE timing_kind='gitlab_merged';
`
