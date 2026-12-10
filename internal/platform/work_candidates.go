package platform

// WorkConclusionSQL finds substantive Work updates and excludes background drafts.
const WorkConclusionSQL = `(kind IN ('finding','result') AND NOT (actor='manager-followup' AND kind='finding') AND trim(summary)<>'')`

// A Run's corrected Work receipt covers its own earlier reports and handoff writes.
// Compare the checkpoint write time, not the later time when the process settled.
func coveredByWorkReceiptSQL(workID, actor, at string) string {
	return `EXISTS (SELECT 1 FROM runs writer WHERE writer.id=` + actor + ` AND writer.target_kind='work' AND writer.target=` + workID + `
		AND CASE WHEN json_valid(writer.checkpoint) THEN json_extract(writer.checkpoint,'$.work_followup')='none' END
		AND rtrim(` + at + `,'Z')<=rtrim((SELECT created_at FROM activity WHERE object_id=writer.id AND kind='run.checkpoint' ORDER BY id DESC LIMIT 1),'Z'))`
}

// WorkProgressFactsSQL selects the dated facts used to resolve the current stage handoff.
// workID is a SQL expression from the caller.
func WorkProgressFactsSQL(workID string) string {
	return `SELECT 'update',id,summary,created_at,'','',kind IN ('result','decision','progress')
		AND NOT (kind IN ('result','progress') AND actor=run_id AND ` + coveredByWorkReceiptSQL("updates.target_id", "updates.actor", "updates.created_at") + `)
		FROM updates WHERE target_type='work' AND target_id=` + workID + ` AND NOT (actor='manager-followup' AND kind='finding')
		UNION ALL SELECT 'attention',id,question||' → '||answer,resolved_at,'','',1 FROM attentions
		  WHERE target_type='work' AND target_id=` + workID + ` AND state='resolved' AND answer<>'' AND resolved_at IS NOT NULL
		UNION ALL SELECT 'run',id,json_extract(checkpoint,'$.summary'),updated_at,coalesce(json_extract(checkpoint,'$.next'),''),
		  CASE WHEN profile='` + MergeCheckProfile + `' THEN profile ELSE '' END, profile<>'` + MergeCheckProfile + `' AND coalesce(json_extract(checkpoint,'$.work_followup'),'')<>'none'
		  FROM runs WHERE (scope='work:'||` + workID + ` OR (target_kind='work' AND target=` + workID + `)) AND json_valid(checkpoint)
		  AND json_extract(checkpoint,'$.summary') IS NOT NULL`
}

// WorkStageRowsSQL ranks recorded stages per target and environment, including
// superseding records that apply to this Work through the original targets.
func WorkStageRowsSQL(workID string) string {
	return `SELECT v.kind,v.id,v.summary,v.observed_at,v.environment,t.target_kind,t.target_id,coalesce(a.title,w.title,t.target_id) title,v.verdict,
			v.subject_revision,v.base_revision,v.scope,
			coalesce(json_extract(v.details_json,'$.next_owner'),'') owner, coalesce(json_extract(v.details_json,'$.next_action'),'') action,
			row_number() OVER(PARTITION BY v.kind,v.environment,t.target_kind,t.target_id ORDER BY
				(v.kind='deployment' AND v.verdict IN ('confirmed','rolled_back','withdrawn')) DESC,v.observed_at DESC,v.created_at DESC,v.id DESC) n
		FROM (
				SELECT * FROM verification_targets WHERE target_kind='work' AND target_id=` + workID + `
				UNION SELECT vt.* FROM artifact_links l CROSS JOIN verification_targets vt
					ON vt.target_kind='artifact' AND vt.target_id=l.artifact_id
					WHERE l.work_id=` + workID + ` AND l.relation IN ('produces','covers')
				UNION SELECT vt.* FROM verifications original JOIN verification_targets ot ON ot.verification_id=original.id
					JOIN verification_targets vt ON vt.target_kind=ot.target_kind AND vt.target_id=ot.target_id
					CROSS JOIN verifications replacement ON replacement.id=vt.verification_id
					 AND replacement.kind=original.kind AND replacement.environment=original.environment
					WHERE original.source_work=` + workID + `
			) t JOIN verifications v ON v.id=t.verification_id
		LEFT JOIN artifacts a ON t.target_kind='artifact' AND a.id=t.target_id
		LEFT JOIN work_items w ON t.target_kind='work' AND w.id=t.target_id
		WHERE v.kind IN ('deployment','acceptance')
			AND NOT EXISTS (SELECT 1 FROM verifications s JOIN verification_targets st ON st.verification_id=s.id
				WHERE s.supersedes=v.id AND st.target_kind=t.target_kind AND st.target_id=t.target_id)`
}

