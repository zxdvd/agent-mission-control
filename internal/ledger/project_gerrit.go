package ledger

import (
	"reflect"
	"strings"
	"time"
)

func projectGerritSCMChanges(before, incoming, after map[string]any, previousRead, checkedAt string) ([]string, bool) {
	// A verified Watch read (including a new source configuration) establishes
	// the baseline. Unverified detail can still update the read-only view.
	for _, field := range []string{"gerrit_watch_key", "gerrit_watch_scope", "gerrit_project", "change_id"} {
		previous := snapshotString(before, field)
		if previous == "" || previous != snapshotString(after, field) {
			return nil, false
		}
	}
	changes, changed := projectSCMChanges(before, incoming)
	if snapshotString(incoming, "merge") != "open" {
		return changes, changed
	}
	patch := snapshotInteger(incoming, "patchset")
	samePatch := patch == snapshotInteger(before, "patchset") &&
		snapshotString(incoming, "revision") == snapshotString(before, "revision") &&
		snapshotString(incoming, "branch") == snapshotString(before, "branch")
	oldVotes, votes := confirmedGerritVotes(before), confirmedGerritVotes(incoming)
	votesChanged := samePatch && oldVotes != nil && votes != nil && !reflect.DeepEqual(oldVotes, votes)
	if votesChanged || projectReviewAssignmentChanged(before, incoming) || hasNewGerritComment(before, incoming, patch, previousRead, checkedAt) {
		changes = append(changes, "review")
	}
	wasConflict, previouslyKnown := before["gerrit_conflict"].(bool)
	isConflict, currentlyKnown := incoming["gerrit_conflict"].(bool)
	if samePatch && previouslyKnown && currentlyKnown && !wasConflict && isConflict {
		changes = append(changes, "conflict")
	}
	return changes, len(changes) != 0
}

func hasNewGerritComment(before, incoming map[string]any, patch int64, previousRead, checkedAt string) bool {
	previous, previousErr := time.Parse(time.RFC3339Nano, previousRead)
	checked, checkedErr := time.Parse(time.RFC3339Nano, checkedAt)
	if previousErr != nil || checkedErr != nil || patch <= 0 {
		return false
	}
	seen := feedbackItems(before)
	for key, raw := range feedbackItems(incoming) {
		note := raw.(map[string]any)
		kind := snapshotString(note, "kind")
		id, keyed := strings.CutPrefix(key, "gerrit:"+kind+":")
		if !isOneOf(kind, "comment", "message") || !keyed || !knownGerritCommentID(id) || snapshotInteger(note, "patchset") != patch ||
			snapshotString(note, "actor") == "" || snapshotString(note, "body") == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, snapshotString(note, "observed_comment_at"))
		if err != nil || !at.After(previous) || at.After(checked) {
			continue
		}
		old, alreadySeen := seen[key].(map[string]any)
		if !alreadySeen || snapshotString(old, "body") != snapshotString(note, "body") {
			return true
		}
	}
	return false
}

func confirmedGerritVotes(snapshot map[string]any) any {
	labels, ok := snapshot["external_labels"].(map[string]any)
	if !ok {
		return nil
	}
	if snapshotString(snapshot, "transport") != "ssh" {
		return stableLabelFact(labels["Code-Review"])
	}
	if snapshotString(snapshot, "gerrit_vote_coverage") != "complete" {
		return nil
	}
	rows, _ := labels["Code-Review"].([]any)
	votes := make([]any, 0, len(rows))
	for _, row := range rows {
		vote, _ := row.(map[string]any)
		actor, _ := vote["by"].(map[string]any)
		if len(actor) == 0 || vote["value"] == nil {
			return nil
		}
		votes = append(votes, map[string]any{
			"id": actor["_account_id"], "username": actor["username"], "email": actor["email"], "value": vote["value"],
		})
	}
	return stableLabelFact(votes)
}
