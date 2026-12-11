package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type Schedule struct {
	ReviewBy string `json:"review_by,omitempty"`
	ID       string `json:"id"`
	Dispatch
	ModelSelection     *ModelSelection   `json:"model_selection,omitempty"`
	Skill              string            `json:"skill,omitempty"`
	TimingKind         string            `json:"timing_kind"`
	TimingSpec         string            `json:"timing_spec"`
	Timezone           string            `json:"timezone"`
	NextDueAt          string            `json:"next_due_at,omitempty"`
	LastDispatchAt     string            `json:"last_dispatch_at,omitempty"`
	State              string            `json:"state"`
	TargetStatus       string            `json:"target_status,omitempty"`
	MergeFollowupState string            `json:"merge_followup_state,omitempty"`
	MergeWaitOutcome   *MergeWaitOutcome `json:"merge_wait_outcome,omitempty"`
	LatestRun          *ScheduleRun      `json:"latest_run,omitempty"`
	Revision           int               `json:"revision"`
	CreatedAt          string            `json:"created_at"`
	UpdatedAt          string            `json:"updated_at"`
}

type scheduleChange struct {
	ReturnToManager  bool `json:"return_to_manager,omitempty"`
	mergeReturn      *managerReturn
	ReviewBy         *string `json:"review_by,omitempty"`
	TargetKind       *string `json:"target_kind"`
	Target           *string `json:"target"`
	ProjectID        *string `json:"project_id,omitempty"`
	Role             *string `json:"role"`
	Profile          *string `json:"profile"`
	SessionID        *string `json:"session_id"`
	Prompt           *string `json:"prompt"`
	Skill            *string `json:"skill"`
	CWD              *string `json:"cwd"`
	At               *string `json:"at"`
	After            *string `json:"after"`
	Every            *string `json:"every"`
	Cron             *string `json:"cron"`
	WhenGitLabMerged *string `json:"when_gitlab_merged,omitempty"`
	WhenGerritMerged *string `json:"when_gerrit_merged,omitempty"`
	Timezone         *string `json:"timezone"`
	State            *string `json:"state"`
	Revision         *int    `json:"revision"`
	RequestID        string  `json:"request_id"`
	ModelPreset      *string `json:"model_preset,omitempty"`
	Model            *string `json:"model,omitempty"`
	ModelEffort      *string `json:"model_effort,omitempty"`
	ModelRole        *string `json:"model_role,omitempty"`
	ModelReason      *string `json:"model_reason,omitempty"`
	ModelLocked      *bool   `json:"model_locked,omitempty"`
	matchGitLabWatch *GitLabWatchMatcher
	matchGerritWatch *GerritWatchMatcher
	modelAuthority   modelAuthority
	modelFromRun     *ModelSelection
}

const scheduleColumns = `id,target_kind,target,role,profile,session_id,prompt,skill,cwd,timing_kind,timing_spec,timezone,next_due_at,last_dispatch_at,state,revision,created_at,updated_at,project_id,model_request,model_selection,
coalesce((SELECT 'origin_manager' FROM events arm WHERE arm.source_key='origin-review:'||s.id AND arm.kind='manager_chat.review_armed'),
 (SELECT 'project_manager' FROM pending_events p JOIN events e ON e.id=p.event_id WHERE p.schedule_id=s.id AND ` + projectReviewEventSQL + ` LIMIT 1),'')`

func scanSchedule(s scanner) (Schedule, error) {
	var x Schedule
	var modelRequest, model string
	err := s.Scan(&x.ID, &x.TargetKind, &x.Target, &x.Role, &x.Profile, &x.SessionID, &x.Prompt, &x.Skill, &x.CWD, &x.TimingKind, &x.TimingSpec, &x.Timezone, &x.NextDueAt, &x.LastDispatchAt, &x.State, &x.Revision, &x.CreatedAt, &x.UpdatedAt, &x.ProjectID, &modelRequest, &model, &x.ReviewBy)
	if err != nil {
		return x, err
	}
	if err := json.Unmarshal([]byte(modelRequest), &x.modelRequest); err != nil {
		return x, err
	}
	x.model, err = parseModelSelection(model)
	x.ModelSelection = x.model
	return x, err
}
func getSchedule(ctx context.Context, q queryer, id string) (Schedule, error) {
	return scanSchedule(q.QueryRowContext(ctx, "SELECT "+scheduleColumns+" FROM schedules s WHERE id=?", id))
}

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

func cronSchedule(spec, zone string) (cron.Schedule, error) {
	if strings.HasPrefix(spec, "CRON_TZ=") || strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "@every") {
		return nil, invalid("use timezone and every fields for timezone and fixed intervals")
	}
	schedule, err := cronParser.Parse("CRON_TZ=" + zone + " " + spec)
	if err != nil {
		return nil, invalid("invalid cron expression: " + err.Error())
	}
	return schedule, nil
}