// CurrentStageHandoffSQL tests whether a recorded stage action is still current
// after subsequent Work instructions, decisions, results and checkpoints.
func CurrentStageHandoffSQL(workID, stageAt string) string {
	return `NOT EXISTS(WITH history(kind,id,summary,recorded_at,next,source,advances) AS (` + WorkProgressFactsSQL(workID) + `)
		SELECT 1 FROM history WHERE advances AND recorded_at>` + stageAt + `)
		AND NOT EXISTS(SELECT 1 FROM activity WHERE object_id=` + workID + ` AND kind='` + WorkHandoffSaved + `' AND created_at>` + stageAt + `
			AND NOT ` + coveredByWorkReceiptSQL("activity.object_id", "activity.actor", "activity.created_at") + `
			AND id>coalesce((SELECT min(id) FROM activity WHERE object_id=` + workID + ` AND kind='work.created'),0))`
}

// Candidate reads do not settle a Work. The built-in receipt only completed
// its merge check. Its copy of next is not an independent Work instruction.
var WorkCandidateSQL = WorkOperationalSQL + `, work_handoffs AS NOT MATERIALIZED (
 SELECT d.*, trim(item.continuation_md, char(9)||char(10)||char(13)||' ') AS saved_next,
  receipt.id AS receipt_id, coalesce(receipt.profile='` + MergeCheckProfile + `',0) AS merge_receipt,
  CASE WHEN json_extract(receipt.checkpoint,'$.work_followup')='none'
   AND (item.updated_at<=receipt.created_at OR EXISTS(SELECT 1 FROM continuations c WHERE c.run_id=receipt.id AND c.updated_at=item.updated_at))
   THEN receipt.created_at END AS no_followup_since,
  item.continuation_md='无需后续' AND (
   json_extract(receipt.checkpoint,'$.next')=item.continuation_md
   OR EXISTS(SELECT 1 FROM continuations c JOIN runs r ON r.id=c.run_id
    WHERE c.scope='work:'||d.id AND r.scope=c.scope AND r.status='finished'
    AND c.text=item.continuation_md AND json_valid(r.checkpoint) AND json_extract(r.checkpoint,'$.next')=c.text)
  ) IS TRUE AS ended_handoff,
  coalesce((SELECT created_at FROM activity WHERE object_id=d.id AND kind='` + WorkHandoffSaved + `' ORDER BY id DESC LIMIT 1),
    (SELECT updated_at FROM continuations WHERE scope='work:'||d.id AND text=item.continuation_md),d.created_at) AS handoff_at,
  coalesce(json_extract(stage.details_json,'$.next_action'),'') AS stage_next,stage.observed_at AS stage_at
 FROM categorized d JOIN work_items item ON item.id=d.id
 LEFT JOIN runs receipt ON receipt.id=(
   SELECT r.id FROM runs r WHERE r.scope='work:'||d.id OR (r.target_kind='work' AND r.target=d.id)
   ORDER BY r.created_at DESC,r.id DESC LIMIT 1)
   AND receipt.target_kind='work' AND receipt.target=d.id AND receipt.status='finished'
   AND CASE WHEN json_valid(receipt.checkpoint) THEN json_type(receipt.checkpoint,'$.summary')='text'
    AND (receipt.profile='` + MergeCheckProfile + `' OR (receipt.role='worker' AND receipt.scope='work:'||d.id AND json_extract(receipt.checkpoint,'$.work_followup')='none')) END
 LEFT JOIN verifications stage ON stage.id=(
   WITH scoped AS (` + WorkStageRowsSQL("d.id") + `),
   latest AS (SELECT * FROM scoped WHERE n=1 ORDER BY observed_at DESC,target_id,id LIMIT 1)
   SELECT id FROM latest WHERE owner<>'' AND action<>'' AND ` + CurrentStageHandoffSQL("d.id", "latest.observed_at") + `)
 WHERE d.business_status='open'
), idle_work AS NOT MATERIALIZED (
 SELECT w.id, w.no_followup_since IS NOT NULL AND NOT EXISTS(
    WITH history(kind,id,summary,recorded_at,next,source,advances) AS (` + WorkProgressFactsSQL("w.id") + `)
    SELECT 1 FROM history WHERE advances AND recorded_at>w.no_followup_since)
    AND NOT EXISTS(SELECT 1 FROM (` + WorkStageRowsSQL("w.id") + `) WHERE n=1 AND verdict='failed') AS no_followup
 FROM work_handoffs w WHERE w.manual_start='' AND w.reason='unarranged' AND w.saved_next=''
  AND NOT w.merge_receipt AND w.stage_next='' AND w.id NOT IN (` + committedPlanWorkSQL + `)
  AND NOT EXISTS (SELECT 1 FROM runs r WHERE (r.scope='work:'||w.id OR (r.target_kind='work' AND r.target=w.id))
     AND (r.manual_hold OR r.needs_review OR r.status IN ('queued','starting','running','unknown')))
  AND NOT EXISTS (SELECT 1 FROM pending_events p WHERE (p.scope='work:'||w.id OR (p.target_kind='work' AND p.target=w.id))
     AND p.state IN ('queued','claimed','parked'))
), unarranged_work AS (
 SELECT id FROM idle_work WHERE NOT no_followup
) `
