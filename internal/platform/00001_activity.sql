-- +goose Up
CREATE TABLE activity (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL,
    object_id TEXT NOT NULL,
    summary TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX activity_by_object ON activity(object_id, id);
CREATE INDEX activity_by_actor ON activity(actor, id);
CREATE INDEX activity_by_time ON activity(created_at, id);
CREATE TABLE pmc_maintenance (
    marker TEXT PRIMARY KEY
);
