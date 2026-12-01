package execution

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// ConcurrencyMigration stores operator-selected worker slot limits.
const ConcurrencyMigration = `-- +goose Up
CREATE TABLE runtime_concurrency (
  singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
  work_slots INTEGER NOT NULL CHECK(work_slots BETWEEN 1 AND 100),
  urgent_slots INTEGER NOT NULL CHECK(urgent_slots BETWEEN 0 AND 50),
  revision INTEGER NOT NULL CHECK(revision > 0)
);
`

type concurrencyLimits struct {
	Work     int    `json:"work"`
	Urgent   int    `json:"urgent"`
	Manager  int    `json:"manager"`
	Revision int    `json:"revision"`
	Source   string `json:"source"`
}

func currentConcurrency(ctx context.Context, q queryer, cfg runtimeConfig) (concurrencyLimits, error) {
	limits := concurrencyLimits{Work: cfg.workSlots, Urgent: cfg.urgentSlots, Manager: cfg.managerSlots, Source: "environment"}
	if cfg.disabled {
		limits.Source = "disabled"
		return limits, nil
	}
	var work, urgent, revision int
	err := q.QueryRowContext(ctx, `SELECT work_slots, urgent_slots, revision FROM runtime_concurrency WHERE singleton=1`).Scan(&work, &urgent, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return limits, nil
	}
	if err != nil {
		return limits, err
	}
	limits.Work, limits.Urgent, limits.Revision, limits.Source = work, urgent, revision, "database"
	return limits, nil
}

type concurrencyChange struct {
	Work     *int `json:"work"`
	Urgent   *int `json:"urgent"`
	Revision *int `json:"revision"`
}

type concurrencyConflict struct{ current concurrencyLimits }

func (e concurrencyConflict) Error() string {
	return "concurrency settings changed; reload before editing"
}

func writeConcurrency(ctx context.Context, db *sql.DB, cfg runtimeConfig, change concurrencyChange) (concurrencyLimits, error) {
	if cfg.disabled {
		return concurrencyLimits{}, reject(http.StatusConflict, "runtime_disabled", "concurrency settings are held while automatic runtime is disabled")
	}
	if change.Work == nil || *change.Work < 1 || *change.Work > 100 {
		return concurrencyLimits{}, invalid("work must be between 1 and 100")
	}
	if change.Urgent == nil || *change.Urgent < 0 || *change.Urgent > 50 {
		return concurrencyLimits{}, invalid("urgent must be between 0 and 50")
	}
	if change.Revision == nil || *change.Revision < 0 {
		return concurrencyLimits{}, invalid("revision must be a nonnegative integer")
	}
	return record(ctx, db, func(tx *sql.Tx) (concurrencyLimits, error) {
		current, err := currentConcurrency(ctx, tx, cfg)
		if err != nil {
			return concurrencyLimits{}, err
		}
		if *change.Revision != current.Revision {
			return concurrencyLimits{}, concurrencyConflict{current: current}
		}
		if current.Source == "database" && *change.Work == current.Work && *change.Urgent == current.Urgent {
			return current, nil
		}
		current.Work, current.Urgent = *change.Work, *change.Urgent
		current.Revision++
		current.Source = "database"
		_, err = tx.ExecContext(ctx, `INSERT INTO runtime_concurrency(singleton, work_slots, urgent_slots, revision) VALUES(1, ?, ?, ?)
		  ON CONFLICT(singleton) DO UPDATE SET work_slots=excluded.work_slots, urgent_slots=excluded.urgent_slots, revision=excluded.revision`,
			current.Work, current.Urgent, current.Revision)
		return current, err
	})
}

func registerConcurrency(r chi.Router, db *sql.DB) {
	r.Get("/runtime/concurrency", func(w http.ResponseWriter, r *http.Request) {
		data, err := currentConcurrency(r.Context(), db, loadRuntime())
		reply(w, http.StatusOK, data, err)
	})
	r.Patch("/runtime/concurrency", func(w http.ResponseWriter, r *http.Request) {
		var change concurrencyChange
		if !platform.Decode(w, r, &change) {
			return
		}
		data, err := writeConcurrency(r.Context(), db, loadRuntime(), change)
		var stale concurrencyConflict
		if errors.As(err, &stale) {
			platform.JSON(w, http.StatusConflict, map[string]any{
				"error":   map[string]string{"code": "revision_conflict", "message": stale.Error()},
				"current": stale.current,
			})
			return
		}
		reply(w, http.StatusOK, data, err)
	})
}
