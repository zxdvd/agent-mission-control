// Package execution records durable agent requests, runs and handoffs.
package execution

const Migration = `-- +goose Up
CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    harness TEXT NOT NULL,
    host TEXT NOT NULL,
    cwd TEXT NOT NULL,
    native_id TEXT NOT NULL DEFAULT '',
    profile TEXT NOT NULL,
    store_ref TEXT NOT NULL DEFAULT '',
    paused INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE schedules (
    id TEXT PRIMARY KEY,
    target_kind TEXT NOT NULL DEFAULT '',
    target TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL,
    profile TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    prompt TEXT NOT NULL DEFAULT '',
    skill TEXT NOT NULL DEFAULT '',
    cwd TEXT NOT NULL DEFAULT '',
    timing_kind TEXT NOT NULL,
    timing_spec TEXT NOT NULL,
    timezone TEXT NOT NULL,
    next_due_at TEXT NOT NULL DEFAULT '',
    last_dispatch_at TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX schedules_due_idx ON schedules(state, next_due_at);
CREATE TABLE runs (
    id TEXT PRIMARY KEY,
    target_kind TEXT NOT NULL DEFAULT '',
    target TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL,
    role TEXT NOT NULL,
    profile TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    prompt TEXT NOT NULL DEFAULT '',
    cwd TEXT NOT NULL DEFAULT '',
    urgent INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    execution_ref TEXT NOT NULL DEFAULT '',
    execution_host TEXT NOT NULL DEFAULT '',
    attempt INTEGER NOT NULL DEFAULT 0,
    context_hash TEXT NOT NULL DEFAULT '',
    checkpoint TEXT NOT NULL DEFAULT '',
    handoff_schedule TEXT NOT NULL DEFAULT '',
    handoff_pending TEXT NOT NULL DEFAULT '',
    slot TEXT NOT NULL DEFAULT '',
    needs_review INTEGER NOT NULL DEFAULT 0,
    manual_hold INTEGER NOT NULL DEFAULT 0,
    requested_at TEXT NOT NULL DEFAULT '',
    submitted_at TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    ended_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX runs_context_idx ON runs(context_hash) WHERE context_hash <> '';
CREATE INDEX runs_scope_idx ON runs(scope, status, needs_review);
CREATE INDEX runs_session_idx ON runs(session_id, status);
CREATE TABLE run_contexts (
    hash TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES runs(id),
    attempt INTEGER NOT NULL
);
CREATE TABLE events (
    id TEXT PRIMARY KEY,
    source_key TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL,
    artifact_id TEXT NOT NULL DEFAULT '',
    payload TEXT NOT NULL DEFAULT '{}',
    actionable INTEGER NOT NULL DEFAULT 0,
    retired INTEGER NOT NULL DEFAULT 0,
    observed_at TEXT NOT NULL
);
CREATE INDEX events_artifact_idx ON events(artifact_id, actionable);
CREATE TABLE pending_events (
    id TEXT PRIMARY KEY,
    event_id TEXT NOT NULL REFERENCES events(id),
    target_kind TEXT NOT NULL DEFAULT '',
    target TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'worker',
    profile TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    prompt TEXT NOT NULL DEFAULT '',
    cwd TEXT NOT NULL DEFAULT '',
    urgent INTEGER NOT NULL DEFAULT 0,
    schedule_id TEXT NOT NULL DEFAULT '',
    schedule_revision INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'queued',
    preferred_run TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX pending_scope_idx ON pending_events(scope, state, created_at);
CREATE INDEX pending_schedule_idx ON pending_events(schedule_id, state);
CREATE TABLE run_inputs (
    run_id TEXT NOT NULL REFERENCES runs(id),
    pending_id TEXT NOT NULL REFERENCES pending_events(id),
    PRIMARY KEY(run_id,pending_id)
);
CREATE TABLE execution_bindings (
    artifact_id TEXT PRIMARY KEY,
    target_kind TEXT NOT NULL,
    target TEXT NOT NULL,
    runtime_binding TEXT NOT NULL
);
CREATE TABLE execution_scope_redirects (
    old_scope TEXT PRIMARY KEY,
    scope TEXT NOT NULL
);
CREATE TABLE dispatch_requests (
    request_id TEXT PRIMARY KEY,
    request_json TEXT NOT NULL,
    run_id TEXT NOT NULL REFERENCES runs(id)
);
CREATE TABLE continuations (
    scope TEXT PRIMARY KEY,
    text TEXT NOT NULL,
    run_id TEXT NOT NULL REFERENCES runs(id),
    updated_at TEXT NOT NULL
);
`

// ProjectDispatchMigration persists the project explicitly selected for a Manager dispatch.
const ProjectDispatchMigration = `-- +goose Up
ALTER TABLE runs ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
ALTER TABLE pending_events ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
ALTER TABLE schedules ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
`

// RetiredObservationMigration repairs unprocessed observations already withdrawn by an older server.
const RetiredObservationMigration = `-- +goose Up
UPDATE pending_events
SET state=CASE state WHEN 'claimed' THEN 'revoked' ELSE 'cancelled' END
WHERE state IN ('claimed','queued','parked') AND event_id IN (SELECT id FROM events WHERE retired);
`

// NativeReceiptMigration keeps the thread reported by a strict continuation's harness attempt.
const NativeReceiptMigration = `-- +goose Up
ALTER TABLE run_contexts ADD COLUMN reported_native_id TEXT NOT NULL DEFAULT '';
CREATE INDEX run_contexts_attempt_idx ON run_contexts(run_id,attempt);
`
