package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
)

// ReadChatWork loads the authoritative Work state within the turn transaction.
func ReadChatWork(ctx context.Context, tx *sql.Tx, id string) (Work, error) {
	return getWork(ctx, tx, id)
}

// HasDraftHandoff checks the work card's current next action for an open,
// otherwise unarranged draft candidate.
func HasDraftHandoff(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	progress, err := readWorkProgress(ctx, tx, Work{ID: id, Status: "open"})
	if err != nil {
		return false, err
	}
	return progress.NextAction != "", nil
}

// LinkChatArtifact records that a new Work item refers to an existing artifact.
func LinkChatArtifact(ctx context.Context, tx *sql.Tx, workID, artifactID string) error {
	return changeLink(ctx, tx, workID, artifactID, "reference", "", false)
}

// ChatWorkHasArtifact verifies a factual relationship already in the ledger.
func ChatWorkHasArtifact(ctx context.Context, tx *sql.Tx, workID, artifactID string) (bool, error) {
	var linked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM artifact_links WHERE work_id=? AND artifact_id=?
		UNION ALL SELECT 1 FROM artifacts WHERE id=? AND primary_followup_kind='work' AND primary_followup_ref=?
	)`, workID, artifactID, artifactID, workID).Scan(&linked)
	return linked, err
}

// CreateChatWork writes an ordinary Work item inside the Manager turn transaction.
func CreateChatWork(ctx context.Context, tx *sql.Tx, title, outcome, project, instructions string) (Work, error) {
	if project != "" {
		var kind string
		if err := tx.QueryRowContext(ctx, "SELECT kind FROM missions WHERE id=?", project).Scan(&kind); err != nil {
			return Work{}, err
		}
		if kind != "project" {
			return Work{}, invalid("selected workspace is no longer a Project")
		}
	}
	return saveWorkInTx(ctx, tx, "", workInput{Title: &title, Outcome: &outcome, MissionID: &project, Context: &instructions})
}

// ReviseChatWork preserves the Work identity and changes its live instructions.
// A previously inactive Work is opened only when the operator asked to resume it.
func ReviseChatWork(ctx context.Context, tx *sql.Tx, id, instructions string, pause, resume, revise bool) (Work, error) {
	item, err := getWork(ctx, tx, id)
	if err != nil {
		return Work{}, err
	}
	in := workInput{}
	if instructions != "" && !pause {
		in.Continuation = &instructions
		if revise {
			in.Context = &instructions
		}
	}
	status := item.Status
	switch {
	case pause && (status == "open" || status == "backlog"):
		status = "paused"
	case resume:
		status = "open"
		in.CancelReason = new(string)
	}
	in.Status = &status
	return saveWorkInTx(ctx, tx, item.ID, in)
}

// SaveWorkContinuation records a versioned handoff using the ordinary Work ledger.
func SaveWorkContinuation(ctx context.Context, tx *sql.Tx, id, next string, revision int) error {
	_, err := saveWorkInTx(ctx, tx, id, workInput{Continuation: &next, ExpectedRevision: &revision})
	return err
}

// CreateChatWorkDraft preserves the validated create_work fields in the turn transaction.
func CreateChatWorkDraft(ctx context.Context, tx *sql.Tx, project string, draft json.RawMessage) (Work, error) {
	var in workInput
	if err := strictJSON(draft, &in); err != nil {
		return Work{}, err
	}
	in.MissionID = &project
	return saveWorkInTx(ctx, tx, "", in)
}
