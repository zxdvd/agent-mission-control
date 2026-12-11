package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// Observation is the result of one provider read. ObservedAt is the time the
// request began, CheckedAt the time it finished, and ExternalUpdatedAt is supplied by the provider.
type Observation struct {
	Repoint                                                 func(context.Context, *sql.Tx, string, string) error
	CanonicalKey, URI, Title, Project, Account              string
	ObservedAt, CheckedAt, ExternalUpdatedAt, Status, Error string
	DiscoveryReasons                                        []string
	Snapshot                                                json.RawMessage
	GerritWatchScope                                        string
	SuppressContinuation                                    bool
	UnconfirmedActivity                                     bool
}

// Observe updates cached facts and their continuation inputs in the caller's transaction.
func Observe(ctx context.Context, tx *sql.Tx, id string, o Observation) (Artifact, error) {
	current, err := getArtifact(ctx, tx, id)
	if err != nil {
		return Artifact{}, err
	}
	if !current.ObservationSupported {
		return Artifact{}, invalid("artifact does not support SCM observations")
	}
	if o.ObservedAt == "" {
		o.ObservedAt = now()
	}
	if o.CheckedAt == "" {
		o.CheckedAt = o.ObservedAt
	}
	for _, field := range []*string{&o.ObservedAt, &o.CheckedAt, &o.ExternalUpdatedAt} {
		if *field == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, *field)
		if err != nil {
			return Artifact{}, invalid("observation timestamps must use RFC3339")
		}
		*field = timestamp(parsed)
	}
	if o.Status == "error" {
		if err := setSyncError(ctx, tx, current, o.ObservedAt, o.CheckedAt, o.Error); err != nil {
			return Artifact{}, err
		}
		if o.UnconfirmedActivity {
			if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET snapshot_json=json_set(snapshot_json,'$.scm_detail_activity_unconfirmed',json('true'))
				WHERE id=? AND observation_started_at=?`, current.ID, o.ObservedAt); err != nil {
				return Artifact{}, err
			}
		}
		return getArtifact(ctx, tx, current.ID)
	}
	if o.Status != "" && o.Status != "synced" {
		return Artifact{}, invalid("invalid observation status")
	}
	if o.CanonicalKey != "" && o.CanonicalKey != current.CanonicalKey {
		if !strings.HasPrefix(current.CanonicalKey, "pending:") {
			if err := setSyncError(ctx, tx, current, o.ObservedAt, o.CheckedAt, "provider resolved this URL to a different external object"); err != nil {
				return Artifact{}, err
			}
			return getArtifact(ctx, tx, current.ID)
		}
		resolved, err := lookupKey(ctx, tx, o.CanonicalKey)
		if err != nil {
			return Artifact{}, err
		}
		if resolved != "" && resolved != current.ID {
			if err = mergeArtifacts(ctx, tx, current.ID, resolved, o.Repoint); err != nil {
				return Artifact{}, err
			}
			current, err = getArtifact(ctx, tx, resolved)
			if err != nil {
				return Artifact{}, err
			}
		} else if _, err := tx.ExecContext(ctx, "UPDATE artifacts SET canonical_key=? WHERE id=?", o.CanonicalKey, current.ID); err != nil {
			return Artifact{}, err
		}
	}
	stale := changedAfter(current.ObservedAt, o.ObservedAt) ||
		o.ExternalUpdatedAt != "" && changedAfter(current.ExternalUpdatedAt, o.ExternalUpdatedAt)
	before, err := readSnapshot(current.Snapshot)
	if err != nil {
		return Artifact{}, err
	}
	incoming, err := readSnapshot(o.Snapshot)
	if err != nil {
		return Artifact{}, err
	}
	conflict, terminal := detailLifecycleConflict(before, incoming, o.ExternalUpdatedAt)
	if stale || conflict && !terminal {
		created, _ := time.Parse(time.RFC3339Nano, snapshotString(incoming, "external_created_at"))
		if retainProviderCreation(before, created) {
			if _, err := tx.ExecContext(ctx, "UPDATE artifacts SET snapshot_json=? WHERE id=?", jsonValue(before), current.ID); err != nil {
				return Artifact{}, err
			}
		}
		if !stale {
			if err := setSyncError(ctx, tx, current, o.ObservedAt, o.CheckedAt, "provider detail has not caught up with its listed lifecycle"); err != nil {
				return Artifact{}, err
			}
		} else if current.Kind == "gerrit_change" && snapshotString(incoming, "provider") == "gerrit" &&
			o.CanonicalKey != "" && changedAfter(o.ObservedAt, current.observationStartedAt) {
			// A later Watch request that cannot confirm the saved provider
			// activity blocks the receipt until Watch obtains consistent detail.
			if err := setSyncError(ctx, tx, current, o.ObservedAt, o.CheckedAt, "Gerrit Watch did not confirm the saved provider activity"); err != nil {
				return Artifact{}, err
			}
		}
		return getArtifact(ctx, tx, current.ID)
	}
	if conflict || changedAfter(current.observationStartedAt, o.ObservedAt) {
		o.GerritWatchScope = ""
	}
	if o.GerritWatchScope != "" && gerritPatchsetConflict(before, incoming, o.CanonicalKey) {
		if err := setSyncError(ctx, tx, current, o.ObservedAt, o.CheckedAt, "Gerrit Watch returned a conflicting current patch set"); err != nil {
			return Artifact{}, err
		}
		return getArtifact(ctx, tx, current.ID)
	}
	after := mergeSnapshot(before, incoming)
	if snapshotString(incoming, "provider") == "gitlab" {
		// Never combine a previous read's merge time with this detail's lifecycle.
		delete(after, "merged_at")
		if mergedAt := snapshotString(incoming, "merged_at"); mergedAt != "" {
			after["merged_at"] = mergedAt
		}
		if o.ExternalUpdatedAt == "" {
			after["scm_detail_activity_unconfirmed"] = true
		}
		if snapshotString(incoming, "merge") == "open" && changedAfter(o.ExternalUpdatedAt, snapshotString(before, "gitlab_last_open_at")) {
			after["gitlab_last_open_at"] = o.ExternalUpdatedAt
		}
	}
	if current.Kind == "gerrit_change" {
		if err := recordGerritWatchDetail(before, incoming, after, o); err != nil {
			if err := setSyncError(ctx, tx, current, o.ObservedAt, o.CheckedAt, err.Error()); err != nil {
				return Artifact{}, err
			}
			return getArtifact(ctx, tx, current.ID)
		}
	}

	if head := snapshotString(before, "revision"); head != "" && head != snapshotString(after, "revision") {
		var reviewed bool
		var account string
		err := tx.QueryRowContext(ctx, deliveryContextSQL+" SELECT "+personalVoteSQL+","+configuredAccountSQL+" FROM artifacts a WHERE a.id=?", append(deliveryContext(), current.ID)...).Scan(&reviewed, &account)
		if err != nil {
			return Artifact{}, err
		}
		if reviewed {
			after["previous_review_head"] = head
			after["previous_review_account"] = account
		}
	}
	if o.ExternalUpdatedAt != "" && !changedAfter(current.observationStartedAt, o.ObservedAt) {
		delete(after, "scm_detail_activity_unconfirmed")
	}
	uri, project := current.URI, current.Project
	if o.URI != "" {
		normalizedURI, _, alias, _, err := identity(ArtifactInput{Kind: current.Kind, URI: o.URI})
		if err != nil {
			return Artifact{}, err
		}
		uri = normalizedURI
		if _, err := tx.ExecContext(ctx, "INSERT INTO artifact_aliases(key,artifact_id) VALUES(?,?) ON CONFLICT(key) DO NOTHING", alias, current.ID); err != nil {
			return Artifact{}, err
		}
	}
	if o.Project != "" {
		project = o.Project
	}
	account, title := current.Account, current.Title
	if o.Account != "" {
		account = o.Account
	}
	// A provider title fills the default URI-based title without overwriting a custom display name.
	if o.Title != "" && (title == "" || title == current.URI || title == snapshotString(before, "title")) {
		title = o.Title
	}
	checked, started, status, lastError := current.CheckedAt, current.observationStartedAt, current.SyncStatus, current.LastError
	if !changedAfter(started, o.ObservedAt) {
		checked, started, status, lastError = o.CheckedAt, o.ObservedAt, "synced", ""
	}
	external := o.ExternalUpdatedAt
	if external == "" {
		external = current.ExternalUpdatedAt
	}
	if err := execution.ExpireSCMObservations(ctx, tx, current.ID); err != nil {
		return Artifact{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET uri=?,title=?,project=?,account=?,discovery_reasons=?,snapshot_json=?,observed_at=?,checked_at=?,observation_started_at=?,sync_status=?,last_error=?,external_updated_at=? WHERE id=?`,
		uri, title, project, account, jsonValue(unionLabels(current.DiscoveryReasons, o.DiscoveryReasons)), jsonValue(after), o.ObservedAt, checked, started, status, lastError, external, current.ID); err != nil {
		return Artifact{}, err
	}
	// An equal-time terminal detail closes the active queue. Other cached detail
	// claims still lack matching lifecycle proof and cannot produce new events.
	if !conflict {
		if o.ExternalUpdatedAt != "" && snapshotString(incoming, "provider") == "gitlab" && snapshotString(incoming, "merge") == "merged" && snapshotString(incoming, "merged_at") != "" {
			if err := execution.ObserveGitLabMerge(ctx, tx, current.ID); err != nil {
				return Artifact{}, err
			}
		}
		if snapshotString(after, "gerrit_watch_key") != "" && snapshotString(after, "gerrit_merged_at") != "" {
			if err := execution.ObserveGerritMerge(ctx, tx, current.ID); err != nil {
				return Artifact{}, err
			}
		}
		suppressContinuation := o.SuppressContinuation
		provider := snapshotString(incoming, "provider")
		if !suppressContinuation && o.ExternalUpdatedAt != "" && o.CanonicalKey != "" && changedAfter(o.ObservedAt, current.ObservedAt) && !changedAfter(current.observationStartedAt, o.ObservedAt) {
			var changes []string
			var changed bool
			var gerrit *execution.GerritSCMObservation
			switch {
			case current.Kind == "gitlab_mr" && provider == "gitlab":
				changes, changed = projectSCMChanges(before, after)
			case current.Kind == "gerrit_change" && provider == "gerrit" && snapshotString(after, "gerrit_watch_key") == o.CanonicalKey:
				changes, changed = projectGerritSCMChanges(before, incoming, after, current.ObservedAt, o.CheckedAt)
				gerrit = &execution.GerritSCMObservation{
					Scope: o.GerritWatchScope, Branch: snapshotString(incoming, "branch"), Patchset: snapshotInteger(incoming, "patchset"),
				}
			}
			if changed {
				suppressContinuation, err = execution.QueueProjectSCMObservation(ctx, tx, current.ID, snapshotString(after, "revision"), snapshotString(after, "base_revision"), o.ObservedAt, snapshotString(after, "merge") == "open", changes, gerrit)
				if err != nil {
					return Artifact{}, err
				}
			}
		}
		if err := recordChanges(ctx, tx, current.ID, o.ObservedAt, before, after, suppressContinuation); err != nil {
			return Artifact{}, err
		}
	}
	return getArtifact(ctx, tx, current.ID)
}

