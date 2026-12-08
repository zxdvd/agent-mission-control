package execution

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ScheduleReceiptsMigration adds durable retry receipts for schedule writes.
const ScheduleReceiptsMigration = `-- +goose Up
CREATE TABLE schedule_receipts (
  request_id TEXT PRIMARY KEY,
  fingerprint TEXT NOT NULL,
  response_json TEXT NOT NULL
);
`

func upsertSchedule(ctx context.Context, tx *sql.Tx, id string, change scheduleChange, now time.Time) (Schedule, error) {
	if change.modelAuthority.ongoingProject != "" && !change.ReturnToManager {
		return Schedule{}, conflict("a continuing project delegation can register a linked merge return or leave a ready Work")
	}
	if change.ReturnToManager {
		if id != "" || change.TargetKind == nil || *change.TargetKind != "work" || change.Target == nil || (change.WhenGitLabMerged == nil && change.WhenGerritMerged == nil) {
			return Schedule{}, invalid("return_to_manager requires a new linked Work merge wait")
		}
		ref, err := requestedReturn(ctx, tx, Dispatch{TargetKind: "work", Target: *change.Target, ReturnToManager: true}, change.modelAuthority)
		if err != nil {
			return Schedule{}, err
		}
		change.mergeReturn = ref
	}
	if change.RequestID == "" {
		return changeSchedule(ctx, tx, id, change, now)
	}
	request, err := json.Marshal(struct {
		ScheduleID string         `json:"schedule_id"`
		Change     scheduleChange `json:"change"`
		ArmOwner   *managerReturn `json:"arm_owner,omitempty"`
	}{ScheduleID: id, Change: change, ArmOwner: change.mergeReturn})
	if err != nil {
		return Schedule{}, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(request))
	var stored, response string
	err = tx.QueryRowContext(ctx, "SELECT fingerprint,response_json FROM schedule_receipts WHERE request_id=?", change.RequestID).Scan(&stored, &response)
	if err == nil {
		if stored != fingerprint {
			return Schedule{}, conflict("request_id has already been used for a different schedule write")
		}
		var schedule Schedule
		err = json.Unmarshal([]byte(response), &schedule)
		if err == nil && schedule.State == "active" && !isMergeWait(schedule.TimingKind) && !change.modelAuthority.accepts(schedule.ModelSelection) {
			err = lockedModelConflict()
		}
		return schedule, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, err
	}
	schedule, err := changeSchedule(ctx, tx, id, change, now)
	if err != nil {
		return Schedule{}, err
	}
	encoded, err := json.Marshal(schedule)
	if err != nil {
		return Schedule{}, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO schedule_receipts(request_id,fingerprint,response_json) VALUES(?,?,?)", change.RequestID, fingerprint, string(encoded))
	return schedule, err
}
