package mission

// ProjectWorkGroupsMigration adds optional organization without editing any existing Work.
const ProjectWorkGroupsMigration = `-- +goose Up
CREATE TABLE project_work_groups (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES missions(id),
  parent_id TEXT REFERENCES project_work_groups(id), title TEXT NOT NULL
);
CREATE UNIQUE INDEX project_work_group_siblings ON project_work_groups(project_id,coalesce(parent_id,''),title COLLATE NOCASE);
CREATE TABLE work_group_memberships (
  work_id TEXT PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
  group_id TEXT NOT NULL REFERENCES project_work_groups(id)
);
-- +goose StatementBegin
CREATE TRIGGER clear_work_group_on_project_change AFTER UPDATE OF mission_id ON work_items
WHEN NEW.mission_id<>OLD.mission_id
BEGIN
  DELETE FROM work_group_memberships WHERE work_id=NEW.id;
END;
-- +goose StatementEnd
`