func recordGerritWatchDetail(before, incoming, after map[string]any, o Observation) error {
	// Cached review facts can outlive a request which omitted them. Merge
	// evidence and the authority to use it belong only to this exact read.
	for _, field := range []string{"gerrit_watch_key", "gerrit_watch_scope", "gerrit_merged_at", "gerrit_merge_source", "gerrit_project"} {
		delete(after, field)
	}
	if o.GerritWatchScope == "" || o.CanonicalKey == "" || o.ExternalUpdatedAt == "" || snapshotString(incoming, "provider") != "gerrit" {
		return nil
	}
	for _, field := range []string{"gerrit_project", "gerrit_status", "transport", "branch", "change_id", "revision", "merge"} {
		if strings.TrimSpace(snapshotString(incoming, field)) == "" {
			return nil
		}
	}
	for _, field := range []string{"change_number", "patchset"} {
		if snapshotInteger(incoming, field) <= 0 {
			return nil
		}
	}
	after["gerrit_watch_key"], after["gerrit_watch_scope"] = o.CanonicalKey, o.GerritWatchScope
	after["gerrit_project"] = incoming["gerrit_project"]
	// Retain the last confirmed identity even when a later read cannot
	// attest the current merge proof.
	after["gerrit_patchset_lineage"] = map[string]any{
		"key": o.CanonicalKey, "patchset": incoming["patchset"], "revision": incoming["revision"],
		"project": incoming["gerrit_project"], "branch": incoming["branch"], "change_id": incoming["change_id"],
	}
	switch snapshotString(incoming, "merge") {
	case "open":
		if changedAfter(o.ExternalUpdatedAt, snapshotString(before, "gerrit_last_open_at")) {
			after["gerrit_last_open_at"] = o.ExternalUpdatedAt
		}
		if changedAfter(o.ObservedAt, snapshotString(before, "gerrit_last_open_observed_at")) {
			after["gerrit_last_open_observed_at"] = o.ObservedAt
		}
	case "merged":
		if mergedAt, source := snapshotString(incoming, "gerrit_merged_at"), snapshotString(incoming, "gerrit_merge_source"); mergedAt != "" && source != "" {
			transport := snapshotString(incoming, "transport")
			merged, err := time.Parse(time.RFC3339Nano, mergedAt)
			if err != nil || merged.Unix() <= 0 || changedAfter(mergedAt, o.ExternalUpdatedAt) || changedAfter(o.ExternalUpdatedAt, o.CheckedAt) ||
				snapshotString(incoming, "gerrit_status") != "MERGED" ||
				!(transport == "http" && source == "rest_submitted" || transport == "ssh" && source == "ssh_submit_approval") {
				return nil
			}
			mergedAt = timestamp(merged)
			// Keep dated claims across incomplete refreshes. SSH reports
			// whole seconds, so comparisons across transports use that precision.
			dates, _ := before["gerrit_merge_dates"].(map[string]any)
			for origin := range dates {
				previous, err := time.Parse(time.RFC3339Nano, snapshotString(dates, origin))
				if err != nil || previous.Unix() != merged.Unix() || origin == source && !previous.Equal(merged) {
					return fmt.Errorf("Gerrit Watch returned a conflicting merge time")
				}
			}
			dates = maps.Clone(dates)
			if dates == nil {
				dates = map[string]any{}
			}
			dates[source] = mergedAt
			after["gerrit_merge_dates"] = dates
			after["gerrit_merged_at"], after["gerrit_merge_source"] = mergedAt, source
		}
	}
	return nil
}

