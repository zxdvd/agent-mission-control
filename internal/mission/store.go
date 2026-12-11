package mission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type store struct{ db *sql.DB }

type record map[string]any

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type problem struct {
	status  int
	code    string
	message string
	current record
}

func (p *problem) Error() string { return p.message }

func bad(message string) error {
	return &problem{status: http.StatusBadRequest, code: "invalid_input", message: message}
}

func missing() error {
	return &problem{status: http.StatusNotFound, code: "not_found", message: "Object not found"}
}

func conflict(code, message string, current record) error {
	return &problem{status: http.StatusConflict, code: code, message: message, current: current}
}

func fail(w http.ResponseWriter, err error) {
	var p *problem
	if errors.As(err, &p) {
		if p.current != nil {
			platform.JSON(w, p.status, record{"error": record{"code": p.code, "message": err.Error()}, "current": p.current})
			return
		}
		platform.Error(w, p.status, p.code, err.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		platform.Error(w, http.StatusNotFound, "not_found", "Object not found")
		return
	}
	platform.Error(w, http.StatusInternalServerError, "internal_error", "Could not access mission data")
}

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z") }

func (s store) write(w http.ResponseWriter, r *http.Request, status int, apply func(context.Context, *sql.Tx) (record, error)) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	result, err := apply(ctx, tx)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, err)
		return
	}
	platform.JSON(w, status, result)
}

func (s store) get(table string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result, err := get(r.Context(), s.db, table, chi.URLParam(r, "id"))
		if err != nil {
			fail(w, err)
			return
		}
		platform.JSON(w, http.StatusOK, result)
	}
}

func get(ctx context.Context, q reader, table, id string) (record, error) {
	return readOne(ctx, q, "SELECT * FROM "+table+" WHERE id=?", id)
}

