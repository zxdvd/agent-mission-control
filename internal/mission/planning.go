package mission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type missionEdit struct {
	ParentID         *string `json:"parent_id"`
	Kind             *string `json:"kind"`
	Title            *string `json:"title"`
	Objective        *string `json:"objective"`
	SuccessCriteria  *string `json:"success_criteria"`
	ContextMD        *string `json:"context_md"`
	Status           *string `json:"status"`
	Value            *string `json:"value"`
	Priority         *int64  `json:"priority"`
	TargetDate       *string `json:"target_date"`
	Health           *string `json:"health"`
	FollowupMode     *string `json:"followup_mode"`
	DefaultCWD       *string `json:"default_cwd"`
	ExpectedRevision int64   `json:"expected_revision"`
}

// A plan can name a mission directly or name a work item that belongs to one.
const planMissionIDsSQL = `SELECT CASE WHEN e.target_type='mission' THEN e.target_id ELSE w.mission_id END
	FROM plan_entries e LEFT JOIN work_items w ON e.target_type='work' AND w.id=e.target_id
	WHERE e.plan_id=?`

func (s store) listMissions(w http.ResponseWriter, r *http.Request) {
	filters := []string{"status", "kind", "parent_id"}
	search := []string{"title", "objective", "success_criteria"}
	if plan := r.URL.Query().Get("plan_id"); plan != "" {
		s.list(w, r, "missions", filters, search, `missions.id IN (`+planMissionIDsSQL+`)`, plan)
		return
	}
	s.list(w, r, "missions", filters, search, "")
}

func (s store) getMission(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	item, err := get(ctx, s.db, "missions", chi.URLParam(r, "id"))
	if err == nil && item["kind"] == "project" {
		item["followup_runtime_paused"] = os.Getenv("PMC_RUNTIME_DISABLED") == "1"
		if id := stringValue(item, "followup_last_work"); id != "" {
			var title string
			err = s.db.QueryRowContext(ctx, "SELECT title FROM work_items WHERE id=? AND mission_id=?", id, item["id"]).Scan(&title)
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
				item["followup_last_work"] = ""
			}
			item["followup_last_work_title"] = title
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, item)
}

func (s store) createMission(w http.ResponseWriter, r *http.Request) {
	var edit missionEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusCreated, func(ctx context.Context, tx *sql.Tx) (record, error) {
		return createMission(ctx, tx, edit)
	})
}

func createMission(ctx context.Context, tx *sql.Tx, edit missionEdit) (record, error) {
	defaults := record{
		"id": platform.ID("M"), "parent_id": nil, "kind": "goal", "title": "", "objective": "",
		"success_criteria": "", "context_md": "", "status": "open", "value": "", "priority": int64(0),
		"target_date": "", "health": "",
	}
	item := merged(defaults, edit.fields(defaults))
	if err := validateMission(ctx, tx, item); err != nil {
		return nil, err
	}
	return add(ctx, tx, "missions", "mission.created", stringValue(item, "title"), item)
}

// Project identifies a named project mission.
type Project struct{ ID, Title string }

// ErrAmbiguousProjectTitle indicates that multiple projects have the requested name.
var ErrAmbiguousProjectTitle = errors.New("multiple projects match the title")

// FindOrCreateNamedProject resolves a project by name or saves it with ordinary mission defaults.
func FindOrCreateNamedProject(ctx context.Context, tx *sql.Tx, title string) (project Project, created bool, err error) {
	return findOrCreateProject(ctx, tx, title, missionEdit{})
}

// FindOrCreateProjectDraft applies the ordinary project fields to a new project.
// An existing project of the same name is returned without modifying it.
func FindOrCreateProjectDraft(ctx context.Context, tx *sql.Tx, title string, draft json.RawMessage) (Project, bool, error) {
	var edit missionEdit
	if err := json.Unmarshal(draft, &edit); err != nil {
		return Project{}, false, err
	}
	return findOrCreateProject(ctx, tx, title, edit)
}

func findOrCreateProject(ctx context.Context, tx *sql.Tx, title string, edit missionEdit) (project Project, created bool, err error) {
	title = strings.TrimSpace(title)
	project, err = findProjectByTitle(ctx, tx, title, edit.ParentID)
	if err != nil || project.ID != "" {
		return project, false, err
	}
	kind := "project"
	edit.Kind, edit.Title = &kind, &title
	item, err := createMission(ctx, tx, edit)
	if err != nil {
		return Project{}, false, err
	}
	return Project{ID: stringValue(item, "id"), Title: stringValue(item, "title")}, true, nil
}

