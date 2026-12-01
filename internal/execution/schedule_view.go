package execution

import (
	"context"
	"database/sql"
	"errors"
)

type scheduleRun struct {
	ID        string `json:"id"`
	StartedAt string `json:"started_at"`
	Status    string `json:"status"`
}

func annotateScheduleTargets(ctx context.Context, db *sql.DB, schedules []Schedule) error {
	var targets []string
	for _, schedule := range schedules {
		if schedule.TargetKind == "work" {
			targets = append(targets, schedule.Target)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id,status FROM work_items WHERE id IN (SELECT value FROM json_each(?))`, marshal(targets))
	if err != nil {
		return err
	}
	defer rows.Close()
	states := make(map[string]string, len(targets))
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
		if schedules[i].TargetKind == "work" {
			schedules[i].TargetStatus = states[schedules[i].Target]
		}
	}
	return nil
}

func readScheduleView(ctx context.Context, db *sql.DB, id string) (Schedule, error) {
	schedule, err := getSchedule(ctx, db, id)
	if err != nil {
		return schedule, err
	}
	items := []Schedule{schedule}
	if err := annotateScheduleTargets(ctx, db, items); err != nil {
		return schedule, err
	}
	schedule = items[0]
	var run scheduleRun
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
