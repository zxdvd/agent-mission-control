package platform

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
)

type actorKey struct{}

// WithActor attributes records written by the operation to a known actor.
func WithActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

func Actor(ctx context.Context) string {
	actor, _ := ctx.Value(actorKey{}).(string)
	return actor
}

// Activity records a business change within the transaction that accepted it.
func Activity(ctx context.Context, tx *sql.Tx, kind, objectID, summary string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO activity (kind, object_id, summary, actor, created_at)
		VALUES (?, ?, ?, ?, ?)`, kind, objectID, summary, Actor(ctx), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

type activityEntry struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	ObjectID  string `json:"object_id"`
	Summary   string `json:"summary"`
	Actor     string `json:"actor,omitempty"`
	CreatedAt string `json:"created_at"`
}

func Register(r chi.Router, db *sql.DB) {
	r.Get("/activity", func(w http.ResponseWriter, r *http.Request) { listActivity(w, r, db) })
	r.Get("/overview", func(w http.ResponseWriter, r *http.Request) { Overview(w, r, db) })
	r.Get("/overview/desk", func(w http.ResponseWriter, r *http.Request) { overviewDesk(w, r, db) })
	r.Get("/search", func(w http.ResponseWriter, r *http.Request) { search(w, r, db) })
}

func listActivity(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	query := r.URL.Query()
	limit, err := pageLimit(query.Get("limit"), 50)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_limit", err.Error())
		return
	}
	cursor := query.Get("cursor")
	if cursor == "" {
		cursor = query.Get("after_id")
	}
	var after int64
	if cursor != "" {
		after, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || after < 0 {
			Error(w, http.StatusBadRequest, "invalid_cursor", "activity cursor must be a nonnegative integer")
			return
		}
	}
	objectID := query.Get("object_id")
	if objectID == "" {
		objectID = query.Get("target")
	}
	kind := query.Get("kind")
	actor := query.Get("actor")
	var since time.Time
	if value := query.Get("since"); value != "" {
		if elapsed, parseErr := time.ParseDuration(value); parseErr == nil && elapsed >= 0 {
			since = time.Now().Add(-elapsed)
		} else {
			since, err = time.Parse(time.RFC3339Nano, value)
			if err != nil {
				Error(w, http.StatusBadRequest, "invalid_since", "since must be an RFC3339 timestamp or a positive duration")
				return
			}
		}
	}
	statement := `SELECT id, kind, object_id, summary, actor, created_at FROM activity
		WHERE id > ? AND (? = '' OR object_id = ?) AND (? = '' OR kind = ?) AND (? = '' OR actor = ?)`
	args := []any{after, objectID, objectID, kind, kind, actor, actor}
	if !since.IsZero() {
		statement += " AND julianday(created_at) >= julianday(?)"
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	if cursor == "" {
		statement = "SELECT * FROM (" + statement + " ORDER BY id DESC LIMIT ?) ORDER BY id"
	} else {
		statement += " ORDER BY id LIMIT ?"
	}
	args = append(args, limit)
	rows, err := db.QueryContext(r.Context(), statement, args...)
	if err != nil {
		Error(w, http.StatusInternalServerError, "activity_unavailable", "could not read activity")
		return
	}
	defer rows.Close()
	items, err := readActivityRows(rows)
	if err != nil {
		Error(w, http.StatusInternalServerError, "activity_unavailable", "could not read activity")
		return
	}
	if len(items) > 0 {
		cursor = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	JSON(w, http.StatusOK, page[activityEntry]{Items: items, NextCursor: cursor})
}

func readActivityRows(rows *sql.Rows) ([]activityEntry, error) {
	items := make([]activityEntry, 0)
	for rows.Next() {
		var entry activityEntry
		if err := rows.Scan(&entry.ID, &entry.Kind, &entry.ObjectID, &entry.Summary, &entry.Actor, &entry.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, entry)
	}
	return items, rows.Err()
}
