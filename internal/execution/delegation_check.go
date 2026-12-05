package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

const delegationCheckInput = "manager.delegation_check"
const delegationCheckPrompt = "Review only the listed delegations still missing a result receipt. Read their current PMC state and record any next step within the original authorization. If nothing changed, leave the normal result event to resume the work. Do not dispatch Workers or schedule another check."

// The checkpoint fixes the batch here. A dispatch may have returned an older
// active Run; the opted-in manual pending input owns the delegation identity.
func armDelegationCheck(ctx context.Context, tx *sql.Tx, parent Run, schedule, now string) error {
	if parent.TargetKind != "manager" || parent.Role != "manager" || parent.ProjectID == "" || parent.SessionID == "" {
		return invalid("check_delegations requires a project Manager Run")
	}
	inputs, err := scanList(ctx, tx, `SELECT p.id`+pendingJoin+` WHERE e.kind='manual' AND NOT e.retired
		AND json_extract(e.payload,'$.manager_return.parent_run_id')=?
		AND json_extract(e.payload,'$.manager_return.parent_attempt')=? ORDER BY p.id`, scanString, parent.ID, parent.Attempt)
	if err != nil {
		return err
	}
	if len(inputs) == 0 {
		return conflict("this attempt has no delegations with return_to_manager")
	}
	_, _, err = insertEvent(ctx, tx, "delegation-check:"+schedule, "manager.delegation_check_armed", "", marshal(map[string]any{"scope": parent.scope, "inputs": inputs}), false, now)
	return err
}

func delegationCheckScope(ctx context.Context, tx *sql.Tx, schedule string) (string, error) {
	return optionalString(tx.QueryRowContext(ctx, "SELECT json_extract(payload,'$.scope') FROM events WHERE source_key=?", "delegation-check:"+schedule))
}

const outstandingDelegations = ` FROM events arm JOIN json_each(arm.payload,'$.inputs') batch
		JOIN pending_events d ON d.id=batch.value JOIN events e ON e.id=d.event_id
		WHERE arm.source_key=? AND d.target_kind='work' AND d.target=json_extract(e.payload,'$.manager_return.work_id')
		AND d.state NOT IN ('cancelled','revoked','expired') AND NOT e.retired
		AND NOT EXISTS(SELECT 1 FROM pending_events r JOIN events receipt ON receipt.id=r.event_id
			WHERE r.scope=? AND receipt.kind=? AND json_extract(receipt.payload,'$.delegated_input_id')=d.id)`

// Re-evaluate the batch in the very transaction that claims its timed input.
// Result events and their Manager inputs were committed together. A returned
// result counts even if the receiving Manager has not yet processed it.
func prepareDelegationCheck(ctx context.Context, tx *sql.Tx, p *queuedInput) (bool, error) {
	type missingInput struct {
		id  string
		ref managerReturn
	}
	missing, err := scanList(ctx, tx, `SELECT d.id,json_extract(e.payload,'$.manager_return')
		`+outstandingDelegations+`
		ORDER BY d.id`, func(s scanner) (missingInput, error) {
		var item missingInput
		var raw string
		if err := s.Scan(&item.id, &raw); err != nil {
			return item, err
		}
		err := json.Unmarshal([]byte(raw), &item.ref)
		return item, err
	}, "delegation-check:"+p.schedule, p.scope, managerResultInput)
	if err != nil {
		return false, err
	}
	var refs strings.Builder
	for _, i := range missing {
		parent, native, err := i.ref.destination(ctx, tx)
		if err != nil {
			return false, err
		}
		sameManager := parent.scope == p.scope && parent.SessionID == p.SessionID && parent.ProjectID == p.ProjectID && parent.Target == p.Target && parent.Role == p.Role
		sameRuntime := parent.Profile == p.Profile && parent.CWD == p.CWD && sameExecutionModel(parent.model, p.model)
		if native != "" && parent.HandoffSchedule == p.schedule && sameManager && sameRuntime {
			fmt.Fprintf(&refs, "\nWork %s, delegated input %s", i.ref.Work, i.id)
		}
	}
	if refs.Len() > 0 {
		p.Prompt = delegationCheckPrompt + refs.String()
		return true, nil
	}
	state := "handled"
	if len(missing) > 0 {
		// Outstanding inputs no longer match the original delegation.
		state = "cancelled"
	}
	_, err = tx.ExecContext(ctx, "UPDATE pending_events SET state=?,updated_at=? WHERE id=?", state, nowStamp(), p.id)
	return false, err
}

func preventDelegationCheckFollowup(ctx context.Context, tx *sql.Tx, run string) error {
	var check bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM run_inputs i
        JOIN pending_events p ON p.id=i.pending_id JOIN events e ON e.id=p.event_id
        WHERE i.run_id=? AND e.kind=?)`, run, delegationCheckInput).Scan(&check)
	if err == nil && check {
		return conflict("a one-time delegation check can record its findings but cannot dispatch, schedule, or requeue work")
	}
	return err
}
