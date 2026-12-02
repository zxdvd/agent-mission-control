package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const channelInput = "channel.message"
const managerChannelScope = "manager-channel:"

// DispatchManagerMessage accepts a transport message in the caller's durable
// transaction. Each message owns a distinct input and Run, and only messages
// from the same binding may reuse that binding's established session history.
func DispatchManagerMessage(ctx context.Context, tx *sql.Tx, binding string, request Dispatch) (Run, string, error) {
	if binding == "" || request.RequestID == "" || strings.TrimSpace(request.Prompt) == "" {
		return Run{}, "", invalid("message binding, identity and prompt are required")
	}
	request.TargetKind, request.Target, request.Role = "manager", "default", "manager"
	request.SessionID, request.Independent = "", false
	if err := normalizeDispatch(ctx, tx, &request, false); err != nil {
		return Run{}, "", err
	}
	scope, source := managerChannelScope+binding, channelInput+":"+request.RequestID
	fingerprint := marshal(request)
	var priorID, prior string
	err := tx.QueryRowContext(ctx, "SELECT request_json,run_id FROM dispatch_requests WHERE request_id=?", request.RequestID).Scan(&prior, &priorID)
	if err == nil {
		run, err := getRun(ctx, tx, priorID)
		if err != nil {
			return Run{}, "", err
		}
		if run.scope != scope || prior != fingerprint {
			return Run{}, "", conflict("message identity already belongs to another dispatch")
		}
		pending, err := scanString(tx.QueryRowContext(ctx, `SELECT p.id FROM pending_events p JOIN events e ON e.id=p.event_id WHERE e.source_key=? AND p.scope=?`, source, scope))
		return run, pending, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Run{}, "", err
	}
	if err := validateSelectedProject(ctx, tx, request.ProjectID); err != nil {
		return Run{}, "", err
	}
	if err := resolveDispatchCWD(ctx, tx, &request); err != nil {
		return Run{}, "", err
	}
	if err := resolveDispatchModel(ctx, tx, &request, modelAuthority{}, request.Profile); err != nil {
		return Run{}, "", err
	}
	now := nowStamp()
	run, err := createRun(ctx, tx, request, platform.ID("R"), scope, now)
	if err != nil {
		return Run{}, "", err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO dispatch_requests(request_id,request_json,run_id) VALUES(?,?,?)", request.RequestID, fingerprint, run.ID); err != nil {
		return Run{}, "", err
	}
	event, created, err := insertEvent(ctx, tx, source, channelInput, "", fingerprint, true, now)
	if err != nil {
		return Run{}, "", err
	}
	if !created {
		return Run{}, "", conflict("message event identity already exists")
	}
	pending, err := enqueue(ctx, tx, request, scope, event, "", 0, run.ID, now)
	return run, pending, err
}
