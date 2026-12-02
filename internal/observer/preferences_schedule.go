package observer

import (
	"context"
	"database/sql"
	"time"
)

const scheduledDiscovery = `SELECT source_key, last_success_at, next_attempt_at, 0
	FROM observer_discovery
	WHERE failures=0 AND queued_at='' AND last_success_at<>'' AND next_attempt_at<>''`

// Earlier versions could store a regular deadline for a rejected detail read.
// Recalculate those zero-retry deadlines alongside successful checks.
var scheduledWatch = `SELECT r.artifact_id, a.checked_at, r.next_attempt_at, ` + watchTerminalSQL + `
	FROM observer_refresh r JOIN artifacts a ON a.id=r.artifact_id
	WHERE r.failures=0 AND r.queued_at='' AND a.sync_status IN ('synced','error') AND a.checked_at<>'' AND r.next_attempt_at<>''`

func reconcileIntervals(ctx context.Context, svc service) error {
	tx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A changed window needs a fresh bounded scan, including when returning to
	// a previously used window. Only discard superseded discovery cursors for
	// the same source identity. Artifact history and current retries are independent.
	for _, src := range svc.sources {
		if src.adapter == nil {
			continue
		}
		key := src.key(svc.settings.history)
		// The previous bounded scan collected identities and last activity only.
		// Reconcile unchanged rows once under the same provider cutoff. Preserve
		// queued requests and the deadline from a failed provider request.
		oldKey := src.windowKeyPrefix() + svc.settings.history.String()
		if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE observer_discovery
			SET source_key=?,cursor='',last_success_at='',
			    next_attempt_at=CASE WHEN failures>0 THEN next_attempt_at ELSE '' END
			WHERE source_key=?`, key, oldKey); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM observer_discovery
			WHERE instr(source_key,?)=1 AND source_key<>?`, src.windowKeyPrefix(), key); err != nil {
			return err
		}
	}
	if err := reschedule(ctx, tx, scheduledDiscovery,
		"UPDATE observer_discovery SET next_attempt_at=? WHERE source_key=?",
		svc.settings.discoveryInterval, svc.settings.discoveryInterval); err != nil {
		return err
	}
	if err := reschedule(ctx, tx, scheduledWatch,
		"UPDATE observer_refresh SET next_attempt_at=? WHERE artifact_id=?",
		svc.settings.watchInterval, svc.settings.terminalInterval); err != nil {
		return err
	}
	return tx.Commit()
}

func reschedule(ctx context.Context, tx *sql.Tx, read, update string, interval, terminalInterval time.Duration) error {
	rows, err := tx.QueryContext(ctx, read)
	if err != nil {
		return err
	}
	type rescheduleEntry struct{ key, next string }
	var changes []rescheduleEntry
	for rows.Next() {
		var key, checked, oldNext string
		var terminal bool
		if err := rows.Scan(&key, &checked, &oldNext, &terminal); err != nil {
			rows.Close()
			return err
		}
		at, err := time.Parse(time.RFC3339Nano, checked)
		if err != nil {
			continue
		}
		delay := interval
		if terminal {
			delay = terminalInterval
		}
		next := timestamp(at.Add(delay))
		if next != oldNext {
			changes = append(changes, rescheduleEntry{key, next})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, change := range changes {
		if _, err := tx.ExecContext(ctx, update, change.next, change.key); err != nil {
			return err
		}
	}
	return nil
}
