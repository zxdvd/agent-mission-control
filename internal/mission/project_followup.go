package mission

import (
	"context"
	"database/sql"
)

const ProjectFollowupMigration = `-- +goose Up
ALTER TABLE missions ADD COLUMN followup_mode TEXT NOT NULL DEFAULT 'off'
  CHECK(followup_mode='off' OR (kind='project' AND followup_mode='draft'));
ALTER TABLE missions ADD COLUMN followup_after TEXT NOT NULL DEFAULT '';
ALTER TABLE missions ADD COLUMN followup_cursor TEXT NOT NULL DEFAULT '';
ALTER TABLE missions ADD COLUMN followup_error TEXT NOT NULL DEFAULT '';
ALTER TABLE missions ADD COLUMN followup_last_work TEXT NOT NULL DEFAULT '';
CREATE INDEX missions_followup_due ON missions(followup_after,id) WHERE followup_mode='draft';
`

// RecordWorkDraft stores a clearly attributed Manager draft in the Work timeline.
func RecordWorkDraft(ctx context.Context, tx *sql.Tx, workID, draft string) error {
	_, err := addUpdate(ctx, tx, updateInput{
		TargetType: "work", TargetID: workID, Kind: "finding", Summary: "Manager 草稿\n\n" + draft,
	}, identity{actor: "manager-followup"})
	return err
}
