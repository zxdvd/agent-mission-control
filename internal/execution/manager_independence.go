package execution

import "strings"

const independentManagerScope = "manager-task:"
const closedWithoutCheckpoint = "Harness completed without a checkpoint"

func isIndependentManagerScope(scope string) bool {
	return strings.HasPrefix(scope, independentManagerScope)
}

// A fresh job keeps its own input batch and Session. The original manager
// identity still protects live or uncertain processes. The exact legacy
// outcome below is written only after HC and the Harness positively finish.
func managerFamilyBlock(kind, target, scope string) string {
	return `(r.target_kind='manager' AND ` + kind + `='manager' AND r.target=` + target + `
	  AND NOT (` + scope + ` LIKE '` + independentManagerScope + `%' AND ` + positivelyClosedMissingCheckpoint + `))`
}

const positivelyClosedMissingCheckpoint = `(
    r.status='failed' AND r.needs_review AND NOT r.manual_hold AND r.error='` + closedWithoutCheckpoint + `'
    AND r.attempt>=2 AND r.execution_ref<>'' AND r.ended_at<>'' AND r.slot='' AND r.checkpoint=''
    AND EXISTS (SELECT 1 FROM sessions s WHERE s.id=r.session_id AND s.native_id<>'')
)`
