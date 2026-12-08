package mission

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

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

func projectExists(ctx context.Context, tx *sql.Tx, id string) error {
	var project string
	return tx.QueryRowContext(ctx, "SELECT id FROM missions WHERE id=? AND kind='project'", id).Scan(&project)
}

func (s store) listWorkGroups(w http.ResponseWriter, r *http.Request) {
	ctx, project := r.Context(), chi.URLParam(r, "id")
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	if err := projectExists(ctx, tx, project); err != nil {
		fail(w, err)
		return
	}
	layout, err := ReadProjectWorkGroups(ctx, tx, project, -1)
	if err != nil {
		fail(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, layout)
}

// ReadProjectWorkGroups returns the current layout of one project. The chat
// uses a bounded sample; the project drawer requests the complete layout.
func ReadProjectWorkGroups(ctx context.Context, q reader, project string, limit int) (map[string]any, error) {
	groups, err := readRecords(ctx, q, `SELECT id,title,plan_json,plan_revision,coalesce(parent_id,'') AS parent_id
        FROM project_work_groups WHERE project_id=? ORDER BY title COLLATE NOCASE,id LIMIT ?`, project, limit)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g["plan_revision"].(int64) > 0 {
			plan, err := unpackPlan(ctx, q, g)
			if err != nil {
				return nil, err
			}
			plan["revision"] = g["plan_revision"]
			g["plan"] = plan
		}
		delete(g, "plan_json")
		delete(g, "plan_revision")
	}
	work, err := readRecords(ctx, q, `SELECT w.id,w.title,w.status,w.phase,coalesce(m.group_id,'') AS group_id
        FROM work_items w LEFT JOIN work_group_memberships m ON m.work_id=w.id
        WHERE w.mission_id=? ORDER BY w.created_at DESC,w.id DESC LIMIT ?`, project, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"project_id": project, "groups": groups, "work": work}, nil
}

func (s store) createWorkGroup(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title  string `json:"title"`
		Parent string `json:"parent_id"`
	}
	if !platform.Decode(w, r, &input) {
		return
	}
	title, project := strings.TrimSpace(input.Title), chi.URLParam(r, "id")
	s.write(w, r, http.StatusCreated, func(ctx context.Context, tx *sql.Tx) (record, error) {
		if title == "" || len([]rune(title)) > 120 || strings.ContainsAny(title, "\r\n\x00") {
			return nil, bad("分类名称需为 1 至 120 个字符")
		}
		if err := projectExists(ctx, tx, project); err != nil {
			return nil, err
		}
		if input.Parent != "" {
			var root bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM project_work_groups WHERE id=? AND project_id=? AND parent_id IS NULL)", input.Parent, project).Scan(&root); err != nil {
				return nil, err
			}
			if !root {
				return nil, bad("小类只能建在本项目已有的大类下")
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO project_work_groups(id,project_id,parent_id,title)
			VALUES(?,?,nullif(?,''),?) ON CONFLICT DO NOTHING`, platform.ID("G"), project, input.Parent, title)
		if err != nil {
			return nil, err
		}
		return readOne(ctx, tx, `SELECT id,project_id,title,coalesce(parent_id,'') AS parent_id FROM project_work_groups
			WHERE project_id=? AND coalesce(parent_id,'')=? AND title=? COLLATE NOCASE`, project, input.Parent, title)
	})
}

type groupDestination struct {
	GroupID *string  `json:"group_id"`
	Path    []string `json:"path"`
}

// An explicit empty path means direct project membership. A single name can
// identify either level, but it must be unique inside this project.
func (d groupDestination) resolve(ctx context.Context, tx *sql.Tx, project string) (record, error) {
	if (d.GroupID == nil) == (d.Path == nil) {
		return nil, bad("请提供分类 ID 或分类路径；移回项目请使用空路径")
	}
	if d.Path != nil && len(d.Path) == 0 {
		return record{"group_id": "", "group_path": []string{}}, nil
	}
	query := `SELECT g.id,g.title,coalesce(p.title,'') AS parent FROM project_work_groups g
		LEFT JOIN project_work_groups p ON p.id=g.parent_id WHERE g.project_id=?`
	args := []any{project}
	switch {
	case d.GroupID != nil:
		query += " AND g.id=?"
		args = append(args, *d.GroupID)
	case len(d.Path) == 1 || len(d.Path) == 2:
		query += " AND g.title=? COLLATE NOCASE"
		args = append(args, strings.TrimSpace(d.Path[len(d.Path)-1]))
		if len(d.Path) == 2 {
			query += " AND p.title=? COLLATE NOCASE"
			args = append(args, strings.TrimSpace(d.Path[0]))
		}
	default:
		return nil, bad("分类路径最多两级")
	}
	rows, err := readRecords(ctx, tx, query+" ORDER BY parent,g.title", args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, bad("本项目找不到指定分类，请选择已有分类")
	}
	var labels []string
	for _, row := range rows {
		path := []string{stringValue(row, "title")}
		if parent := stringValue(row, "parent"); parent != "" {
			path = append([]string{parent}, path...)
		}
		if len(rows) == 1 {
			return record{"group_id": row["id"], "group_path": path}, nil
		}
		labels = append(labels, strings.Join(path, " → "))
	}
	return nil, conflict("ambiguous_group", fmt.Sprintf("分类同名，请指定完整路径或分类 ID（%s）", strings.Join(labels, "、")), nil)
}

func (s store) moveWorkGroup(w http.ResponseWriter, r *http.Request) {
	var input struct {
		groupDestination
		ProjectID     string  `json:"project_id"`
		ExpectedGroup *string `json:"expected_group_id"`
	}
	if !platform.Decode(w, r, &input) {
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		id := chi.URLParam(r, "id")
		var project, title, current string
		err := tx.QueryRowContext(ctx, `SELECT w.mission_id,w.title,coalesce(m.group_id,'') FROM work_items w
			JOIN missions p ON p.id=w.mission_id AND p.kind='project'
			LEFT JOIN work_group_memberships m ON m.work_id=w.id WHERE w.id=?`, id).Scan(&project, &title, &current)
		if err != nil {
			return nil, err
		}
		if input.ProjectID != "" && project != input.ProjectID {
			return nil, conflict("project_changed", "工作不属于指定项目，请核对原卡", nil)
		}
		dest, err := input.resolve(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		next := stringValue(dest, "group_id")
		if current != next {
			if input.ExpectedGroup != nil && *input.ExpectedGroup != current {
				return nil, conflict("group_changed", "归属已变化，请刷新后再移动", nil)
			}
			if next == "" {
				_, err = tx.ExecContext(ctx, "DELETE FROM work_group_memberships WHERE work_id=?", id)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO work_group_memberships(work_id,group_id) VALUES(?,?)
					ON CONFLICT(work_id) DO UPDATE SET group_id=excluded.group_id`, id, next)
			}
			if err != nil {
				return nil, err
			}
		}
		dest["id"], dest["title"], dest["project_id"] = id, title, project
		return dest, nil
	})
}
