package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// These SQL fragments use trusted identifiers. Discovery activity can make
// an Artifact eligible for Watch again, but cannot authorize automated work.
const scmSourceKinds = "source.kind IN ('gitlab_mr','gerrit_change')"
const eventActivitySQL = `julianday(json_extract(e.payload,'$.scm_activity_at'))`

func scmArtifactFilter(id, condition string) string {
	return `EXISTS(SELECT 1 FROM artifacts source WHERE source.id=` + id + `
		AND ` + scmSourceKinds + ` AND (` + condition + `))`
}

func oldSCMObservationSQL() string {
	return scmArtifactFilter("e.artifact_id", platform.SCMLocalDetailActivitySQL("source")+" < julianday(?) OR "+eventActivitySQL+" < julianday(?)")
}

func blockedSCMObservationSQL() string {
	return scmArtifactFilter("e.artifact_id", platform.SCMDetailLifecycleConflictSQL("source")+" OR "+scmObservationWithoutRecentActivitySQL())
}

func scmObservationWithoutRecentActivitySQL() string {
	return "NOT COALESCE((" + platform.SCMLocalDetailActivitySQL("source") +
		") >= julianday(?),0) OR NOT COALESCE(" + eventActivitySQL + " >= julianday(?),0)"
}

func blockedSCMArtifactSQL(id string) string {
	return scmArtifactFilter(id, "NOT COALESCE(("+platform.SCMActionDetailActivitySQL("source")+") >= julianday(?),0)")
}

func scmArtifactWaitSQL(alias string) string {
	detail := platform.SCMLocalDetailActivitySQL(alias)
	return "CASE WHEN (" + detail + ") IS NULL OR (" + platform.SCMDetailLifecycleConflictSQL(alias) +
		") THEN 'artifact_activity_unknown' WHEN (" + detail + ") < julianday(?) THEN 'artifact_outside_window' ELSE '' END"
}

type statementExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func expireSCMObservations(ctx context.Context, q statementExecutor, artifact string, now time.Time) error {
	cutoff := platform.SCMActivityCutoff(now)
	filter := `UPDATE pending_events SET state='expired',updated_at=?
		WHERE state IN ('queued','parked') AND EXISTS (
			SELECT 1 FROM events e WHERE e.id=pending_events.event_id AND e.artifact_id<>''
			AND ` + oldSCMObservationSQL()
	args := []any{stamp(now), cutoff, cutoff}
	if artifact != "" {
		filter += " AND e.artifact_id=?"
		args = append(args, artifact)
	}
	_, err := q.ExecContext(ctx, filter+")", args...)
	return err
}

// ExpireSCMObservations preserves expired source facts before a newly observed
// provider timestamp can change the artifact's current activity eligibility.
func ExpireSCMObservations(ctx context.Context, tx *sql.Tx, artifact string) error {
	return expireSCMObservations(ctx, tx, artifact, time.Now())
}

func scmArtifactWait(ctx context.Context, q queryer, artifact string, now time.Time) (string, error) {
	reason, err := scanString(q.QueryRowContext(ctx, `SELECT `+scmArtifactWaitSQL("source")+` FROM artifacts source WHERE source.id=? AND `+scmSourceKinds,
		platform.SCMActivityCutoff(now), artifact))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return reason, err
}

func scmObservationWait(ctx context.Context, q queryer, eventID string, now time.Time) (string, error) {
	cutoff := platform.SCMActivityCutoff(now)
	reason, err := scanString(q.QueryRowContext(ctx, `SELECT CASE
		WHEN `+eventActivitySQL+` < julianday(?) THEN 'artifact_outside_window'
		WHEN `+eventActivitySQL+` IS NULL THEN 'artifact_activity_unknown'
		ELSE `+scmArtifactWaitSQL("source")+` END
		FROM events e JOIN artifacts source ON source.id=e.artifact_id
		WHERE e.id=? AND `+scmSourceKinds, cutoff, cutoff, eventID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return reason, err
}

// Stamp the provider activity available when the event was observed. Rebinding
// or a newer snapshot cannot make that historical fact recent.
func observedSCMActivity(ctx context.Context, tx *sql.Tx, artifact string, payload json.RawMessage, now time.Time) (json.RawMessage, bool, error) {
	var external string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN (`+platform.SCMActionDetailActivitySQL("source")+`) IS NULL THEN '' ELSE source.external_updated_at END
		FROM artifacts source WHERE source.id=? AND `+scmSourceKinds, artifact).Scan(&external)
	if errors.Is(err, sql.ErrNoRows) {
		return payload, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	at, err := time.Parse(time.RFC3339Nano, external)
	if err != nil {
		return payload, true, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) == nil && fields != nil {
		fields["scm_activity_at"] = json.RawMessage(marshal(stamp(at)))
		payload = json.RawMessage(marshal(fields))
	}
	return payload, at.Before(now.Add(-platform.SCMActivityWindow())), nil
}
