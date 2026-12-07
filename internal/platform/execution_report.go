package platform

import (
	"slices"
	"strings"
)

// These update kinds are explicit, dated reports by the executor of a Work.
var executionReportKinds = []string{"execution_started", "execution_progress", "execution_waiting", "execution_blocked", "execution_delivered"}

func IsExecutionReport(kind string) bool { return slices.Contains(executionReportKinds, kind) }

func latestReportSQL(workID, projection string) string {
	return "(SELECT " + projection + " FROM updates u WHERE u.target_type='work' AND u.target_id=" + workID + " AND u.kind IN ('" + strings.Join(executionReportKinds, "','") + "') ORDER BY u.created_at DESC,u.rowid DESC LIMIT 1)"
}

func ExecutionReportSQL(workID string) string {
	return latestReportSQL(workID, `json_object('id',u.id,'kind',u.kind,'summary',u.summary,'actor',u.actor,'run_id',u.run_id,'recorded_at',u.created_at)`)
}
