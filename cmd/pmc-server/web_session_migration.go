package main

const webSessionMigration = `-- +goose Up
CREATE TABLE web_sessions (
    session_hash BLOB NOT NULL PRIMARY KEY,
    proof_hash BLOB NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX web_sessions_expires_at ON web_sessions(expires_at);

-- Clear browser grants on the snapshot when the backup publisher stamps it.
-- BEFORE INSERT also covers a repeated backup with an existing restore marker.
-- +goose StatementBegin
CREATE TRIGGER clear_backup_web_sessions BEFORE INSERT ON pmc_maintenance
WHEN NEW.marker = 'restored_backup'
BEGIN
    DELETE FROM web_sessions;
END;
-- +goose StatementEnd
`
