// Package mission records rolling plans, significant updates, and questions
// that require the user's attention.
package mission

import (
	"database/sql"
	"net/http"

	"github.com/go-chi/chi/v5"
)

// Migration installs the mission and exception-management data model.
const Migration = `-- +goose Up
CREATE TABLE missions (
  id TEXT PRIMARY KEY,
  parent_id TEXT REFERENCES missions(id),
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  objective TEXT NOT NULL,
  success_criteria TEXT NOT NULL,
  context_md TEXT NOT NULL,
  status TEXT NOT NULL,
  value TEXT NOT NULL,
  priority INTEGER NOT NULL,
  target_date TEXT NOT NULL,
  health TEXT NOT NULL,
  revision INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX missions_status_created ON missions(status, created_at DESC, id DESC);
CREATE INDEX missions_parent ON missions(parent_id);
CREATE TABLE plans (
  id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  scope TEXT NOT NULL,
  period_start TEXT NOT NULL,
  period_end TEXT NOT NULL,
  summary_md TEXT NOT NULL,
  expected_outcomes TEXT NOT NULL,
  status TEXT NOT NULL,
  reason TEXT NOT NULL,
  revision INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX plans_status_period ON plans(status, period_start, period_end);
CREATE TABLE plan_entries (
  id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL REFERENCES plans(id),
  target_type TEXT NOT NULL,
  target_id TEXT NOT NULL,
  title TEXT NOT NULL,
  expected_outcome TEXT NOT NULL,
  status TEXT NOT NULL,
  focus_order INTEGER NOT NULL,
  carryover_from TEXT REFERENCES plan_entries(id),
  reason TEXT NOT NULL,
  revision INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX plan_entries_focus ON plan_entries(plan_id, focus_order, created_at, id);
CREATE TABLE attentions (
  id TEXT PRIMARY KEY,
  target_type TEXT NOT NULL,
  target_id TEXT NOT NULL,
  question TEXT NOT NULL,
  context TEXT NOT NULL,
  recommendation TEXT NOT NULL,
  impact TEXT NOT NULL,
  state TEXT NOT NULL,
  answer TEXT NOT NULL,
  reason TEXT NOT NULL,
  evidence_refs TEXT NOT NULL,
  actor TEXT NOT NULL,
  revision INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  resolved_at TEXT
);
CREATE INDEX attentions_state_created ON attentions(state, created_at DESC, id DESC);
CREATE INDEX attentions_target ON attentions(target_type, target_id);
CREATE TABLE updates (
  id TEXT PRIMARY KEY,
  target_type TEXT NOT NULL,
  target_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  summary TEXT NOT NULL,
  evidence_refs TEXT NOT NULL,
  actor TEXT NOT NULL,
  run_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX updates_kind_created ON updates(kind, created_at DESC, id DESC);
CREATE INDEX updates_target ON updates(target_type, target_id);
CREATE TABLE decision_receipts (
  request_id TEXT PRIMARY KEY,
  fingerprint TEXT NOT NULL,
  response TEXT NOT NULL
);
`

// ProjectDefaultCWDMigration adds an optional execution-host directory to projects.
const ProjectDefaultCWDMigration = `-- +goose Up
ALTER TABLE missions ADD COLUMN default_cwd TEXT NOT NULL DEFAULT ''
  CHECK (kind = 'project' OR default_cwd = '');
`

// Register mounts the shared CLI and Web HTTP endpoints on r.
func Register(r chi.Router, db *sql.DB) {
	s := store{db: db}
	r.Get("/missions", s.listMissions)
	r.Post("/missions", s.createMission)
	r.Get("/missions/{id}", s.getMission)
	r.Patch("/missions/{id}", s.patchMission)
	r.Get("/missions/{id}/work-groups", s.listWorkGroups)
	r.Post("/missions/{id}/work-groups", s.createWorkGroup)
	r.Get("/missions/{id}/work-groups/{groupID}/plan", s.groupPlan)
	r.Put("/missions/{id}/work-groups/{groupID}/plan", s.groupPlan)
	r.Patch("/work/{id}/group", s.moveWorkGroup)
	r.Get("/plans", s.listPlans)
	r.Post("/plans", s.createPlan)
	r.Get("/plans/{id}", s.getPlan)
	r.Patch("/plans/{id}", s.patchPlan)
	r.Get("/plans/{id}/entries", s.listPlanEntries)
	r.Post("/plans/{id}/entries", s.createPlanEntry)
	r.Get("/plans/{id}/entries/{entryID}", s.getPlanEntry)
	r.Patch("/plans/{id}/entries/{entryID}", s.patchPlanEntry)
	r.Get("/attentions", s.listAttentions)
	r.Post("/attentions", s.createAttention)
	r.Get("/attentions/{id}", s.get("attentions"))
	r.Patch("/attentions/{id}", s.patchAttention)
	r.Get("/updates", s.listUpdates)
	r.Post("/updates", s.createUpdate)
	r.Get("/updates/{id}", s.get("updates"))
	r.Get("/highlights", func(w http.ResponseWriter, r *http.Request) { s.queryUpdates(w, r, "highlight") })
	r.Post("/decisions/batch", s.recordDecisions)
}
