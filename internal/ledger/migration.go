package ledger

const Migration = `-- +goose Up
CREATE TABLE work_items (
    id TEXT PRIMARY KEY,
    mission_id TEXT NOT NULL DEFAULT '',
    parent_id TEXT REFERENCES work_items(id),
    title TEXT NOT NULL,
    outcome TEXT NOT NULL DEFAULT '',
    acceptance_md TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('backlog','open','paused','done','cancelled')),
    phase TEXT NOT NULL DEFAULT '',
    priority TEXT NOT NULL DEFAULT '',
    context_md TEXT NOT NULL DEFAULT '',
    continuation_md TEXT NOT NULL DEFAULT '',
    runtime_binding TEXT NOT NULL DEFAULT '',
    health TEXT NOT NULL DEFAULT '',
    health_reason TEXT NOT NULL DEFAULT '',
    health_updated_at TEXT NOT NULL DEFAULT '',
    cancel_reason TEXT NOT NULL DEFAULT '',
    revision INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX work_status_idx ON work_items(status, created_at, id);
CREATE INDEX work_mission_idx ON work_items(mission_id, created_at, id);
CREATE TABLE work_dependencies (
    work_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    target TEXT NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(work_id, target)
);
CREATE TABLE artifacts (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    canonical_key TEXT NOT NULL UNIQUE,
    uri TEXT NOT NULL,
    title TEXT NOT NULL,
    management_mode TEXT NOT NULL DEFAULT 'tracked' CHECK(management_mode IN ('tracked','managed')),
    primary_followup_ref TEXT NOT NULL DEFAULT '',
    primary_followup_kind TEXT NOT NULL DEFAULT '',
    runtime_binding TEXT NOT NULL DEFAULT '',
    hidden INTEGER NOT NULL DEFAULT 0,
    revision INTEGER NOT NULL DEFAULT 1,
    snapshot_json TEXT NOT NULL DEFAULT '{}',
    project TEXT NOT NULL DEFAULT '',
    account TEXT NOT NULL DEFAULT '',
    discovery_reasons TEXT NOT NULL DEFAULT '[]',
    observation_supported INTEGER NOT NULL DEFAULT 0,
    observed_at TEXT NOT NULL DEFAULT '',
    checked_at TEXT NOT NULL DEFAULT '',
    observation_started_at TEXT NOT NULL DEFAULT '',
    sync_status TEXT NOT NULL,
    last_error TEXT NOT NULL DEFAULT '',
    external_updated_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX artifacts_observation_idx ON artifacts(observation_supported, hidden, checked_at);
CREATE INDEX artifacts_followup_idx ON artifacts(primary_followup_kind, primary_followup_ref, management_mode);
CREATE TABLE artifact_aliases (
    key TEXT PRIMARY KEY,
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE
);
CREATE TABLE artifact_redirects (
    id TEXT PRIMARY KEY,
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE
);
CREATE TABLE artifact_labels (
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    label TEXT NOT NULL,
    PRIMARY KEY(artifact_id, label)
);
CREATE INDEX artifact_label_idx ON artifact_labels(label, artifact_id);
CREATE TABLE artifact_links (
    work_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    relation TEXT NOT NULL CHECK(relation IN ('produces','related','reference','covers')),
    note TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(work_id, artifact_id, relation)
);
CREATE INDEX artifact_link_idx ON artifact_links(artifact_id, work_id);
CREATE TABLE verifications (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    source_work TEXT NOT NULL DEFAULT '',
    subject_uri TEXT NOT NULL DEFAULT '',
    subject_artifact_id TEXT NOT NULL DEFAULT '',
    subject_revision TEXT NOT NULL DEFAULT '',
    base_revision TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL DEFAULT '',
    reviewer_json TEXT NOT NULL DEFAULT '{}',
    independence TEXT NOT NULL DEFAULT 'unknown',
    verdict TEXT NOT NULL,
    summary TEXT NOT NULL,
    findings_json TEXT NOT NULL DEFAULT '[]',
    evidence_json TEXT NOT NULL DEFAULT '[]',
    evidence_refs_json TEXT NOT NULL DEFAULT '[]',
    details_json TEXT NOT NULL DEFAULT '{}',
    environment TEXT NOT NULL DEFAULT '',
    observed_at TEXT NOT NULL,
    supersedes TEXT REFERENCES verifications(id),
    request_id TEXT UNIQUE,
    fingerprint TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX verification_latest_idx ON verifications(kind, environment, observed_at DESC, created_at DESC);
CREATE INDEX verification_source_work_idx ON verifications(source_work, observed_at DESC);
CREATE TABLE verification_targets (
    verification_id TEXT NOT NULL REFERENCES verifications(id) ON DELETE CASCADE,
    target_kind TEXT NOT NULL CHECK(target_kind IN ('work','artifact')),
    target_id TEXT NOT NULL,
    PRIMARY KEY(verification_id, target_kind, target_id)
);
CREATE INDEX verification_target_idx ON verification_targets(target_kind, target_id, verification_id);
`