func gerritPatchsetConflict(before, incoming map[string]any, canonicalKey string) bool {
	lineage, _ := before["gerrit_patchset_lineage"].(map[string]any)
	if snapshotString(lineage, "key") != canonicalKey {
		return false
	}
	previous, current := snapshotInteger(lineage, "patchset"), snapshotInteger(incoming, "patchset")
	head := snapshotString(incoming, "revision")
	return previous > 0 && current > 0 && head != "" &&
		(current < previous || current == previous && head != snapshotString(lineage, "revision"))
}

func snapshotInteger(snapshot map[string]any, field string) int64 {
	number, _ := snapshot[field].(json.Number)
	value, _ := number.Int64()
	return value
}

func setSyncError(ctx context.Context, tx *sql.Tx, a Artifact, started, checked, message string) error {
	if changedAfter(a.observationStartedAt, started) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE artifacts SET observation_started_at=?,checked_at=?,sync_status='error',last_error=? WHERE id=?", started, checked, message, a.ID); err != nil {
		return err
	}
	if a.SyncStatus == "error" && a.LastError == message {
		return nil
	}
	return platform.Activity(ctx, tx, "artifact.sync_failed", a.ID, message)
}

func readSnapshot(raw json.RawMessage) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var snapshot map[string]any
	if err := decoder.Decode(&snapshot); err != nil || snapshot == nil {
		return nil, invalid("observation snapshot must be a JSON object")
	}
	return snapshot, nil
}

