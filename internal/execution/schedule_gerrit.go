package execution

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const gerritMergeTiming = "gerrit_merged"
const gerritMergeInput = "schedule." + gerritMergeTiming

type gerritMergeSubject struct {
	Key       string `json:"key"`
	Project   string `json:"project"`
	Branch    string `json:"branch"`
	ChangeID  string `json:"change_id"`
	Number    int64  `json:"number"`
	Patchset  int    `json:"patchset"`
	Revision  string `json:"revision"`
	Transport string `json:"transport"`
	Scope     string `json:"scope"`
}

func (s gerritMergeSubject) coveredBy(watch GerritWatchMatcher, uri string) bool {
	return watch != nil && watch(uri, s.Key, s.Project, s.Scope)
}

func (s gerritMergeSubject) follows(open gerritMergeSubject) bool {
	if s.Key != open.Key || s.Project != open.Project || s.Branch != open.Branch ||
		s.ChangeID != open.ChangeID || s.Number != open.Number || s.Scope != open.Scope || s.Transport != open.Transport {
		return false
	}
	return s.Patchset > open.Patchset ||
		s.Patchset > 0 && s.Patchset == open.Patchset && s.Revision == open.Revision
}

func gerritMergeFollowsBaseline(proof mergeDetail, arm mergeWaitArm) bool {
	merged, mergedErr := time.Parse(time.RFC3339Nano, proof.mergedAt)
	baseline, baselineErr := time.Parse(time.RFC3339Nano, arm.BaselineAt)
	observed, observedErr := time.Parse(time.RFC3339Nano, arm.BaselineObservedAt)
	armed, armedErr := time.Parse(time.RFC3339Nano, arm.armedAt)
	if mergedErr != nil || baselineErr != nil || observedErr != nil || armedErr != nil ||
		observed.IsZero() || observed.After(armed) || proof.observedAt <= arm.armedAt || !proof.gerrit.follows(arm.Gerrit) {
		return false
	}
	// Gerrit evidence in the same UTC second cannot order the merge against
	// the open baseline or the operator's arm, even if REST carries fractions.
	return merged.Unix() > baseline.Unix() && merged.Unix() > observed.Unix() && merged.Unix() != armed.Unix()
}

// ObserveGerritMerge applies the one-shot wait only to accepted Watch detail.
func ObserveGerritMerge(ctx context.Context, tx *sql.Tx, artifact string) error {
	return settleMergeWait(ctx, tx, gerritMergeTiming, artifact)
}

