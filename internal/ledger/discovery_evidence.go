package ledger

import (
	"context"
	"database/sql"
	"time"
)

// DiscoveryEvidence contains provider list facts that are independent of Watch
// detail. A list response never replaces a revision, review, or CI result.
type DiscoveryEvidence struct {
	Merge     string
	UpdatedAt time.Time
	CreatedAt time.Time
}

// MergeDiscoveryEvidence records authoritative provider list lifecycle and
// creation evidence inside the caller's Discovery transaction. The adapter
// validates creation against the same row's activity time before deduplication.
func MergeDiscoveryEvidence(ctx context.Context, tx *sql.Tx, id string, evidence DiscoveryEvidence) error {
	if evidence.UpdatedAt.IsZero() && evidence.CreatedAt.IsZero() {
		return nil
	}
	a, err := getArtifact(ctx, tx, id)
	if err != nil {
		return err
	}
	snapshot, err := readSnapshot(a.Snapshot)
	if err != nil {
		return err
	}
	changed := mergeDiscoveryLifecycle(snapshot, evidence.Merge, evidence.UpdatedAt)
	if (a.Kind == "gitlab_mr" || a.Kind == "gerrit_change") && evidence.Merge == "open" && !evidence.UpdatedAt.IsZero() {
		field := "gitlab_last_open_at"
		if a.Kind == "gerrit_change" {
			field = "gerrit_last_open_at"
		}
		if openAt := timestamp(evidence.UpdatedAt); changedAfter(openAt, snapshotString(snapshot, field)) {
			snapshot[field] = openAt
			changed = true
		}
	}
	changed = retainProviderCreation(snapshot, evidence.CreatedAt) || changed
	if !changed {
		return nil
	}
	_, err = tx.ExecContext(ctx, "UPDATE artifacts SET snapshot_json=? WHERE id=?", jsonValue(snapshot), a.ID)
	return err
}

func knownLifecycle(state string) bool {
	return isOneOf(state, "open", "merged", "closed", "abandoned")
}

func discoveryLifecycle(snapshot map[string]any) (string, time.Time) {
	state := snapshotString(snapshot, "discovered_merge")
	at, _ := time.Parse(time.RFC3339Nano, snapshotString(snapshot, "discovered_merge_updated_at"))
	if !knownLifecycle(state) || at.IsZero() {
		return "", time.Time{}
	}
	return state, at
}

func discoveryLifecycleSince(snapshot map[string]any, updated time.Time) time.Time {
	since, _ := time.Parse(time.RFC3339Nano, snapshotString(snapshot, "discovered_merge_since"))
	if since.IsZero() || since.After(updated) {
		return updated
	}
	return since
}

func mergeDiscoveryLifecycle(snapshot map[string]any, state string, at time.Time) bool {
	if !knownLifecycle(state) || at.IsZero() {
		return false
	}
	existingState, existingAt := discoveryLifecycle(snapshot)
	if !at.After(existingAt) && !(at.Equal(existingAt) && existingState == "open" && state != "open") {
		return false
	}
	since := at
	if state == existingState {
		since = discoveryLifecycleSince(snapshot, existingAt)
	}
	snapshot["discovered_merge"] = state
	snapshot["discovered_merge_updated_at"] = timestamp(at)
	snapshot["discovered_merge_since"] = timestamp(since)
	return true
}

func retainProviderCreation(snapshot map[string]any, candidate time.Time) bool {
	if candidate.IsZero() {
		return false
	}
	existing, _ := time.Parse(time.RFC3339Nano, snapshotString(snapshot, "external_created_at"))
	if !existing.IsZero() && !candidate.Before(existing) {
		return false
	}
	snapshot["external_created_at"] = timestamp(candidate)
	return true
}

func detailLifecycleConflict(before, incoming map[string]any, external string) (conflict, terminal bool) {
	state, listedAt := discoveryLifecycle(before)
	if listedAt.IsZero() {
		return false, false
	}
	detailState := snapshotString(incoming, "merge")
	detailAt, _ := time.Parse(time.RFC3339Nano, external)
	if detailAt.Before(listedAt) || !knownLifecycle(detailState) {
		return true, false
	}
	if detailAt.Equal(listedAt) && detailState != state {
		return true, state == "open" && detailState != "open"
	}
	return false, false
}
