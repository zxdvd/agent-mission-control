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

// SCMDiscoveryMergeSQL and SCMDetailMergeSQL return normalized known lifecycle states.
func SCMDiscoveryMergeSQL(alias string) string {
	return knownSCMMergeSQL("json_extract(" + alias + ".snapshot_json,'$.discovered_merge')")
}

func SCMDetailMergeSQL(alias string) string {
	return knownSCMMergeSQL("json_extract(" + alias + ".snapshot_json,'$.merge')")
}

func knownSCMMergeSQL(value string) string {
	return "CASE WHEN " + value + " IN ('open','merged','closed','abandoned') THEN " + value + " END"
}

// SCMDiscoveryLifecycleOrderSQL compares provider timestamps for the
// list lifecycle and detailed facts. It returns NULL if there is no dated list
// lifecycle and 1 when list evidence exists but detail time is unavailable.
func SCMDiscoveryLifecycleOrderSQL(alias string) string {
	list := "json_extract(" + alias + ".snapshot_json,'$.discovered_merge_updated_at')"
	detail := alias + ".external_updated_at"
	listDate, detailDate := "julianday("+list+")", "julianday("+detail+")"
	// Both current write paths use fixed-precision UTC timestamps. Compare
	// them directly so different nanoseconds don't become an apparent tie
	// in SQLite, whose date functions resolve to milliseconds.
	return "CASE WHEN (" + SCMDiscoveryMergeSQL(alias) + ") IS NULL OR " + listDate + " IS NULL THEN NULL" +
		" WHEN " + detailDate + " IS NULL THEN 1" +
		" WHEN length(" + list + ")=30 AND substr(" + list + ",-1)='Z' AND length(" + detail + ")=30 AND substr(" + detail + ",-1)='Z'" +
		" THEN (" + list + ">" + detail + ")-(" + list + "<" + detail + ")" +
		" ELSE (" + listDate + ">" + detailDate + ")-(" + listDate + "<" + detailDate + ") END"
}

// SCMDetailLifecycleConflictSQL is true when a known list lifecycle calls
// older details into question or neither reading settles an equal-time conflict.
func SCMDetailLifecycleConflictSQL(alias string) string {
	detail := SCMDetailMergeSQL(alias)
	return "CASE (" + SCMDiscoveryLifecycleOrderSQL(alias) + ") WHEN 1 THEN 1 WHEN 0 THEN COALESCE((" + detail +
		")<>(" + SCMDiscoveryMergeSQL(alias) + "),1) WHEN -1 THEN (" + detail + ") IS NULL ELSE 0 END"
}

// SCMActionDetailActivitySQL requires current detail evidence for automation.
func SCMActionDetailActivitySQL(alias string) string {
	return "CASE WHEN NOT (" + SCMDetailLifecycleConflictSQL(alias) + ") THEN " + SCMLocalDetailActivitySQL(alias) + " END"
}

// SCMExternalActivitySQL uses provider detail or Discovery list evidence.
// NULL means that no provider activity timestamp is available.
func SCMExternalActivitySQL(alias string) string {
	return "NULLIF(MAX(COALESCE(julianday(" + alias + ".external_updated_at),0),COALESCE(julianday(json_extract(" +
		alias + ".snapshot_json,'$.discovered_updated_at')),0)),0)"
}

// SCMDetailFreshnessCutoff uses the configured cadence for open or terminal Watch details.
func SCMDetailFreshnessCutoff(now time.Time, terminal bool) time.Time {
	key, interval := "PMC_SCM_WATCH_INTERVAL", 5*time.Minute
	if terminal {
		key, interval = "PMC_SCM_TERMINAL_INTERVAL", time.Hour
	}
	if value, err := time.ParseDuration(os.Getenv(key)); err == nil && value > 0 {
		interval = value
	}
	return now.Add(-3 * interval)
}