func snapshotString(snapshot map[string]any, field string) string {
	value, _ := snapshot[field].(string)
	return value
}

func mergeSnapshot(before, incoming map[string]any) map[string]any {
	after := make(map[string]any, len(before)+len(incoming))
	for field, value := range before {
		after[field] = value
	}
	if v := snapshotString(incoming, "revision"); v != "" && v != snapshotString(before, "revision") {
		for _, key := range []string{"approvals", "external_labels", "submit_records", "submit_requirements", "feedback", "review", "review_assignment", "patchset", "gitlab_detailed_merge_status"} {
			delete(after, key)
		}
		delete(after, "ci")
		delete(after, "base_revision")
		delete(after, "mergeability")
	}
	// These are per-fetch provider gates and votes. Missing coverage cannot confirm
	// that an older vote or submit requirement is still in effect on the same head.
	if snapshotString(incoming, "provider") == "gerrit" {
		for _, key := range []string{"external_labels", "submit_records", "submit_requirements", "mergeability", "gerrit_mergeable", "gerrit_submittable", "gerrit_conflict"} {
			if incoming[key] == nil {
				delete(after, key)
			}
		}
	}
	for field, value := range incoming {
		if value != nil && field != "ci" && field != "external_created_at" {
			after[field] = value
		}
	}
	if snapshotString(incoming, "provider") == "gerrit" && snapshotString(incoming, "transport") == "http" {
		for _, field := range []string{"feedback_coverage", "gerrit_vote_coverage", "messages"} {
			if incoming[field] == nil {
				delete(after, field)
			}
		}
	}
	if snapshotString(incoming, "provider") == "gerrit" && snapshotString(incoming, "transport") == "ssh" &&
		snapshotString(incoming, "feedback_coverage") == "partial" && sameGerritReviewScope(before, incoming) {
		after["feedback"] = mergePartialGerritFeedback(before, incoming)
		after["comments"] = mergePartialGerritComments(before, incoming)
	}
	created, _ := time.Parse(time.RFC3339Nano, snapshotString(incoming, "external_created_at"))
	retainProviderCreation(after, created)
	if ci, ok := incoming["ci"].(map[string]any); ok {
		if revision := snapshotString(ci, "revision"); revision != "" && revision == snapshotString(after, "revision") {
			after["ci"] = ci
		}
	}
	return after
}