func findProjectByTitle(ctx context.Context, tx *sql.Tx, title string, parent *string) (Project, error) {
	statement := `SELECT id,title FROM missions WHERE kind='project' AND trim(title,char(9,10,11,12,13,32)) = ? COLLATE NOCASE`
	args := []any{title}
	if parent != nil {
		statement += " AND COALESCE(parent_id,'')=?"
		args = append(args, *parent)
	}
	rows, err := tx.QueryContext(ctx, statement+" LIMIT 2", args...)
	if err != nil {
		return Project{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return Project{}, rows.Err()
	}
	var project Project
	if err := rows.Scan(&project.ID, &project.Title); err != nil {
		return Project{}, err
	}
	if rows.Next() {
		return Project{}, ErrAmbiguousProjectTitle
	}
	return project, rows.Err()
}

func (s store) patchMission(w http.ResponseWriter, r *http.Request) {
	var edit missionEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		current, err := get(ctx, tx, "missions", chi.URLParam(r, "id"))
		if err != nil {
			return nil, err
		}
		if err := checkRevision(current, edit.ExpectedRevision); err != nil {
			return nil, err
		}
		fields := edit.fields(current)
		item := merged(current, fields)
		if err := validateMission(ctx, tx, item); err != nil {
			return nil, err
		}
		return amend(ctx, tx, "missions", "mission.updated", item["title"].(string), current, fields)
	})
}

func (e missionEdit) fields(current record) record {
	fields := stringsChanged(current, map[string]*string{
		"kind": e.Kind, "title": e.Title, "objective": e.Objective, "success_criteria": e.SuccessCriteria,
		"context_md": e.ContextMD, "status": e.Status, "value": e.Value, "target_date": e.TargetDate, "health": e.Health,
		"default_cwd": e.DefaultCWD, "followup_mode": e.FollowupMode,
	})
	if _, changed := fields["followup_mode"]; changed {
		fields["followup_after"], fields["followup_error"] = "", ""
	}
	clearableReference(fields, current, "parent_id", e.ParentID)
	if e.Priority != nil {
		change(fields, current, "priority", *e.Priority)
	}
	return fields
}

func validateMission(ctx context.Context, tx *sql.Tx, item record) error {
	if strings.TrimSpace(item["title"].(string)) == "" {
		return bad("title is required")
	}
	kind := item["kind"].(string)
	if !oneOf(kind, "goal", "project", "service") {
		return bad("kind must be goal, project, or service")
	}
	if mode, exists := item["followup_mode"]; exists && (mode != "off" && mode != "draft" || mode == "draft" && kind != "project") {
		return bad("followup_mode must be off, or draft for a project")
	}
	if cwd := stringValue(item, "default_cwd"); cwd != "" {
		if kind != "project" {
			return bad("default_cwd is allowed only for project missions")
		}
		if !filepath.IsAbs(cwd) || strings.ContainsAny(cwd, "\r\n\x00") {
			return bad("default_cwd must be an absolute execution-host directory path")
		}
	}
	if !oneOf(item["status"].(string), "open", "active", "paused", "done", "cancelled") {
		return bad("status must be open, active, paused, done, or cancelled")
	}
	if value := item["target_date"].(string); value != "" && !validDate(value) {
		return bad("target_date must use YYYY-MM-DD")
	}
	parent := stringValue(item, "parent_id")
	if parent == "" {
		return nil
	}
	if err := reference(ctx, tx, "missions", parent, "parent mission"); err != nil {
		return err
	}
	const ancestorLookup = `WITH RECURSIVE ancestors(id,parent_id) AS (
  SELECT id,parent_id FROM missions WHERE id=?
  UNION SELECT missions.id,missions.parent_id FROM missions JOIN ancestors ON missions.id=ancestors.parent_id
) SELECT EXISTS (SELECT 1 FROM ancestors WHERE id=?)`
	var cycle bool
	if err := tx.QueryRowContext(ctx, ancestorLookup, parent, item["id"]).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return bad("parent_id would create a mission cycle")
	}
	return nil
}

type planEdit struct {
	Title            *string `json:"title"`
	Scope            *string `json:"scope"`
	PeriodStart      *string `json:"period_start"`
	PeriodEnd        *string `json:"period_end"`
	SummaryMD        *string `json:"summary_md"`
	ExpectedOutcomes *string `json:"expected_outcomes"`
	Status           *string `json:"status"`
	Reason           *string `json:"reason"`
	ExpectedRevision int64   `json:"expected_revision"`
}

func (s store) listPlans(w http.ResponseWriter, r *http.Request) {
	filters := []string{"status", "scope", "period_start", "period_end"}
	search := []string{"title", "summary_md", "expected_outcomes"}
	query := r.URL.Query()
	const current = `status='active' AND date('now') BETWEEN period_start AND period_end`
	if window := query.Get("window"); oneOf(window, "week", "month", "half") {
		fixed := `status<>'archived' AND period_end>=date('now')`
		if query.Get("current") == "true" {
			fixed = current
		}
		s.list(w, r, "plans", filters, search, fixed+` AND (`+platform.PlanWindowSQL+`)=?`, window)
		return
	}
	if query.Get("current") == "true" {
		s.list(w, r, "plans", filters, search, current)
		return
	}
	s.list(w, r, "plans", filters, search, "")
}