func gerritMergeDetail(ctx context.Context, q queryer, work, artifact string) (mergeDetail, error) {
	var proof mergeDetail
	var status, checkedAt, lastOpenAt, lastOpenObservedAt, listedMergedSince string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(json_extract(a.snapshot_json,'$.merge'),''),
		COALESCE(json_extract(a.snapshot_json,'$.gerrit_status'),''),a.external_updated_at,a.observed_at,a.checked_at,
		COALESCE(json_extract(a.snapshot_json,'$.gerrit_merged_at'),''),
		COALESCE(json_extract(a.snapshot_json,'$.gerrit_merge_source'),''),
		COALESCE(json_extract(a.snapshot_json,'$.gerrit_last_open_at'),''),
		COALESCE(json_extract(a.snapshot_json,'$.gerrit_last_open_observed_at'),''),
		CASE WHEN json_extract(a.snapshot_json,'$.discovered_merge')='merged'
		  THEN COALESCE(json_extract(a.snapshot_json,'$.discovered_merge_since'),json_extract(a.snapshot_json,'$.discovered_merge_updated_at'),'')
		  ELSE '' END,
		a.canonical_key,COALESCE(json_extract(a.snapshot_json,'$.gerrit_project'),''),
		COALESCE(json_extract(a.snapshot_json,'$.branch'),''),COALESCE(json_extract(a.snapshot_json,'$.change_id'),''),
		COALESCE(json_extract(a.snapshot_json,'$.change_number'),0),COALESCE(json_extract(a.snapshot_json,'$.patchset'),0),
		COALESCE(json_extract(a.snapshot_json,'$.revision'),''),COALESCE(json_extract(a.snapshot_json,'$.transport'),''),
		COALESCE(json_extract(a.snapshot_json,'$.gerrit_watch_scope'),'')
		FROM artifacts a WHERE a.id=? AND a.kind='gerrit_change' AND a.management_mode='tracked'
		AND NOT a.hidden AND a.observation_supported AND a.sync_status='synced' AND a.observation_started_at=a.observed_at
		AND json_extract(a.snapshot_json,'$.provider')='gerrit'
		AND json_extract(a.snapshot_json,'$.gerrit_watch_key')=a.canonical_key
		AND (`+platform.SCMActionDetailActivitySQL("a")+`) IS NOT NULL
		AND COALESCE(json_extract(a.snapshot_json,'$.discovered_updated_at'),'')<=a.external_updated_at
		AND EXISTS(SELECT 1 FROM artifact_links l JOIN work_items w ON w.id=l.work_id
		  WHERE l.artifact_id=a.id AND w.id=? AND w.status IN ('open','backlog'))`, artifact, work).
		Scan(&proof.merge, &status, &proof.providerAt, &proof.observedAt, &checkedAt, &proof.mergedAt, &proof.mergeSource,
			&lastOpenAt, &lastOpenObservedAt, &listedMergedSince,
			&proof.gerrit.Key, &proof.gerrit.Project, &proof.gerrit.Branch, &proof.gerrit.ChangeID,
			&proof.gerrit.Number, &proof.gerrit.Patchset, &proof.gerrit.Revision, &proof.gerrit.Transport, &proof.gerrit.Scope)
	if errors.Is(err, sql.ErrNoRows) {
		return mergeDetail{}, nil
	}
	if err != nil {
		return mergeDetail{}, err
	}
	subject := proof.gerrit
	if subject.Number <= 0 || subject.Patchset <= 0 || subject.Project == "" || subject.Branch == "" ||
		subject.ChangeID == "" || subject.Revision == "" || subject.Scope == "" ||
		!strings.HasPrefix(subject.Key, "gerrit:") || !strings.HasSuffix(subject.Key, "/"+strconv.FormatInt(subject.Number, 10)) ||
		subject.Transport != "http" && subject.Transport != "ssh" {
		return mergeDetail{}, nil
	}
	now := time.Now()
	provider, providerErr := time.Parse(time.RFC3339Nano, proof.providerAt)
	observed, observedErr := time.Parse(time.RFC3339Nano, proof.observedAt)
	checked, checkedErr := time.Parse(time.RFC3339Nano, checkedAt)
	if providerErr != nil || observedErr != nil || checkedErr != nil || provider.IsZero() || observed.IsZero() || checked.IsZero() ||
		observed.After(checked) || checked.After(now) || provider.After(checked) ||
		observed.Before(platform.SCMDetailFreshnessCutoff(now, proof.merge == "merged")) {
		return mergeDetail{}, nil
	}
	proof.providerAt, proof.observedAt = stamp(provider), stamp(observed)
	if proof.merge == "open" && (status == "NEW" || status == "DRAFT") && !provider.Before(now.Add(-platform.SCMActivityWindow())) {
		return proof, nil
	}
	if proof.merge != "merged" || status != "MERGED" ||
		!(proof.mergeSource == "rest_submitted" && subject.Transport == "http" ||
			proof.mergeSource == "ssh_submit_approval" && subject.Transport == "ssh") {
		return mergeDetail{}, nil
	}
	merged, err := time.Parse(time.RFC3339Nano, proof.mergedAt)
	if err != nil || merged.IsZero() || merged.After(provider) {
		return mergeDetail{}, nil
	}
	for _, lastOpen := range []string{lastOpenAt, lastOpenObservedAt} {
		if lastOpen == "" {
			continue
		}
		open, err := time.Parse(time.RFC3339Nano, lastOpen)
		if err != nil || merged.Unix() <= open.Unix() {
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
	return proof, nil
}

// GerritMergeWaitMigration indexes exact Change lookups by the Watch observer.
const GerritMergeWaitMigration = `-- +goose Up
CREATE INDEX schedules_gerrit_merge_idx ON schedules(timing_spec,target,state) WHERE timing_kind='gerrit_merged';
`
