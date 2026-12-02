package platform

import (
	"os"
	"strings"
	"time"
)

const DefaultSCMActivityWindow = 60 * 24 * time.Hour

// SCMActivityWindow is the effective provider-activity window for this server.
func SCMActivityWindow() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("PMC_SCM_HISTORY"))); err == nil && d > 0 {
		return d
	}
	return DefaultSCMActivityWindow
}

// SCMActivityCutoff serializes the beginning of the window for SQLite queries.
func SCMActivityCutoff(now time.Time) string {
	return now.UTC().Add(-SCMActivityWindow()).Format(time.RFC3339Nano)
}

// SCMLocalDetailActivitySQL returns the real provider timestamp when the
// latest detail confirmed it.
// alias is a SQL identifier supplied by the caller, never a request value.
func SCMLocalDetailActivitySQL(alias string) string {
	return "CASE WHEN COALESCE(json_extract(" + alias +
		".snapshot_json,'$.scm_detail_activity_unconfirmed'),0)=0 THEN julianday(" + alias + ".external_updated_at) END"
}

// SCMExternalActivitySQL uses provider detail or Discovery list evidence.
// NULL means that no provider activity timestamp is available.
func SCMExternalActivitySQL(alias string) string {
	return "NULLIF(MAX(COALESCE(julianday(" + alias + ".external_updated_at),0),COALESCE(julianday(json_extract(" +
		alias + ".snapshot_json,'$.discovered_updated_at')),0)),0)"
}
