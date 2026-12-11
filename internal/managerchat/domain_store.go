package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

// DomainReceiptMigration journals operations that call shared domain handlers.
// A durable reservation prevents repeating a write after an interrupted turn.
const DomainReceiptMigration = `-- +goose Up
CREATE TABLE manager_chat_domain_receipts (
    turn_id TEXT PRIMARY KEY REFERENCES manager_chat_turns(id),
    state TEXT NOT NULL CHECK(state IN ('pending','executing','finished')),
    call_json TEXT NOT NULL DEFAULT '',
    version_json TEXT NOT NULL DEFAULT '',
    action_json TEXT NOT NULL,
    consumed_by TEXT UNIQUE REFERENCES manager_chat_turns(id)
);
`

type ActionReference struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
}

type ActionReceipt struct {
	Assignments         []assignmentReceipt `json:"assignments,omitempty"`
	GroupProposal       *workGroupProposal  `json:"group_proposal,omitempty"`
	Name                string              `json:"name"`
	Label               string              `json:"label,omitempty"`
	Status              string              `json:"status"`
	Form                string              `json:"form,omitempty"`
	Refs                []ActionReference   `json:"refs,omitempty"`
	ConfirmationPending bool                `json:"confirmation_pending,omitempty"`
	ProjectReviewPolicy string              `json:"project_review_policy,omitempty"`
	UI                  *BrowserAction      `json:"ui,omitempty"`
	Continuation        *managerops.Input   `json:"continuation,omitempty"`
}

type pendingDomainAction struct {
	Action   ActionReceipt
	Call     managerops.Input
	Versions []domainVersion
}

func readPendingDomain(ctx context.Context, q reader, current job, id string) (pendingDomainAction, error) {
	var pending pendingDomainAction
	var call, action, versions string
	err := q.QueryRowContext(ctx, `SELECT d.call_json,d.action_json,d.version_json FROM manager_chat_domain_receipts d
		JOIN manager_chat_turns t ON t.id=d.turn_id
		WHERE t.id=? AND t.sequence<? AND d.state='pending' AND d.consumed_by IS NULL`, id, current.Sequence).Scan(&call, &action, &versions)
	if err != nil {
		return pending, err
	}
	if err := json.Unmarshal([]byte(call), &pending.Call); err != nil {
		return pending, err
	}
	if err := json.Unmarshal([]byte(action), &pending.Action); err != nil {
		return pending, err
	}
	if err := json.Unmarshal([]byte(versions), &pending.Versions); err != nil {
		return pending, err
	}
	return pending, nil
}

func requireThinking(ctx context.Context, q reader, current job) error {
	var valid bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM manager_chat_turns
		WHERE id=? AND state='thinking' AND attempt=?)`, current.TurnID, current.Attempt).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return errors.New("Manager operation no longer owns the conversation turn")
	}
	return nil
}

func (s *Service) reserveDomain(ctx context.Context, current job, action ActionReceipt, preview string) error {
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		if err := requireThinking(ctx, tx, current); err != nil {
			return struct{}{}, err
		}
		if preview != "" {
			result, err := tx.ExecContext(ctx, `UPDATE manager_chat_domain_receipts SET consumed_by=?,call_json='',version_json=''
				WHERE turn_id=? AND state='pending' AND consumed_by IS NULL`, current.TurnID, preview)
			if err != nil {
				return struct{}{}, err
			}
			if count, err := result.RowsAffected(); err != nil || count != 1 {
				return struct{}{}, errors.Join(err, sql.ErrNoRows)
			}
		}
		action.Status = "unknown"
		encoded, err := json.Marshal(action)
		if err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO manager_chat_domain_receipts(turn_id,state,action_json) VALUES (?,'executing',?)`, current.TurnID, string(encoded))
		return struct{}{}, err
	})
	return err
}

func (s *Service) interruptedDomain(ctx context.Context, current job) (*ActionReceipt, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT action_json FROM manager_chat_domain_receipts WHERE turn_id=? AND state='executing'`, current.TurnID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var action ActionReceipt
	return &action, json.Unmarshal([]byte(raw), &action)
}

func (s *Service) finishDomain(ctx context.Context, current job, action ActionReceipt, reply string, pending *pendingDomainAction, discard string) error {
	_, err := transaction(ctx, s.db, nil, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, finishDomainTx(ctx, tx, current, action, reply, pending, discard)
	})
	return err
}

func finishDomainTx(ctx context.Context, tx *sql.Tx, current job, action ActionReceipt, reply string, pending *pendingDomainAction, discard string) error {
	if err := requireThinking(ctx, tx, current); err != nil {
		return err
	}
	if discard != "" {
		result, err := tx.ExecContext(ctx, `UPDATE manager_chat_domain_receipts SET consumed_by=?,call_json='',version_json=''
				WHERE turn_id=? AND state='pending' AND consumed_by IS NULL`, current.TurnID, discard)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			return errors.Join(err, sql.ErrNoRows)
		}
	}
	state, call, versions := "finished", "", ""
	if pending != nil {
		state = "pending"
		encodedCall, err := json.Marshal(pending.Call)
		if err != nil {
			return err
		}
		encodedVersions, err := json.Marshal(pending.Versions)
		if err != nil {
			return err
		}
		call, versions = string(encodedCall), string(encodedVersions)
	}
	encoded, err := json.Marshal(action)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO manager_chat_domain_receipts(turn_id,state,call_json,version_json,action_json)
			VALUES (?,?,?,?,?) ON CONFLICT(turn_id) DO UPDATE SET state=excluded.state,action_json=excluded.action_json`,
		current.TurnID, state, call, versions, string(encoded)); err != nil {
		return err
	}
	var focus string
	if current.focus != nil {
		encoded, err := json.Marshal(current.focus)
		if err != nil {
			return err
		}
		focus = string(encoded)
	}
	_, err = tx.ExecContext(ctx, `UPDATE manager_chat_turns SET state='answered',decision=?,reply=?,focus_json=?,updated_at=? WHERE id=?`,
		DomainDecision, reply, focus, now(), current.TurnID)
	return err
}