func sameGerritReviewScope(before, incoming map[string]any) bool {
	head, branch, patch := snapshotString(incoming, "revision"), snapshotString(incoming, "branch"), snapshotInteger(incoming, "patchset")
	return head != "" && head == snapshotString(before, "revision") && branch != "" &&
		branch == snapshotString(before, "branch") && patch > 0 && patch == snapshotInteger(before, "patchset")
}

func knownGerritCommentID(id string) bool {
	// Older SSH snapshots fabricated an ID from the date, author and body.
	return id != "" && !(len(id) == len("ssh-")+sha256.Size*2 && strings.HasPrefix(id, "ssh-"))
}

func mergePartialGerritFeedback(before, incoming map[string]any) []any {
	// A missing row in an incomplete read cannot confirm its current state.
	feedback := feedbackItems(incoming)
	votesComplete := snapshotString(incoming, "gerrit_vote_coverage") == "complete"
	for key, item := range feedbackItems(before) {
		fact, _ := item.(map[string]any)
		kind := snapshotString(fact, "kind")
		if _, observed := feedback[key]; observed ||
			kind == "vote" && votesComplete ||
			kind != "vote" && !knownGerritCommentID(strings.TrimPrefix(key, "gerrit:"+kind+":")) {
			continue
		}
		fact = maps.Clone(fact)
		fact["last_known"] = true
		feedback[key] = fact
	}
	ordered := make([]any, 0, len(feedback))
	for _, key := range slices.Sorted(maps.Keys(feedback)) {
		ordered = append(ordered, feedback[key])
	}
	return ordered
}

func mergePartialGerritComments(before, incoming map[string]any) map[string]any {
	// Keep previously identified rows available as history, and distinguish an
	// earlier explicit state from the state supplied by the current read.
	previousStates := make(map[string]bool)
	previousComments, _ := before["comments"].(map[string]any)
	for _, path := range previousComments {
		notes, _ := path.([]any)
		for _, item := range notes {
			note, _ := item.(map[string]any)
			if id := snapshotString(note, "id"); knownGerritCommentID(id) {
				if state, ok := note["unresolved"].(bool); ok {
					previousStates[id] = state
				} else if state, ok := note["last_known_unresolved"].(bool); ok {
					previousStates[id] = state
				}
			}
		}
	}
	currentComments, _ := incoming["comments"].(map[string]any)
	display := make(map[string]any, len(currentComments))
	seen := make(map[string]bool)
	for path, raw := range currentComments {
		notes, _ := raw.([]any)
		withHistory := slices.Clone(notes)
		for i, item := range notes {
			note, _ := item.(map[string]any)
			id := snapshotString(note, "id")
			seen[id] = true
			if state, known := previousStates[id]; known && note["unresolved"] == nil {
				note = maps.Clone(note)
				note["last_known_unresolved"] = state
				withHistory[i] = note
			}
		}
		display[path] = withHistory
	}
	for path, raw := range previousComments {
		notes, _ := raw.([]any)
		for _, item := range notes {
			note, _ := item.(map[string]any)
			id := snapshotString(note, "id")
			if !knownGerritCommentID(id) || seen[id] {
				continue
			}
			note = maps.Clone(note)
			note["last_known"] = true
			current, _ := display[path].([]any)
			display[path] = append(current, note)
			seen[id] = true
		}
	}
	return display
}

