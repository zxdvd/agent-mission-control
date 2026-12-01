package ledger

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type service struct {
	db          *sql.DB
	scmCoverage func(context.Context, string) (string, error)
}

type Option func(*service)

// WithSCMCoverage reports sync health inside the selected configured discovery scope.
func WithSCMCoverage(coverage func(context.Context, string) (string, error)) Option {
	return func(s *service) { s.scmCoverage = coverage }
}

func Register(r chi.Router, db *sql.DB, options ...Option) {
	s := service{db: db}
	for _, option := range options {
		option(&s)
	}
	r.Get("/work", s.listWork)
	r.Post("/work", s.createWork)
	r.Get("/work/{id}", s.workDetail)
	r.Patch("/work/{id}", s.updateWork)
	r.Post("/work/bulk", s.bulkWork)
	r.Post("/work/{id}/artifacts/{artifactID}", s.linkArtifact)
	r.Delete("/work/{id}/artifacts/{artifactID}", s.unlinkArtifact)
	r.Post("/work/{id}/dependencies", s.addDependency)
	r.Delete("/work/{id}/dependencies", s.removeDependency)
	r.Get("/artifacts", s.listArtifacts)
	r.Get("/delivery", s.listArtifacts)
	r.Get("/delivery/summary", s.deliverySummary)
	r.Get("/navigation/counts", s.navigationCounts)
	r.Post("/artifacts", s.addArtifact)
	r.Get("/artifacts/{id}", s.artifactDetail)
	r.Patch("/artifacts/{id}", s.updateArtifact)
	r.Post("/artifacts/bulk", s.bulkArtifacts)
	r.Get("/verifications", s.listVerifications)
	r.Post("/verifications", s.createVerification)
	r.Get("/verifications/{id}", s.verificationDetail)
	r.Post("/verifications/bulk", s.bulkVerifications)
	r.Post("/verifications/{id}/targets/{targetID}", s.linkVerification)
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type rowScanner interface{ Scan(...any) error }

type problem struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Current any    `json:"current,omitempty"`
}

func (p *problem) Error() string { return p.Message }

func invalid(message string) *problem {
	return &problem{Status: http.StatusBadRequest, Code: "invalid_input", Message: message}
}

func missing(message string) *problem {
	return &problem{Status: http.StatusNotFound, Code: "not_found", Message: message}
}

func conflict(message string) *problem {
	return &problem{Status: http.StatusConflict, Code: "conflict", Message: message}
}

func asProblem(err error) *problem {
	var result *problem
	if errors.As(err, &result) {
		return result
	}
	if errors.Is(err, sql.ErrNoRows) {
		return missing("record not found")
	}
	return &problem{Status: http.StatusInternalServerError, Code: "internal_error", Message: "could not access the ledger"}
}

func respond(w http.ResponseWriter, status int, value any, err error) {
	if err == nil {
		platform.JSON(w, status, value)
		return
	}
	p := asProblem(err)
	platform.JSON(w, p.Status, map[string]*problem{"error": p})
}

func now() string { return timestamp(time.Now()) }

func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func changedAfter(candidate, previous string) bool {
	if previous == "" {
		return candidate != ""
	}
	first, firstErr := time.Parse(time.RFC3339Nano, candidate)
	second, secondErr := time.Parse(time.RFC3339Nano, previous)
	if firstErr == nil && secondErr == nil {
		return first.After(second)
	}
	return candidate > previous
}

func write[T any](ctx context.Context, db *sql.DB, apply func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	value, err := apply(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}

func findID(ctx context.Context, db queryer, table, id string) (string, error) {
	if id == "" {
		return "", missing("record not found")
	}
	var exact string
	err := db.QueryRowContext(ctx, "SELECT id FROM "+table+" WHERE id=?", id).Scan(&exact)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return exact, err
	}
	if len(id) < 5 {
		return "", missing("record not found")
	}
	rows, err := db.QueryContext(ctx, "SELECT id FROM "+table+" WHERE substr(id,1,length(?))=? LIMIT 2", id, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", missing("record not found")
	}
	if err := rows.Scan(&exact); err != nil {
		return "", err
	}
	if rows.Next() {
		return "", conflict("ID prefix matches multiple records")
	}
	return exact, rows.Err()
}

type list[T any] struct {
	Items      []T               `json:"items"`
	NextCursor string            `json:"next_cursor"`
	Coverage   *deliveryCoverage `json:"coverage,omitempty"`
}

type paging struct {
	limit int
	time  string
	id    string
}

func page(r *http.Request) (paging, error) {
	p := paging{limit: 25}
	q := r.URL.Query()
	if value := q.Get("limit"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 100 {
			return p, invalid("limit must be between 1 and 100")
		}
		p.limit = n
	}
	if value := q.Get("cursor"); value != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(value)
		parts := strings.Split(string(decoded), "\x00")
		if err != nil || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return p, invalid("invalid cursor")
		}
		p.time, p.id = parts[0], parts[1]
	}
	return p, nil
}

func cursor(at, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at + "\x00" + id))
}

func paginate[T any](items []T, p paging, key func(T) (string, string)) list[T] {
	if len(items) <= p.limit {
		return list[T]{Items: items}
	}
	at, id := key(items[p.limit-1])
	return list[T]{Items: items[:p.limit], NextCursor: cursor(at, id)}
}

type bulkResult struct {
	Index int      `json:"index"`
	OK    bool     `json:"ok"`
	Data  any      `json:"data,omitempty"`
	Error *problem `json:"error,omitempty"`
}

func bulk(w http.ResponseWriter, r *http.Request, apply func(json.RawMessage) (any, error)) {
	var raw json.RawMessage
	if !platform.Decode(w, r, &raw) {
		return
	}
	var items []json.RawMessage
	if len(raw) > 0 && raw[0] == '{' {
		var wrapped struct{ Items []json.RawMessage }
		if err := strictJSON(raw, &wrapped); err != nil {
			respond(w, 0, nil, err)
			return
		}
		items = wrapped.Items
	} else if err := strictJSON(raw, &items); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if len(items) == 0 || len(items) > 100 {
		respond(w, 0, nil, invalid("batch must contain between 1 and 100 items"))
		return
	}
	result := make([]bulkResult, 0, len(items))
	for i, item := range items {
		data, err := apply(item)
		entry := bulkResult{Index: i, OK: err == nil}
		if err == nil {
			entry.Data = data
		} else {
			entry.Error = asProblem(err)
		}
		result = append(result, entry)
	}
	platform.JSON(w, http.StatusOK, map[string]any{"items": result})
}

func strictJSON(raw json.RawMessage, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return invalid(fmt.Sprintf("invalid JSON: %v", err))
	}
	return nil
}

func isOneOf(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func staleRevision(id string, revision int) *problem {
	p := conflict("business revision changed; read the latest record before retrying")
	p.Current = struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}{id, revision}
	return p
}