func (s store) getPlan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	item, err := get(ctx, s.db, "plans", id)
	if err != nil {
		fail(w, err)
		return
	}
	entries, err := s.planEntries(ctx, id, "", 30)
	if err != nil {
		fail(w, err)
		return
	}
	item["entries"] = entries["items"]
	if cursor := entries["next_cursor"]; cursor != nil {
		item["entries_next_cursor"] = cursor
	}
	if r.URL.Query().Get("include_related_missions") == "true" {
		const previewSize = 30
		const query = `SELECT id,title,kind FROM missions WHERE id IN (` + planMissionIDsSQL + `) ORDER BY title,id LIMIT ?`
		missions, err := readRecords(ctx, s.db, query, id, previewSize+1)
		if err != nil {
			fail(w, err)
			return
		}
		if len(missions) > previewSize {
			missions = missions[:previewSize]
			item["related_missions_has_more"] = true
		}
		item["related_missions"] = missions
	}
	platform.JSON(w, http.StatusOK, item)
}

func (s store) createPlan(w http.ResponseWriter, r *http.Request) {
	var edit planEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusCreated, func(ctx context.Context, tx *sql.Tx) (record, error) {
		defaults := record{
			"id": platform.ID("P"), "title": "", "scope": "", "period_start": "", "period_end": "",
			"summary_md": "", "expected_outcomes": "", "status": "active", "reason": "",
		}
		item := merged(defaults, edit.fields(defaults))
		if err := validatePlan(item); err != nil {
			return nil, err
		}
		return add(ctx, tx, "plans", "plan.created", planSummary(item), item)
	})
}

func (s store) patchPlan(w http.ResponseWriter, r *http.Request) {
	var edit planEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		current, err := get(ctx, tx, "plans", chi.URLParam(r, "id"))
		if err != nil {
			return nil, err
		}
		if err := checkRevision(current, edit.ExpectedRevision); err != nil {
			return nil, err
		}
		fields := edit.fields(current)
		item := merged(current, fields)
		if err := validatePlan(item); err != nil {
			return nil, err
		}
		return amend(ctx, tx, "plans", "plan.updated", planSummary(item), current, fields)
	})
}

func (e planEdit) fields(current record) record {
	return stringsChanged(current, map[string]*string{
		"title": e.Title, "scope": e.Scope, "period_start": e.PeriodStart, "period_end": e.PeriodEnd,
		"summary_md": e.SummaryMD, "expected_outcomes": e.ExpectedOutcomes, "status": e.Status, "reason": e.Reason,
	})
}

func validatePlan(item record) error {
	start, stop := item["period_start"].(string), item["period_end"].(string)
	if !validDate(start) || !validDate(stop) || stop < start {
		return bad("period_start and period_end must form an ordered YYYY-MM-DD range")
	}
	if !oneOf(item["status"].(string), "draft", "active", "closed", "archived") {
		return bad("status must be draft, active, closed, or archived")
	}
	return nil
}

func validDate(value string) bool {
	_, err := time.Parse(time.DateOnly, value)
	return err == nil
}

func planSummary(item record) string {
	summary := item["title"].(string)
	if strings.TrimSpace(summary) == "" {
		summary = item["period_start"].(string) + " to " + item["period_end"].(string)
	}
	if reason := item["reason"].(string); reason != "" {
		summary += " · " + reason
	}
	return summary
}

type entryEdit struct {
	TargetType       *string `json:"target_type"`
	TargetID         *string `json:"target_id"`
	Title            *string `json:"title"`
	ExpectedOutcome  *string `json:"expected_outcome"`
	Status           *string `json:"status"`
	FocusOrder       *int64  `json:"focus_order"`
	CarryoverFrom    *string `json:"carryover_from"`
	Reason           *string `json:"reason"`
	ExpectedRevision int64   `json:"expected_revision"`
}