func recordChanges(ctx context.Context, tx *sql.Tx, id, observedAt string, before, after map[string]any, suppressContinuation bool) error {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	_, feedbackObserved := before["feedback"].([]any)
	revisionObserved := snapshotString(before, "revision") != ""
	emit := func(kind, key string, previous, current any, actionable bool) error {
		fields := map[string]any{"key": key, "previous": previous, "current": current}
		payload := json.RawMessage(jsonValue(fields))
		digest := sha256.Sum256(append([]byte(observedAt), payload...))
		source := fmt.Sprintf("observer:%s:%s:%x", id, kind, digest)
		if previous == nil && (kind == "feedback" && (feedbackObserved || revisionObserved) || kind == "ci" && revisionObserved) {
			// Capture the prior snapshot alongside the event while preserving its existing identity.
			fields["prior_observation"] = true
			payload = json.RawMessage(jsonValue(fields))
		}
		if err := execution.Observe(ctx, tx, source, "artifact."+kind, id, payload, actionable && !suppressContinuation); err != nil {
			return err
		}
		return platform.Activity(ctx, tx, "artifact."+kind, id, "Observed "+strings.ReplaceAll(kind, "_", " "))
	}
	oldFeedback, newFeedback := feedbackItems(before), feedbackItems(after)
	keys := make([]string, 0, len(newFeedback)+len(oldFeedback))
	for key := range newFeedback {
		keys = append(keys, key)
	}
	for key := range oldFeedback {
		if _, exists := newFeedback[key]; !exists {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		previous, current := oldFeedback[key], newFeedback[key]
		if fact, ok := current.(map[string]any); ok && fact["last_known"] == true {
			continue // A partial read has not observed a change to this fact.
		}
		if fact, ok := previous.(map[string]any); ok && fact["last_known"] == true {
			confirmed := maps.Clone(fact)
			delete(confirmed, "last_known")
			previous = confirmed
		}
		if reflect.DeepEqual(previous, current) {
			continue
		}
		if previous != nil {
			if err := execution.RetireObservations(ctx, tx, id, "artifact.feedback", key); err != nil {
				return err
			}
		}
		kind, actionable := "feedback", current != nil
		if !actionable {
			kind = "feedback_removed"
		}
		if data, ok := current.(map[string]any); ok {
			patch, _ := after["patchset"].(json.Number)
			n, _ := patch.Int64()
			// Legacy facts without a provider are still accepted at the generic observation interface.
			if snapshotString(after, "provider") == "gerrit" {
				// Gerrit review facts only wake a verified original owner. Partial
				// provider detail must not start a generic Artifact Worker.
				actionable = false
			} else if snapshotString(after, "provider") != "" {
				actionable = feedbackStep(json.RawMessage(jsonValue(data)), snapshotString(after, "revision"), int(n)) != ""
			}
		}
		if err := emit(kind, key, previous, current, actionable); err != nil {
			return err
		}
	}
	for _, field := range []string{"revision", "base_revision", "ci", "review", "merge", "mergeability", "external_labels"} {
		value := after[field]
		previous := before[field]
		switch field {
		case "ci":
			// Provider response timestamps and job details can vary while the result remains the same.
			value, previous = ciFact(value), ciFact(previous)
		case "external_labels":
			value, previous = stableLabelFact(value), stableLabelFact(previous)
		}
		if reflect.DeepEqual(previous, value) {
			continue
		}
		if previous != nil && isOneOf(field, "revision", "base_revision", "ci", "review") {
			if err := execution.RetireObservations(ctx, tx, id, "artifact."+field, field); err != nil {
				return err
			}
		}
		actionable := (field == "revision" || field == "base_revision") && previous != nil && value != nil
		if ci, ok := value.(map[string]any); field == "ci" && ok {
			actionable = isOneOf(snapshotString(ci, "status"), "failed", "failure", "error")
		}
		if _, available := after["feedback"]; field == "review" && value == "feedback" && !available && snapshotString(after, "provider") == "" {
			actionable = true
		}
		if err := emit(field, field, previous, value, actionable); err != nil {
			return err
		}
	}
	return nil
}

func feedbackItems(s map[string]any) map[string]any {
	result := make(map[string]any)
	items, _ := s["feedback"].([]any)
	for _, item := range items {
		if data, ok := item.(map[string]any); ok {
			if key := snapshotString(data, "key"); key != "" {
				result[key] = data
			}
		}
	}
	return result
}

func ciFact(value any) any {
	if ci, ok := value.(map[string]any); ok {
		return map[string]any{"status": ci["status"], "revision": ci["revision"], "id": ci["id"]}
	}
	return value
}

// A first detail establishes the baseline. One later read can change several
// related facts. Return only their names and let the owner read the saved proof.
func projectSCMChanges(before, after map[string]any) ([]string, bool) {
	previousHead, head := snapshotString(before, "revision"), snapshotString(after, "revision")
	if previousHead == "" {
		return nil, false
	}
	if head == "" || snapshotString(after, "merge") != "open" {
		return nil, previousHead != head || snapshotString(before, "merge") == "open"
	}
	var changes []string
	previousBase, base := snapshotString(before, "base_revision"), snapshotString(after, "base_revision")
	if head != previousHead || previousBase != "" && base != "" && previousBase != base {
		changes = append(changes, "revision")
	}
	ci := ciFact(after["ci"])
	ciChanged := !reflect.DeepEqual(ciFact(before["ci"]), ci)
	if current, ok := ci.(map[string]any); ciChanged && ok && snapshotString(current, "revision") == head &&
		isOneOf(snapshotString(current, "status"), "success", "passed", "failed", "failure", "error", "canceled", "cancelled", "skipped") {
		changes = append(changes, "ci")
	}
	if snapshotString(after, "provider") == "gerrit" {
		return changes, len(changes) != 0
	}
	previousVotes, votes := projectSCMReviewVotes(before), projectSCMReviewVotes(after)
	votesChanged := previousVotes != nil && votes != nil && !reflect.DeepEqual(previousVotes, votes)
	_, previousFeedback := before["feedback"].([]any)
	_, currentFeedback := after["feedback"].([]any)
	feedbackChanged := previousFeedback && currentFeedback && !reflect.DeepEqual(scopedSCMFeedback(before), scopedSCMFeedback(after))
	if votesChanged || feedbackChanged || projectReviewAssignmentChanged(before, after) {
		changes = append(changes, "review")
	}
	return changes, len(changes) != 0
}

func projectReviewAssignmentChanged(before, after map[string]any) bool {
	previous, current := snapshotString(before, "review_assignment"), snapshotString(after, "review_assignment")
	return isOneOf(previous, "assigned", "not_assigned") && isOneOf(current, "assigned", "not_assigned") && previous != current
}

func projectSCMReviewVotes(snapshot map[string]any) any {
	approvals, _ := snapshot["approvals"].(map[string]any)
	_, approvedKnown := approvals["approved"].(bool)
	_, votersKnown := approvals["approved_by"].([]any)
	if approvedKnown || votersKnown {
		return stableLabelFact(approvals)
	}
	return nil
}

func scopedSCMFeedback(snapshot map[string]any) map[string]any {
	items := feedbackItems(snapshot)
	for key, item := range items {
		if feedbackStep(json.RawMessage(jsonValue(item)), snapshotString(snapshot, "revision"), int(snapshotInteger(snapshot, "patchset"))) == "" {
			delete(items, key)
		}
	}
	return items
}

func stableLabelFact(value any) any {
	switch v := value.(type) {
	case map[string]any:
		labels := make(map[string]any, len(v))
		for field, child := range v {
			if !isOneOf(field, "date", "updated_at", "created_at", "tag") {
				labels[field] = stableLabelFact(child)
			}
		}
		return labels
	case []any:
		labels := make([]string, 0, len(v))
		for _, child := range v {
			labels = append(labels, jsonValue(stableLabelFact(child)))
		}
		slices.Sort(labels)
		return labels
	default:
		return value
	}
}

func mergeArtifacts(ctx context.Context, tx *sql.Tx, fromID, intoID string, repoint func(context.Context, *sql.Tx, string, string) error) error {
	from, err := getArtifact(ctx, tx, fromID)
	if err != nil {
		return err
	}
	into, err := getArtifact(ctx, tx, intoID)
	if err != nil {
		return err
	}
	if from.ID == into.ID {
		return nil
	}
	if from.Kind != into.Kind {
		return conflict("cannot merge artifacts of different kinds")
	}
	mode, targetKind, target, runtime := into.ManagementMode, into.PrimaryFollowupKind, into.PrimaryFollowupRef, into.RuntimeBinding
	fromTarget := from.PrimaryFollowupRef
	if from.PrimaryFollowupKind == "artifact" && fromTarget == from.ID {
		fromTarget = into.ID
	}
	if from.ManagementMode == "managed" {
		if into.ManagementMode == "tracked" {
			mode, targetKind, target, runtime = from.ManagementMode, from.PrimaryFollowupKind, fromTarget, from.RuntimeBinding
		} else if from.PrimaryFollowupKind != targetKind || fromTarget != target || (from.RuntimeBinding != "" && from.RuntimeBinding != runtime) {
			if err := platform.Activity(ctx, tx, "artifact.binding_conflict", into.ID, "Duplicate artifact "+from.ID+" had a different active follow-up binding"); err != nil {
				return err
			}
		}
	}
	facts, health := into, into
	if newerFacts(from, into) {
		facts = from
	}
	if changedAfter(from.observationStartedAt, into.observationStartedAt) {
		health = from
	}
	snapshot, err := mergeSnapshotMetadata(facts, health, from, into)
	if err != nil {
		return err
	}
	title := into.Title
	if title == into.URI && from.Title != from.URI {
		title = from.Title
	}
	if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET title=?,management_mode=?,primary_followup_kind=?,primary_followup_ref=?,runtime_binding=?,hidden=?,snapshot_json=?,project=?,account=?,observed_at=?,checked_at=?,observation_started_at=?,sync_status=?,last_error=?,external_updated_at=?,discovery_reasons=?,revision=?,updated_at=? WHERE id=?`,
		title, mode, targetKind, target, runtime, from.Hidden || into.Hidden, snapshot, facts.Project, facts.Account,
		facts.ObservedAt, health.CheckedAt, health.observationStartedAt, health.SyncStatus, health.LastError, facts.ExternalUpdatedAt,
		jsonValue(unionLabels(from.DiscoveryReasons, into.DiscoveryReasons)), max(from.Revision, into.Revision)+1, now(), into.ID); err != nil {
		return err
	}
	for _, query := range []string{
		`INSERT INTO artifact_links(work_id,artifact_id,relation,note) SELECT work_id,?,relation,note FROM artifact_links WHERE artifact_id=? ON CONFLICT(work_id,artifact_id,relation) DO UPDATE SET note=excluded.note WHERE note=''`,
		`INSERT OR IGNORE INTO artifact_labels(artifact_id,label) SELECT ?,label FROM artifact_labels WHERE artifact_id=?`,
		`INSERT OR IGNORE INTO verification_targets(verification_id,target_kind,target_id) SELECT verification_id,'artifact',? FROM verification_targets WHERE target_kind='artifact' AND target_id=?`,
		`UPDATE artifact_aliases SET artifact_id=? WHERE artifact_id=?`,
		`UPDATE artifact_redirects SET artifact_id=? WHERE artifact_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, query, into.ID, from.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM verification_targets WHERE target_kind='artifact' AND target_id=?", from.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE verifications SET subject_artifact_id=? WHERE subject_artifact_id=?", into.ID, from.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO artifact_redirects(id,artifact_id) VALUES(?,?)", from.ID, into.ID); err != nil {
		return err
	}
	if err := mission.RepointArtifact(ctx, tx, from.ID, into.ID); err != nil {
		return err
	}
	if err := execution.Repoint(ctx, tx, from.ID, into.ID); err != nil {
		return err
	}
	if repoint != nil {
		if err := repoint(ctx, tx, from.ID, into.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM artifacts WHERE id=?", from.ID); err != nil {
		return err
	}
	return platform.Activity(ctx, tx, "artifact.merged", into.ID, "Consolidated duplicate artifact "+from.ID)
}

// List evidence and queued requests can advance independently of detail facts.
func mergeSnapshotMetadata(facts, health, from, into Artifact) (string, error) {
	selected, err := readSnapshot(facts.Snapshot)
	if err != nil {
		return "", err
	}
	other := from
	if facts.ID == from.ID {
		other = into
	}
	alternate, err := readSnapshot(other.Snapshot)
	if err != nil {
		return "", err
	}
	for _, field := range []string{"discovered_updated_at", "refresh_requested_at", "gitlab_last_open_at", "gerrit_last_open_at", "gerrit_last_open_observed_at"} {
		if candidate := snapshotString(alternate, field); changedAfter(candidate, snapshotString(selected, field)) {
			selected[field] = candidate
		}
	}
	state, at := discoveryLifecycle(alternate)
	if mergeDiscoveryLifecycle(selected, state, at) {
		if since := discoveryLifecycleSince(alternate, at); since.Before(discoveryLifecycleSince(selected, at)) {
			selected["discovered_merge_since"] = timestamp(since)
		}
	}
	created, _ := time.Parse(time.RFC3339Nano, snapshotString(alternate, "external_created_at"))
	retainProviderCreation(selected, created)
	if health.ID != facts.ID {
		const activityUnconfirmed = "scm_detail_activity_unconfirmed"
		delete(selected, activityUnconfirmed)
		if value, ok := alternate[activityUnconfirmed]; ok {
			selected[activityUnconfirmed] = value
		}
	}
	return jsonValue(selected), nil
}

func newerFacts(candidate, current Artifact) bool {
	if candidate.ExternalUpdatedAt != "" && current.ExternalUpdatedAt != "" && candidate.ExternalUpdatedAt != current.ExternalUpdatedAt {
		return changedAfter(candidate.ExternalUpdatedAt, current.ExternalUpdatedAt)
	}
	return changedAfter(candidate.ObservedAt, current.ObservedAt)
}
