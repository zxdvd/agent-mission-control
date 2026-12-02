package observer

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// SourceStatus describes cached Discovery health without exposing credentials.
type SourceStatus struct {
	Transport        string `json:"transport,omitempty"`
	Provider         string `json:"provider"`
	Instance         string `json:"instance,omitempty"`
	Configured       bool   `json:"configured"`
	DiscoveryEnabled bool   `json:"discovery_enabled"`
	Status           string `json:"status"`
	RefreshQueued    bool   `json:"refresh_queued"`
	Cursor           string `json:"cursor,omitempty"`
	CheckedAt        string `json:"checked_at,omitempty"`
	LastSuccessAt    string `json:"last_success_at,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	NextAttemptAt    string `json:"next_attempt_at,omitempty"`
}

func Status(ctx context.Context, db *sql.DB) ([]SourceStatus, error) {
	return loadService(db).status(ctx)
}

// Coverage reports whether the configured discovery sources have recently run a
// complete successful scan. An empty provider selects all configured sources.
func Coverage(ctx context.Context, db *sql.DB, provider string) (string, error) {
	s := loadService(db)
	statuses, err := s.status(ctx)
	if err != nil {
		return "", err
	}
	now := time.Now()
	grace := max(time.Second, min(30*time.Second, s.settings.discoveryInterval/10))
	var configured, initial, confirmed int
	for _, status := range statuses {
		if provider != "" && status.Provider != provider {
			continue
		}
		if status.Status == "misconfigured" || status.Status == "error" {
			return "error", nil
		}
		if !status.Configured {
			continue
		}
		configured++
		if !status.DiscoveryEnabled {
			continue
		}
		if status.LastSuccessAt == "" {
			initial++
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, status.LastSuccessAt)
		if err == nil && !at.After(now.Add(grace)) && now.Before(at.Add(s.settings.discoveryInterval+grace)) {
			confirmed++
		}
	}
	switch {
	case configured == 0:
		return "unconfigured", nil
	case configured == confirmed:
		return "confirmed", nil
	case configured == initial:
		return "initial", nil
	default:
		return "partial", nil
	}
}

func (s service) status(ctx context.Context) ([]SourceStatus, error) {
	statuses := make([]SourceStatus, 0, len(s.sources))
	for _, src := range s.sources {
		status := SourceStatus{Provider: src.provider, Transport: src.transport, Status: "not_configured"}
		if src.configError != "" {
			status.Status = "misconfigured"
			status.LastError = src.configError
		}
		if src.adapter != nil {
			status.Instance = src.adapter.instance()
			status.Configured = true
			status.DiscoveryEnabled = src.discoveryEnabled
			status.Status = "pending_initial_sync"
			state, err := s.discoveryState(ctx, src)
			if err != nil {
				return nil, err
			}
			status.Cursor = state.cursor
			status.CheckedAt = state.checkedAt
			status.LastSuccessAt = state.lastSuccessAt
			status.LastError = state.lastError
			status.NextAttemptAt = state.nextAttemptAt
			status.RefreshQueued = state.queuedAt != ""
			switch {
			case state.lastError != "":
				status.Status = "error"
			case status.RefreshQueued:
				status.Status = "queued"
			case state.lastSuccessAt != "":
				status.Status = "synced"
			case !src.discoveryEnabled:
				status.Status = "disabled"
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func Register(r chi.Router, db *sql.DB) {
	s := loadService(db)
	r.Get("/discovery", s.discoveryStatus)
	r.Post("/discovery/refresh", s.refreshDiscovery)
	r.Post("/artifacts/{id}/refresh", s.refreshArtifact)
}

func (s service) discoveryStatus(w http.ResponseWriter, r *http.Request) {
	statuses, err := s.status(r.Context())
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "internal_error", "could not read discovery status")
		return
	}
	platform.JSON(w, http.StatusOK, map[string]any{"items": statuses})
}

func (s service) refreshDiscovery(w http.ResponseWriter, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	if provider != "" && provider != "gitlab" && provider != "gerrit" {
		platform.Error(w, http.StatusBadRequest, "invalid_input", "provider must be gitlab or gerrit")
		return
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "internal_error", "could not queue discovery")
		return
	}
	defer tx.Rollback()
	var providers []string
	at := timestamp(time.Now())
	for _, src := range s.sources {
		if src.adapter == nil || src.adapter.user == "" || provider != "" && src.provider != provider {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO observer_discovery (source_key, queued_at) VALUES (?, ?)
			ON CONFLICT(source_key) DO UPDATE SET queued_at = excluded.queued_at, next_attempt_at = ''`,
			src.key(), at,
		); err != nil {
			platform.Error(w, http.StatusInternalServerError, "internal_error", "could not queue discovery")
			return
		}
		providers = append(providers, src.provider)
	}
	if len(providers) == 0 {
		platform.Error(w, http.StatusConflict, "source_unconfigured", "no matching discovery source has a configured instance and account")
		return
	}
	if err := tx.Commit(); err != nil {
		platform.Error(w, http.StatusInternalServerError, "internal_error", "could not queue discovery")
		return
	}
	platform.JSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "providers": providers, "accepted_at": at})
}

func (s service) refreshArtifact(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	record, err := ledger.GetArtifact(ctx, s.db, chi.URLParam(r, "id"))
	if errors.Is(err, sql.ErrNoRows) {
		platform.Error(w, http.StatusNotFound, "not_found", "artifact not found")
		return
	}
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "internal_error", "could not read artifact")
		return
	}
	if !record.ObservationSupported {
		platform.Error(w, http.StatusConflict, "observation_unsupported", "this artifact type does not support SCM observation")
		return
	}
	if record.Hidden {
		platform.Error(w, http.StatusConflict, "artifact_hidden", "restore this artifact to refresh it")
		return
	}
	if _, _, ok := s.artifactSource(record.Kind, record.URI, record.CanonicalKey); !ok {
		platform.Error(w, http.StatusConflict, "source_unconfigured", "no observer is configured for this artifact instance")
		return
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO observer_refresh (artifact_id, queued_at)
		SELECT id, ? FROM artifacts WHERE id = ? AND hidden = 0
		ON CONFLICT(artifact_id) DO UPDATE SET queued_at = excluded.queued_at, next_attempt_at = ''`,
		timestamp(time.Now()), record.ID,
	)
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "internal_error", "could not queue artifact refresh")
		return
	}
	updated, err := result.RowsAffected()
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "internal_error", "could not queue artifact refresh")
		return
	}
	if updated == 0 {
		platform.Error(w, http.StatusConflict, "artifact_changed", "artifact changed before the refresh could be queued")
		return
	}
	platform.JSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "artifact_id": record.ID})
}
