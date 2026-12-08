package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type ScheduleRun struct {
	ID        string `json:"id"`
	StartedAt string `json:"started_at"`
	Status    string `json:"status"`
}

func annotateScheduleTargets(ctx context.Context, db queryer, schedules []Schedule) error {
	if err := annotateMergeFollowups(ctx, db, schedules); err != nil {
		return err
	}
	if err := annotateMergeWaitOutcomes(ctx, db, schedules); err != nil {
		return err
	}
	var projects []string
	for _, schedule := range schedules {
		if schedule.ProjectID != "" {
			projects = append(projects, schedule.ProjectID)
		}
	}
	if len(projects) != 0 {
		known, err := scanList(ctx, db, `SELECT id FROM missions WHERE kind='project' AND id IN (SELECT value FROM json_each(?))`, scanString, marshal(projects))
		if err != nil {
			return err
		}
		available := make(map[string]bool, len(known))
		for _, id := range known {
			available[id] = true
		}
		for i := range schedules {
			if id := schedules[i].ProjectID; id != "" && !available[id] {
				schedules[i].TargetStatus = "project_unavailable"
			}
		}
	}
	var works, artifacts []string
	for _, schedule := range schedules {
		switch schedule.TargetKind {
		case "work":
			works = append(works, schedule.Target)
		case "artifact":
			artifacts = append(artifacts, schedule.Target)
		}
	}
	if len(works) == 0 && len(artifacts) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id,status FROM work_items WHERE id IN (SELECT value FROM json_each(?))
		UNION ALL SELECT source.id, CASE `+scmArtifactWaitSQL("source")+`
		  WHEN 'artifact_outside_window' THEN 'outside_activity_window'
		  WHEN 'artifact_activity_unknown' THEN 'activity_unconfirmed'
		  ELSE '' END
		FROM artifacts source WHERE source.id IN (SELECT value FROM json_each(?)) AND `+scmSourceKinds, marshal(works), platform.SCMActivityCutoff(time.Now()), marshal(artifacts))
	if err != nil {
		return err
	}
	defer rows.Close()
	states := make(map[string]string, len(works)+len(artifacts))
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return err
		}
		states[id] = status
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range schedules {
		if schedules[i].TargetKind == "work" || schedules[i].TargetKind == "artifact" {
			schedules[i].TargetStatus = states[schedules[i].Target]
		}
	}
	return nil
}

// GetScheduleView returns the schedule, its current target and its latest execution evidence.
func GetScheduleView(ctx context.Context, db queryer, id string) (Schedule, error) {
	schedule, err := getSchedule(ctx, db, id)
	if err != nil {
		return schedule, err
	}
	items := []Schedule{schedule}
	if err := annotateScheduleTargets(ctx, db, items); err != nil {
		return schedule, err
	}
	schedule = items[0]
	if isMergeWait(schedule.TimingKind) {
		return schedule, nil
	}
	var run ScheduleRun
	err = db.QueryRowContext(ctx, `SELECT r.id,r.started_at,r.status FROM pending_events p
		JOIN run_inputs i ON i.pending_id=p.id JOIN runs r ON r.id=i.run_id
		WHERE p.schedule_id=? AND r.started_at<>'' ORDER BY r.started_at DESC,r.id DESC LIMIT 1`, schedule.ID).
		Scan(&run.ID, &run.StartedAt, &run.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return schedule, nil
	}
	if err == nil {
		schedule.LatestRun = &run
	}
	return schedule, err
}

// Merge waits have one input and one deterministic result. Surface both receipts
// on list pages as well as detail so callers can stop an outstanding follow-up.
func annotateMergeFollowups(ctx context.Context, db queryer, schedules []Schedule) error {
	var ids []string
	byID := map[string]*Schedule{}
	for i := range schedules {
		s := &schedules[i]
		if isMergeWait(s.TimingKind) && s.LastDispatchAt != "" {
			ids = append(ids, s.ID)
			byID[s.ID] = s
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT p.schedule_id,p.state,COALESCE(r.id,''),COALESCE(r.status,''),COALESCE(r.started_at,'')
        FROM pending_events p LEFT JOIN run_inputs i ON i.pending_id=p.id LEFT JOIN runs r ON r.id=i.run_id
        WHERE p.target_kind='work' AND p.schedule_id IN (SELECT value FROM json_each(?))`, marshal(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		var run ScheduleRun
		if err := rows.Scan(&id, &state, &run.ID, &run.Status, &run.StartedAt); err != nil {
			return err
		}
		s := byID[id]
		s.MergeFollowupState = state
		if run.ID != "" {
			s.LatestRun = &run
		}
	}
	return rows.Err()
}

func annotateMergeWaitOutcomes(ctx context.Context, db queryer, schedules []Schedule) error {
	var keys []string
	byKey := map[string]*Schedule{}
	for i := range schedules {
		s := &schedules[i]
		if isMergeWait(s.TimingKind) && s.State == "completed" && s.LastDispatchAt == "" {
			key := mergeWaitOutcomeKey(s.TimingKind, s.ID)
			keys = append(keys, key)
			byKey[key] = s
		}
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT source_key,payload FROM events
		WHERE kind IN ('schedule.gitlab_merge_before_arm','schedule.gerrit_merge_before_arm')
		  AND source_key IN (SELECT value FROM json_each(?))`, marshal(keys))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, payload string
		if err := rows.Scan(&key, &payload); err != nil {
			return err
		}
		var outcome MergeWaitOutcome
		if err := json.Unmarshal([]byte(payload), &outcome); err != nil {
			return err
		}
		byKey[key].MergeWaitOutcome = &outcome
	}
	return rows.Err()
}
