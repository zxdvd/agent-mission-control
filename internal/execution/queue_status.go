package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/zxdvd/agent-mission-control/internal/platform"
	"strings"
	"time"
)

type QueueStatus struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	RunID   string `json:"run_id,omitempty"`
}

type slotUsage struct{ work, urgent, manager int }

func readSlotUsage(ctx context.Context, q queryer) (slotUsage, error) {
	var s slotUsage
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(slot='work'),0),COALESCE(SUM(slot='urgent'),0),COALESCE(SUM(slot='manager'),0)
	  FROM runs WHERE `+platform.RunLocationSQL("runs")+`='' AND status IN ('starting','running','unknown')`).Scan(&s.work, &s.urgent, &s.manager)
	return s, err
}

func (s slotUsage) firstAvailable(limits concurrencyLimits, d Dispatch) string {
	if d.Role == "manager" {
		if s.manager < limits.Manager {
			return "manager"
		}
		return ""
	}
	if s.work < limits.Work {
		return "work"
	}
	if d.Urgent && s.urgent < limits.Urgent {
		return "urgent"
	}
	return ""
}

type queueSnapshot struct {
	cfg      runtimeConfig
	limits   concurrencyLimits
	usage    slotUsage
	hasSlots bool
}

func readQueueSnapshot(ctx context.Context, q queryer) queueSnapshot {
	s := queueSnapshot{cfg: loadRuntime()}
	limits, err := currentConcurrency(ctx, q, s.cfg)
	if err != nil {
		return s
	}
	usage, err := readSlotUsage(ctx, q)
	if err == nil {
		s.hasSlots, s.limits, s.usage = true, limits, usage
	}
	return s
}

func (s queueSnapshot) waiting(ctx context.Context, q queryer, d Dispatch, scope, artifact, excludeRun string, inProcess bool) (*QueueStatus, error) {
	// Active and unverified attempts reserve their scope independently of
	// current executables. Reconciliation keeps its own reason after a restart.
	if artifact == "" && d.TargetKind == "artifact" {
		artifact = d.Target
	}
	var runID, status, runError string
	var review, hold bool
	err := q.QueryRowContext(ctx, `SELECT r.id,r.status,r.error,r.needs_review,r.manual_hold FROM runs r
	  WHERE `+blocksScopeOnThisHost+` AND r.id<>? AND (r.status IN ('starting','running','unknown') OR r.needs_review OR r.manual_hold)
	    AND (r.scope=? OR (?<>'' AND r.session_id=?) OR (r.target_kind='artifact' AND r.target=?)
	         OR r.scope IN (SELECT old_scope FROM execution_scope_redirects WHERE scope=?) OR `+
		managerFamilyBlock("?", "?", "?")+`)
	  ORDER BY (r.needs_review OR r.status='unknown' OR r.error=?) DESC,r.created_at LIMIT 1`,
		excludeRun, scope, d.SessionID, d.SessionID, artifact, scope, d.TargetKind, d.Target, scope, cancellationPending).
		Scan(&runID, &status, &runError, &review, &hold)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if review || status == "unknown" || runError == cancellationPending {
		return &QueueStatus{Code: "reconcile", RunID: runID}, nil
	}
	if hold {
		return &QueueStatus{Code: "manual_hold", RunID: runID}, nil
	}
	if runID != "" {
		return &QueueStatus{Code: "active_scope", RunID: runID}, nil
	}
	if !inProcess || s.cfg.disabled {
		if _, reason := s.cfg.availableFor(d); reason != "" {
			return &QueueStatus{Code: "runtime_unavailable", Message: reason}, nil
		}
	}
	if strings.HasPrefix(scope, "work:") {
		state, err := scanString(q.QueryRowContext(ctx, "SELECT status FROM work_items WHERE id=?", strings.TrimPrefix(scope, "work:")))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if state == "paused" || state == "cancelled" || (state == "done" && d.TargetKind == "work" && artifact == "") {
			return &QueueStatus{Code: "inactive_target"}, nil
		}
	}
	if s.hasSlots && s.usage.firstAvailable(s.limits, d) == "" {
		return &QueueStatus{Code: "capacity"}, nil
	}
	return nil, nil
}

func readRunStatus(ctx context.Context, db *sql.DB, id string) (Run, error) {
	r, err := getRun(ctx, db, id)
	if err != nil {
		return r, err
	}
	if err := annotateRunStatus(ctx, db, readQueueSnapshot(ctx, db), &r); err != nil {
		return r, err
	}
	if r.LocationReason == "" && r.Waiting == nil && !attemptMayBeActive(r) && r.Status != "queued" {
		err = db.QueryRowContext(ctx, `SELECT count(*) FROM run_inputs i JOIN pending_events p ON p.id=i.pending_id
			WHERE i.run_id=? AND p.state='parked' AND p.preferred_run=i.run_id AND `+platform.LocalPendingSQL+`
			AND NOT (`+supersededParkedInputSQL+`)`, r.ID).Scan(&r.RetryableParkedInputs)
	}
	return r, err
}

func annotateRunStatus(ctx context.Context, q queryer, s queueSnapshot, r *Run) error {
	if r.LocationReason != "" {
		return nil
	}
	switch {
	case r.NeedsReview || r.Status == "unknown" || r.Error == cancellationPending:
		r.Waiting = &QueueStatus{Code: "reconcile", RunID: r.ID}
	case r.ManualHold:
		r.Waiting = &QueueStatus{Code: "manual_hold", RunID: r.ID}
	case r.Status == "queued":
		if r.TargetKind == "work" && r.SessionID != "" {
			pin, err := RequiredChatNativeIDForRun(ctx, q, r.ID, r.scope)
			if err != nil {
				return err
			}
			r.Waiting, err = chatSessionWait(ctx, q, s.cfg, r.Dispatch, pin)
			if err != nil || r.Waiting != nil {
				return err
			}
		}
		waiting, err := s.waiting(ctx, q, r.Dispatch, r.scope, "", r.ID, false)
		r.Waiting = waiting
		return err
	}
	return nil
}

func annotatePending(ctx context.Context, db *sql.DB, items []Pending, gerritWatch GerritWatchMatcher) error {
	s := readQueueSnapshot(ctx, db)
	for i := range items {
		p := &items[i]
		if p.Historical {
			continue
		}
		switch p.State {
		case "expired":
			p.Waiting = &QueueStatus{Code: "artifact_outside_window"}
		case "parked":
			p.Waiting = &QueueStatus{Code: "reconcile"}
		case "queued":
			var reason string
			var err error
			now := time.Now()
			mergeCheck := isMergeInput(p.Kind)
			if (p.Kind == chatWorkInput || p.Kind == chatRevisionInput) && p.dispatch.SessionID != "" {
				var input chatWorkInputPayload
				if err := json.Unmarshal(p.Payload, &input); err != nil {
					return err
				}
				input.Dispatch.model = p.ModelSelection
				p.Waiting, err = chatSessionWait(ctx, db, s.cfg, input.Dispatch, input.RequiredNativeID)
				if err != nil {
					return err
				}
				if p.Waiting != nil {
					continue
				}
			}
			if mergeCheck {
				var confirmed bool
				_, confirmed, err = readMergeReceipt(ctx, db, p.ID, p.Kind, gerritWatch)
				if !confirmed {
					reason = "merge_detail_unconfirmed"
				}
			} else if p.ArtifactID != "" {
				reason, err = scmObservationWait(ctx, db, p.EventID, now)
			} else if p.ScheduleID != "" && p.TargetKind == "artifact" {
				reason, err = scmArtifactWait(ctx, db, p.Target, now)
			}
			if err != nil {
				return err
			}
			if reason != "" {
				p.Waiting = &QueueStatus{Code: reason}
				continue
			}
			p.dispatch.model = p.ModelSelection
			waiting, err := s.waiting(ctx, db, p.dispatch, p.scope, p.ArtifactID, "", mergeCheck)
			if err != nil {
				return err
			}
			p.Waiting = waiting
		}
	}
	return nil
}