func scheduleDue(s Schedule, now time.Time) (time.Time, error) {
	zone, err := time.LoadLocation(s.Timezone)
	if err != nil || s.Timezone == "Local" {
		return time.Time{}, invalid("timezone must be UTC or an IANA timezone")
	}
	switch s.TimingKind {
	case "after", "every":
		interval, err := time.ParseDuration(s.TimingSpec)
		if err != nil || interval <= 0 {
			return time.Time{}, invalid("interval must be a positive Go duration")
		}
		return now.Add(interval), nil
	case "at":
		t, err := time.Parse(time.RFC3339, s.TimingSpec)
		if err == nil {
			return t, nil
		}
		for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
			if t, err = time.ParseInLocation(layout, s.TimingSpec, zone); err == nil {
				return t, nil
			}
		}
		return time.Time{}, invalid("at must be RFC3339 or a local date and time")
	case "cron":
		c, err := cronSchedule(s.TimingSpec, s.Timezone)
		if err != nil {
			return time.Time{}, err
		}
		next := c.Next(now)
		if next.IsZero() {
			return time.Time{}, invalid("cron expression has no upcoming occurrence")
		}
		return next, nil
	default:
		return time.Time{}, invalid("provide one of at, after, every or cron")
	}
}

func applyScheduleChange(s *Schedule, c scheduleChange, now time.Time) (bool, error) {
	previousZone := s.Timezone
	fields := []struct {
		dst *string
		src *string
	}{
		{&s.TargetKind, c.TargetKind}, {&s.Target, c.Target}, {&s.ProjectID, c.ProjectID}, {&s.Role, c.Role}, {&s.Profile, c.Profile}, {&s.SessionID, c.SessionID}, {&s.Prompt, c.Prompt}, {&s.Skill, c.Skill}, {&s.CWD, c.CWD}, {&s.Timezone, c.Timezone},
		{&s.ModelPreset, c.ModelPreset}, {&s.Model, c.Model}, {&s.ModelEffort, c.ModelEffort}, {&s.ModelRole, c.ModelRole}, {&s.ModelReason, c.ModelReason},
	}
	changed := false
	for _, f := range fields {
		if f.src != nil && *f.dst != *f.src {
			*f.dst = *f.src
			changed = true
		}
	}
	if c.ModelLocked != nil && s.ModelLocked != *c.ModelLocked {
		s.ModelLocked = *c.ModelLocked
		changed = true
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	choices := []struct {
		kind  string
		value *string
	}{{"at", c.At}, {"after", c.After}, {"every", c.Every}, {"cron", c.Cron}}
	timingChanged := false
	for _, choice := range choices {
		if choice.value == nil {
			continue
		}
		if timingChanged {
			return false, invalid("provide one of at, after, every or cron")
		}
		s.TimingKind = choice.kind
		s.TimingSpec = strings.TrimSpace(*choice.value)
		timingChanged = true
	}
	if timingChanged || (s.NextDueAt != "" && previousZone != s.Timezone && (s.TimingKind == "at" || s.TimingKind == "cron")) {
		next, err := scheduleDue(*s, now)
		if err != nil {
			return false, err
		}
		s.NextDueAt = stamp(next)
		changed = true
	} else if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "Local" {
		return false, invalid("timezone must be UTC or an IANA timezone")
	}
	if c.State != nil && *c.State != s.State {
		switch *c.State {
		case "active", "paused", "cancelled":
			if *c.State == "active" && s.NextDueAt == "" {
				return false, conflict("provide new timing to reschedule a one-time schedule")
			}
			s.State = *c.State
			changed = true
		default:
			return false, invalid("state must be active, paused or cancelled")
		}
	}
	return changed, nil
}

func changeSchedule(ctx context.Context, tx *sql.Tx, id string, c scheduleChange, now time.Time) (Schedule, error) {
	var s Schedule
	created := id == ""
	at := stamp(now)
	if created {
		s = Schedule{ID: platform.ID("S"), State: "active", Revision: 1, CreatedAt: at}
	} else {
		var err error
		s, err = getSchedule(ctx, tx, id)
		if err != nil {
			return s, err
		}
		if c.Revision != nil && *c.Revision != s.Revision {
			return s, conflict("schedule revision has changed")
		}
	}
	if c.modelAuthority.runID != "" && (c.After != nil || c.At != nil || c.Every != nil || c.Cron != nil || (c.State != nil && *c.State == "active")) {
		if err := preventDelegationCheckFollowup(ctx, tx, c.modelAuthority.runID); err != nil {
			return s, err
		}
	}
	if !created && (c.Every != nil || c.Cron != nil) {
		scope, err := delegationCheckScope(ctx, tx, s.ID)
		if err != nil {
			return s, err
		}
		if scope != "" {
			return s, invalid("a delegation check must be one-time")
		}
	}
	initial := s
	var changed bool
	var err error
	if s.ReviewBy == projectReviewBy {
		switch {
		case c.State != nil && *c.State == "cancelled":
			changed = s.State != "cancelled"
			s.State, s.NextDueAt = "cancelled", ""
		case c.State != nil && *c.State == "paused":
			var pending bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_events p JOIN events e ON e.id=p.event_id
				WHERE p.schedule_id=? AND e.kind=? AND p.state IN ('parked','queued') AND NOT e.retired)`, s.ID, projectReviewInput).Scan(&pending)
			if err != nil {
				return s, err
			}
			if !pending && s.State != "paused" {
				return s, conflict("this one-time project review cannot be paused; cancel it if still needed")
			}
			changed, s.State = pending, "paused"
		default:
			return s, conflict("this one-time project review cannot be resumed or edited; use the original delegation to arrange a new review")
		}
	} else if c.ReviewBy != nil || s.ReviewBy != "" {
		changed, err = prepareOriginReview(ctx, tx, &s, c, created, now)
	} else if c.WhenGitLabMerged != nil || c.WhenGerritMerged != nil || isMergeWait(s.TimingKind) {
		changed, err = prepareMergeWait(ctx, tx, &s, c, created, now)
	} else {
		changed, err = applyScheduleChange(&s, c, now)
		if err == nil && (changed || created) {
			err = prepareTimedSchedule(ctx, tx, &s, initial, c, created)
		}
	}
	if err != nil || !created && !changed {
		return s, err
	}
	s.UpdatedAt = at
	if created {
		_, err = tx.ExecContext(ctx, `INSERT INTO schedules(id,target_kind,target,role,profile,session_id,prompt,skill,cwd,timing_kind,timing_spec,timezone,next_due_at,last_dispatch_at,state,revision,created_at,updated_at,project_id,model_request,model_selection) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.ID, s.TargetKind, s.Target, s.Role, s.Profile, s.SessionID, s.Prompt, s.Skill, s.CWD, s.TimingKind, s.TimingSpec, s.Timezone, s.NextDueAt, s.LastDispatchAt, s.State, s.Revision, s.CreatedAt, s.UpdatedAt, s.ProjectID, marshal(s.modelRequest), modelSelectionJSON(s.model))
	} else {
		s.Revision++
		_, err = tx.ExecContext(ctx, `UPDATE schedules SET target_kind=?,target=?,role=?,profile=?,session_id=?,prompt=?,skill=?,cwd=?,timing_kind=?,timing_spec=?,timezone=?,next_due_at=?,state=?,revision=?,updated_at=?,project_id=?,model_request=?,model_selection=? WHERE id=?`, s.TargetKind, s.Target, s.Role, s.Profile, s.SessionID, s.Prompt, s.Skill, s.CWD, s.TimingKind, s.TimingSpec, s.Timezone, s.NextDueAt, s.State, s.Revision, s.UpdatedAt, s.ProjectID, marshal(s.modelRequest), modelSelectionJSON(s.model), s.ID)
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE pending_events SET state='cancelled',updated_at=? WHERE schedule_id=? AND state IN ('queued','claimed','parked')`, at, s.ID)
		}
	}
	if err != nil {
		return s, err
	}
	kind := "schedule.updated"
	if created {
		kind = "schedule.created"
	}
	return s, platform.Activity(ctx, tx, kind, s.ID, "Execution schedule "+s.State)
}

func prepareTimedSchedule(ctx context.Context, tx *sql.Tx, s *Schedule, initial Schedule, c scheduleChange, created bool) error {
	if initial.State == "completed" && s.State == "completed" && s.NextDueAt != "" {
		s.State = "active"
	}
	declaredProfile := s.Profile
	if s.State == "active" || created || s.modelRequest != initial.modelRequest ||
		s.Profile != initial.Profile || s.SessionID != initial.SessionID {
		if err := normalizeDispatch(ctx, tx, &s.Dispatch, s.State != "active"); err != nil {
			return err
		}
		if err := validateSelectedProject(ctx, tx, s.ProjectID); err != nil {
			return err
		}
	}
	if err := configureScheduleModel(ctx, tx, s, initial, c, created, declaredProfile); err != nil {
		return err
	}
	if strings.TrimSpace(s.Prompt) == "" && strings.TrimSpace(s.Skill) == "" {
		return invalid("prompt or skill is required")
	}
	if s.TimingKind == "" {
		return invalid("provide one of at, after, every, cron, when_gitlab_merged or when_gerrit_merged")
	}
	return nil
}

func stringPointer(s string) *string { return &s }

func tickSchedules(ctx context.Context, db *sql.DB, now time.Time) error {
	_, err := record(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		due, err := scanList(ctx, tx, "SELECT "+scheduleColumns+
			` FROM schedules s WHERE s.state='active' AND s.next_due_at<>'' AND s.next_due_at<=?
			AND NOT (s.target_kind='artifact' AND `+blockedSCMArtifactSQL("s.target")+`)
			AND (s.project_id='' OR EXISTS (SELECT 1 FROM missions m WHERE m.id=s.project_id AND m.kind='project'))
			AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.handoff_schedule=s.id AND (r.status IN ('starting','running','unknown') OR r.needs_review))
			ORDER BY s.next_due_at LIMIT 50`, scanSchedule, stamp(now), platform.SCMActivityCutoff(now))
		if err != nil {
			return struct{}{}, err
		}
		for _, s := range due {
			if err := dispatchSchedule(ctx, tx, s, now); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func dispatchSchedule(ctx context.Context, tx *sql.Tx, s Schedule, now time.Time) error {
	planned, err := time.Parse(timestamp, s.NextDueAt)
	if err != nil {
		return err
	}
	missed := int64(0)
	next, state := "", "completed"
	switch s.TimingKind {
	case "every":
		interval, err := time.ParseDuration(s.TimingSpec)
		if err != nil {
			return err
		}
		missed = int64(now.Sub(planned) / interval)
		next, state = stamp(now.Add(interval-now.Sub(planned)%interval)), "active"
	case "cron":
		c, err := cronSchedule(s.TimingSpec, s.Timezone)
		if err != nil {
			return err
		}
		for t := c.Next(planned); !t.IsZero() && !t.After(now) && missed < 10000; t = c.Next(t) {
			missed++
		}
		if t := c.Next(now); !t.IsZero() {
			next, state = stamp(t), "active"
		}
	}
	nowText := stamp(now)
	key := fmt.Sprintf("schedule:%s:%d:%s", s.ID, s.Revision, s.NextDueAt)
	if s.ReviewBy == projectReviewBy {
		return fireProjectReview(ctx, tx, s, now)
	}
	if s.ReviewBy == originManager {
		return fireOriginReview(ctx, tx, s, key, nowText)
	}
	var queued int
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM pending_events WHERE schedule_id=? AND state='queued'", s.ID).Scan(&queued); err != nil {
		return err
	}

	kind := "schedule.due"
	checkScope, err := delegationCheckScope(ctx, tx, s.ID)
	if err != nil {
		return err
	}
	if checkScope != "" {
		kind = delegationCheckInput
		s.Prompt, s.Skill = delegationCheckPrompt, ""
	}
	event, created, err := insertEvent(ctx, tx, key, kind, "", marshal(map[string]any{"schedule_id": s.ID, "planned_at": s.NextDueAt, "missed": missed, "coalesced": queued != 0, "instruction": s.Prompt, "skill": s.Skill}), true, nowText)
	if err != nil {
		return err
	}
	if created && queued == 0 {
		d := s.Dispatch
		if d.model != nil {
			d.Profile = d.model.Profile
		} else if err := resolveDispatchModel(ctx, tx, &d, modelAuthority{}, d.Profile); err != nil {
			return err
		}
		if err := resolveDispatchCWD(ctx, tx, &d); err != nil {
			return err
		}
		if s.Skill != "" {
			d.Prompt = strings.TrimSpace(d.Prompt + "\nUse the " + s.Skill + " skill.")
		}
		scope, err := dispatchScope(ctx, tx, d, s.ID)
		if errors.Is(err, sql.ErrNoRows) {
			scope = scopeFor(d.TargetKind, d.Target)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if checkScope != "" {
			scope = checkScope
		}
		pending, err := enqueue(ctx, tx, d, scope, event, s.ID, s.Revision, "", nowText)
		if err != nil {
			return err
		}
		if checkScope != "" {
			_, err = tx.ExecContext(ctx, `UPDATE pending_events SET state='handled' WHERE id=? AND NOT EXISTS (SELECT 1`+outstandingDelegations+`)`, pending, "delegation-check:"+s.ID, scope, managerResultInput)
			if err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE schedules SET next_due_at=?,state=?,last_dispatch_at=?,updated_at=? WHERE id=?", next, state, nowText, nowText, s.ID); err != nil {
		return err
	}
	if created && (queued == 0 || missed > 0) {
		return platform.Activity(ctx, tx, "schedule.due", s.ID, "Scheduled occurrence recorded")
	}
	return nil
}