func readOne(ctx context.Context, q reader, statement string, args ...any) (record, error) {
	rows, err := readRecords(ctx, q, statement, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return rows[0], nil
}

func readRecords(ctx context.Context, q reader, statement string, args ...any) ([]record, error) {
	rows, err := q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	result := []record{}
	for rows.Next() {
		values := make([]any, len(cols))
		pointers := make([]any, len(cols))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		item := make(record, len(cols))
		for i, column := range cols {
			if column == "opened_by_run" {
				continue
			}
			if column == "evidence_refs" {
				var refs []string
				if err := json.Unmarshal([]byte(values[i].(string)), &refs); err != nil {
					return nil, err
				}
				item[column] = refs
			} else {
				item[column] = values[i]
			}
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func writeValues(ctx context.Context, tx *sql.Tx, table, id string, fields record) error {
	keys := make([]string, 0, len(fields))
	for name := range fields {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	args := make([]any, 0, len(keys)+1)
	for _, name := range keys {
		value := fields[name]
		if refs, ok := value.([]string); ok {
			data, err := json.Marshal(refs)
			if err != nil {
				return err
			}
			value = string(data)
		}
		args = append(args, value)
	}
	if _, insert := fields["id"]; insert {
		marks := strings.Repeat("?,", len(keys)-1) + "?"
		_, err := tx.ExecContext(ctx, "INSERT INTO "+table+" ("+strings.Join(keys, ",")+") VALUES ("+marks+")", args...)
		return err
	}
	for i, name := range keys {
		keys[i] = name + "=?"
	}
	args = append(args, id)
	_, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+strings.Join(keys, ",")+" WHERE id=?", args...)
	return err
}

func checkRevision(current record, expected int64) error {
	if expected < 1 {
		return bad("expected_revision must be a positive integer")
	}
	if current["revision"] != expected {
		return conflict("revision_conflict", "Object changed. Read its current revision and review the intended change.", current)
	}
	return nil
}

func amend(ctx context.Context, tx *sql.Tx, table, action, summary string, current, fields record) (record, error) {
	if len(fields) == 0 {
		return current, nil
	}
	id := current["id"].(string)
	fields["revision"] = current["revision"].(int64) + 1
	fields["updated_at"] = now()
	if err := writeValues(ctx, tx, table, id, fields); err != nil {
		return nil, err
	}
	if action != "" {
		if err := platform.Activity(ctx, tx, action, id, summary); err != nil {
			return nil, err
		}
	}
	return get(ctx, tx, table, id)
}

func add(ctx context.Context, tx *sql.Tx, table, action, summary string, fields record) (record, error) {
	id := fields["id"].(string)
	fields["created_at"] = now()
	if table != "updates" {
		fields["updated_at"] = fields["created_at"]
		fields["revision"] = 1
	}
	if err := writeValues(ctx, tx, table, id, fields); err != nil {
		return nil, err
	}
	if action != "" {
		if err := platform.Activity(ctx, tx, action, id, summary); err != nil {
			return nil, err
		}
	}
	return get(ctx, tx, table, id)
}

func change(fields, current record, name string, value any) {
	if value != current[name] {
		fields[name] = value
	}
}

func stringsChanged(current record, edits map[string]*string) record {
	fields := record{}
	for name, value := range edits {
		if value != nil {
			change(fields, current, name, *value)
		}
	}
	return fields
}

func stringValue(record record, key string) string {
	value, _ := record[key].(string)
	return value
}

func clearableReference(fields, current record, key string, edit *string) {
	if edit != nil {
		change(fields, current, key, optional(*edit))
	}
}

func optional(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func merged(current, fields record) record {
	result := make(record, len(current))
	for name, value := range current {
		result[name] = value
	}
	for name, value := range fields {
		result[name] = value
	}
	return result
}

func oneOf(value string, choices ...string) bool {
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}

var targets = map[string]string{
	"artifact": "artifacts", "attention": "attentions", "mission": "missions", "plan": "plans",
	"plan_entry": "plan_entries", "run": "runs", "schedule": "schedules", "update": "updates",
	"verification": "verifications", "work": "work_items", "event": "events",
}

func validateTarget(ctx context.Context, tx *sql.Tx, item record) error {
	kind, id := stringValue(item, "target_type"), stringValue(item, "target_id")
	if kind == "" && id == "" {
		return nil
	}
	table, known := targets[kind]
	if !known || id == "" {
		return bad("target_type and target_id must identify a supported object")
	}
	if kind == "artifact" {
		var err error
		id, err = canonicalArtifact(ctx, tx, id)
		if err != nil {
			return err
		}
		item["target_id"] = id
	}
	return reference(ctx, tx, table, id, "target")
}

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func canonicalArtifact(ctx context.Context, q rowQueryer, id string) (string, error) {
	var canonical string
	err := q.QueryRowContext(ctx, "SELECT artifact_id FROM artifact_redirects WHERE id=?", id).Scan(&canonical)
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	return canonical, err
}

func keepCanonicalTarget(fields, current, item record) {
	if item["target_id"] == current["target_id"] {
		delete(fields, "target_id")
	} else {
		fields["target_id"] = item["target_id"]
	}
}

// RepointArtifact moves references to an absorbed artifact within its merge
// transaction. Existing evidence IDs remain valid through the artifact redirect.
func RepointArtifact(ctx context.Context, tx *sql.Tx, from, to string) error {
	stamp := now()
	for _, table := range []string{"plan_entries", "attentions"} {
		_, err := tx.ExecContext(ctx, "UPDATE "+table+` SET target_id=?, revision=revision+1, updated_at=?
			WHERE target_type='artifact' AND target_id=?`, to, stamp, from)
		if err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE updates SET target_id=? WHERE target_type='artifact' AND target_id=?", to, from)
	return err
}

func reference(ctx context.Context, tx *sql.Tx, table, id, label string) error {
	var found string
	err := tx.QueryRowContext(ctx, "SELECT id FROM "+table+" WHERE id=?", id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return bad(label + " does not exist: " + id)
	}
	return err
}

func pageSize(r *http.Request) (int, error) {
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			return 0, bad("limit must be between 1 and 200")
		}
		return limit, nil
	}
	return 30, nil
}

func (s store) list(w http.ResponseWriter, r *http.Request, table string, filters, search []string, fixed string, args ...any) {
	ctx := r.Context()
	q := r.URL.Query()
	limit, err := pageSize(r)
	if err != nil {
		fail(w, err)
		return
	}
	where := []string{"1=1"}
	if fixed != "" {
		where = append(where, fixed)
	}
	for _, field := range filters {
		if value := q.Get(field); value != "" {
			if field == "target_id" && (q.Get("target_type") == "artifact" || (q.Get("target_type") == "" && strings.HasPrefix(value, "A_"))) {
				value, err = canonicalArtifact(ctx, s.db, value)
				if err != nil {
					fail(w, err)
					return
				}
			}
			where = append(where, field+"=?")
			args = append(args, value)
		}
	}
	if value := strings.TrimSpace(q.Get("q")); value != "" && len(search) > 0 {
		where = append(where, "instr(lower("+strings.Join(search, "||' '||")+"),lower(?))>0")
		args = append(args, value)
	}
	after := q.Get("after")
	if after == "" {
		after = q.Get("cursor")
	}
	if after != "" {
		var timestamp string
		err := s.db.QueryRowContext(ctx, "SELECT created_at FROM "+table+" WHERE id=?", after).Scan(&timestamp)
		if errors.Is(err, sql.ErrNoRows) {
			err = bad("Unknown cursor")
		}
		if err != nil {
			fail(w, err)
			return
		}
		where = append(where, "(created_at,id)<(?,?)")
		args = append(args, timestamp, after)
	}
	args = append(args, limit+1)
	columns := "*"
	if table == "missions" {
		if q.Get("view") == "summary" {
			columns = "id,title,kind,default_cwd"
		}
		if q.Get("include_work_counts") == "true" {
			columns += `, (SELECT COUNT(*) FROM work_items w WHERE w.mission_id=missions.id AND w.status='open') AS open_work_count,
				(SELECT COUNT(*) FROM work_items w WHERE w.mission_id=missions.id AND w.status='done') AS done_work_count`
		}
	}
	statement := fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY created_at DESC,id DESC LIMIT ?", columns, table, strings.Join(where, " AND "))
	items, err := readRecords(ctx, s.db, statement, args...)
	if err != nil {
		fail(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, page(items, limit))
}

func page(items []record, limit int) record {
	result := record{"items": items}
	if len(items) > limit {
		result["items"] = items[:limit]
		result["next_cursor"] = items[limit-1]["id"]
	}
	return result
}
