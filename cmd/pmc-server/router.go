package main

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/localconfig"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/observer"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type integrationPreferences struct {
	scm    *observer.Preferences
	feishu *feishu.Preferences
}

func loadIntegrationPreferences(databasePath string) (integrationPreferences, error) {
	var p integrationPreferences
	store, err := localconfig.Open(databasePath)
	if err != nil {
		return p, err
	}
	p.scm, err = observer.NewPreferences(store)
	if err != nil {
		return p, err
	}
	p.feishu, err = feishu.NewPreferences(store)
	return p, err
}

func router(db *sql.DB, restorePending bool, bridge *feishu.Bridge, preferences integrationPreferences, chat *managerchat.Service) http.Handler {
	r := chi.NewRouter()
	r.Use(recoverRequest)
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		platform.Error(w, http.StatusNotFound, "not_found", "route not found")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		platform.Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed for this route")
	})
	r.Get("/", func(w http.ResponseWriter, _ *http.Request) {
		platform.JSON(w, http.StatusOK, map[string]string{"name": "pmc", "version": version, "api": "/api/v1"})
	})
	health := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			platform.Error(w, http.StatusServiceUnavailable, "database_unavailable", "database is unavailable")
			return
		}
		platform.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
	r.Get("/healthz", health)
	r.Route("/api/v1", func(api chi.Router) {
		api.Use(operatorManagerChat)
		api.Use(attributeExecution(db))
		api.Get("/healthz", health)
		api.Get("/doctor", func(w http.ResponseWriter, r *http.Request) { doctor(w, r, db, restorePending) })
		platform.Register(api, db, managerchat.ReadDeskProjectOwners)
		ledger.Register(api, db, ledger.WithSCMCoverage(func(ctx context.Context, provider string) (string, error) {
			return observer.Coverage(ctx, db, provider)
		}))
		mission.Register(api, db)
		execution.Register(api, db, execution.WatchMatchers{GitLab: observer.WatchesGitLabMR, Gerrit: observer.WatchesGerritChange})
		observer.Register(api, db)
		bridge.Register(api)
		chat.Register(api)
		preferences.scm.Register(api)
		preferences.feishu.Register(api)
	})
	chat.UseDomainHandler(r)
	return r
}

func operatorManagerChat(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(execution.Header) != "" && (r.URL.Path == "/api/v1/manager/chat" || strings.HasPrefix(r.URL.Path, "/api/v1/manager/chat/")) {
			platform.Error(w, http.StatusForbidden, "operator_required", "Manager chat requires the workspace operator")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func recoverRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				slog.ErrorContext(r.Context(), "HTTP handler panicked", "method", r.Method, "error", recovered)
				platform.Error(w, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func attributeExecution(db *sql.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if token := r.Header.Get(execution.Header); token != "" {
				if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
					revoked, err := execution.ContextRevoked(r.Context(), db, token)
					if err != nil {
						platform.Error(w, http.StatusServiceUnavailable, "context_unavailable", "could not verify execution context")
						return
					}
					if revoked {
						platform.Error(w, http.StatusConflict, "stale_execution_context", "the Work instructions changed")
						return
					}
				}
				if run, err := execution.Resolve(r.Context(), db, token); err == nil {
					r = r.WithContext(platform.WithActor(r.Context(), run.ID))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func doctor(w http.ResponseWriter, r *http.Request, db *sql.DB, restorePending bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	sqliteVersion, err := platform.SQLiteVersion(ctx, db)
	if err != nil {
		platform.Error(w, http.StatusServiceUnavailable, "database_unavailable", "database is unavailable")
		return
	}
	scm, observerErr := observer.Status(ctx, db)
	data := map[string]any{
		"name": "pmc", "version": version, "api": "v1", "status": "ok",
		"database": map[string]string{"status": "ok", "sqlite_version": sqliteVersion},
		"scm":      scm, "runtime": execution.Status(ctx, db), "restore_pending": restorePending,
		"capabilities": []string{"mission", "plan", "work", "artifact", "verification", "delivery", "discovery", "schedule", "run", "checkpoint", "attention", "activity", "search"},
	}
	if observerErr != nil {
		slog.ErrorContext(ctx, "observer status", "error", observerErr)
		data["scm_error"] = "observer status unavailable"
	}
	platform.JSON(w, http.StatusOK, data)
}