func (s store) getPlanEntry(w http.ResponseWriter, r *http.Request) {
	result, err := findEntry(r.Context(), s.db, chi.URLParam(r, "id"), chi.URLParam(r, "entryID"))
	if err != nil {
		fail(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, result)
}

func (s store) listPlanEntries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	if _, err := get(ctx, s.db, "plans", id); err != nil {
		fail(w, err)
		return
	}
	limit, err := pageSize(r)
	if err != nil {
		fail(w, err)
		return
	}
	after := r.URL.Query().Get("after")
	if after == "" {
		after = r.URL.Query().Get("cursor")
	}
	result, err := s.planEntries(ctx, id, after, limit)
	if err != nil {
		fail(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, result)
}

func (s store) planEntries(ctx context.Context, planID, after string, limit int) (record, error) {
	statement := "SELECT * FROM plan_entries WHERE plan_id=?"
	args := []any{planID}
	if after != "" {
		previous, err := findEntry(ctx, s.db, planID, after)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, bad("Unknown cursor")
		}
		if err != nil {
			return nil, err
		}
		statement += " AND (focus_order,created_at,id)>(?,?,?)"
		args = append(args, previous["focus_order"], previous["created_at"], previous["id"])
	}
	statement += " ORDER BY focus_order,created_at,id LIMIT ?"
	items, err := readRecords(ctx, s.db, statement, append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	return page(items, limit), nil
}

func findEntry(ctx context.Context, q reader, planID, id string) (record, error) {
	return readOne(ctx, q, "SELECT * FROM plan_entries WHERE id=? AND plan_id=?", id, planID)
}

func (s store) createPlanEntry(w http.ResponseWriter, r *http.Request) {
	var edit entryEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusCreated, func(ctx context.Context, tx *sql.Tx) (record, error) {
		plan, err := get(ctx, tx, "plans", chi.URLParam(r, "id"))
		if err != nil {
			return nil, err
		}
		defaults := record{
			"id": platform.ID("PE"), "plan_id": plan["id"], "target_type": "", "target_id": "", "title": "",
			"expected_outcome": "", "status": "candidate", "focus_order": int64(0), "carryover_from": nil, "reason": "",
		}
		item := merged(defaults, edit.fields(defaults))
		if err := validateEntry(ctx, tx, item); err != nil {
			return nil, err
		}
		return add(ctx, tx, "plan_entries", "plan.entry.created", entrySummary(item), item)
	})
}

func (s store) patchPlanEntry(w http.ResponseWriter, r *http.Request) {
	var edit entryEdit
	if !platform.Decode(w, r, &edit) {
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		current, err := findEntry(ctx, tx, chi.URLParam(r, "id"), chi.URLParam(r, "entryID"))
		if err != nil {
			return nil, err
		}
		if err := checkRevision(current, edit.ExpectedRevision); err != nil {
			return nil, err
		}
		fields := edit.fields(current)
		item := merged(current, fields)
		if err := validateEntry(ctx, tx, item); err != nil {
			return nil, err
		}
		keepCanonicalTarget(fields, current, item)
		return amend(ctx, tx, "plan_entries", "plan.entry.updated", entrySummary(item), current, fields)
	})
}

func (e entryEdit) fields(current record) record {
	fields := stringsChanged(current, map[string]*string{
		"target_type": e.TargetType, "target_id": e.TargetID, "title": e.Title,
		"expected_outcome": e.ExpectedOutcome, "status": e.Status, "reason": e.Reason,
	})
	clearableReference(fields, current, "carryover_from", e.CarryoverFrom)
	if e.FocusOrder != nil {
		change(fields, current, "focus_order", *e.FocusOrder)
	}
	return fields
}

func validateEntry(ctx context.Context, tx *sql.Tx, item record) error {
	if err := validateTarget(ctx, tx, item); err != nil {
		return err
	}
	if strings.TrimSpace(item["title"].(string)) == "" && item["target_id"] == "" {
		return bad("title or target is required")
	}
	if !oneOf(item["status"].(string), "candidate", "committed", "deferred", "carried_over", "done") {
		return bad("status must be candidate, committed, deferred, carried_over, or done")
	}
	if from := stringValue(item, "carryover_from"); from != "" {
		previous, err := get(ctx, tx, "plan_entries", from)
		if errors.Is(err, sql.ErrNoRows) {
			return bad("carryover_from entry does not exist: " + from)
		}
		if err != nil {
			return err
		}
		if previous["plan_id"] == item["plan_id"] {
			return bad("carryover_from must belong to another plan")
		}
		const chain = `WITH RECURSIVE previous(id,carryover_from) AS (
  SELECT id,carryover_from FROM plan_entries WHERE id=?
  UNION SELECT plan_entries.id,plan_entries.carryover_from FROM plan_entries JOIN previous ON plan_entries.id=previous.carryover_from
) SELECT EXISTS(SELECT 1 FROM previous WHERE id=?)`
		var cycle bool
		if err := tx.QueryRowContext(ctx, chain, from, item["id"]).Scan(&cycle); err != nil {
			return err
		}
		if cycle {
			return bad("carryover_from would create a cycle")
		}
	}
	return nil
}

func entrySummary(item record) string {
	summary := item["title"].(string)
	if strings.TrimSpace(summary) == "" {
		summary = item["target_id"].(string)
	}
	if reason := item["reason"].(string); reason != "" {
		summary += " · " + reason
	}
	return summary
}
