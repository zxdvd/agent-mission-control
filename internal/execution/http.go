package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// GitLabWatchMatcher checks whether the active Observer can read the exact MR URL.
type GitLabWatchMatcher func(uri string) bool

// GerritWatchMatcher checks the active source against the accepted detail's scope.
type GerritWatchMatcher func(uri, canonicalKey, project, scope string) bool

type WatchMatchers struct {
	GitLab GitLabWatchMatcher
	Gerrit GerritWatchMatcher
}

func Register(router chi.Router, db *sql.DB, watch ...WatchMatchers) {
	var watches WatchMatchers
	if len(watch) > 0 {
		watches = watch[0]
	}
	id := func(r *http.Request) string { return chi.URLParam(r, "id") }
	router.Get("/overview/proactive-review", func(w http.ResponseWriter, r *http.Request) {
		items, err := readProactiveReview(r.Context(), db)
		reply(w, http.StatusOK, map[string]any{"items": items}, err)
	})
	router.Get("/runs", func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		filter, args := addListFilters(" FROM runs WHERE 1=1", nil, values,
			listFilter{"target_kind", "target_kind"}, listFilter{"target", "target"}, listFilter{"status", "status"})
		for _, option := range []struct{ name, predicate string }{
			{"active", "status IN ('starting','running','unknown','queued') OR needs_review"},
			{"in_progress", platform.RunInProgressSQL},
			{"reconcile", platform.RunReconcileSQL},
		} {
			flag := values.Get(option.name)
			if flag == "" {
				continue
			}
			value, err := strconv.ParseBool(flag)
			if err != nil {
				reply[any](w, 0, nil, invalid(option.name+" must be a boolean"))
				return
			}
			filter += " AND (" + platform.RunLocationSQL("runs") + "='' AND (" + option.predicate + "))=?"
			args = append(args, value)
		}
		page, err := readListPage(values)
		if err != nil {
			reply[any](w, 0, nil, err)
			return
		}
		ctx := r.Context()
		list, err := selectCountedListPage(ctx, db, runColumns, filter, args, pageOrder{"created_at", "id", true}, page, scanRun,
			func(run Run) (string, string) { return run.CreatedAt, run.ID })
		if err == nil {
			snapshot := readQueueSnapshot(ctx, db)
			for i := range list.Items {
				if err = annotateRunStatus(ctx, db, snapshot, &list.Items[i]); err != nil {
					break
				}
			}
		}
		reply(w, http.StatusOK, list, err)
	})
	router.Post("/runs", func(w http.ResponseWriter, r *http.Request) {
		var d Dispatch
		if !platform.Decode(w, r, &d) {
			return
		}
		run, err := dispatchRun(r.Context(), db, d, r.Header.Get(Header))
		reply(w, 202, run, err)
	})
	router.Post("/runs/bulk", func(w http.ResponseWriter, r *http.Request) {
		var requests []Dispatch
		if !platform.Decode(w, r, &requests) {
			return
		}
		if len(requests) == 0 || len(requests) > 100 {
			reply[any](w, 400, nil, invalid("provide between 1 and 100 requests"))
			return
		}
		out := make([]map[string]any, 0, len(requests))
		for i, d := range requests {
			run, err := dispatchRun(r.Context(), db, d, r.Header.Get(Header))
			item := map[string]any{"index": i, "ok": err == nil}
			if err == nil {
				item["data"] = run
			} else {
				_, code, message := errorInfo(err)
				item["error"] = map[string]string{"code": code, "message": message}
			}
			out = append(out, item)
		}
		platform.JSON(w, 200, map[string]any{"items": out})
	})
	router.Get("/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		run, err := readRunStatus(ctx, db, id(r))
		if err == nil && hasMissingCheckpoint(run) {
			run.HistoricalReview, err = reviewHistoricalRun(ctx, db, run)
		}
		if err != nil {
			reply(w, 200, run, err)
			return
		}
		reply(w, 200, struct {
			Run
			CodexUsage *codexUsage `json:"codex_usage,omitempty"`
		}{run, readCodexUsage(loadRuntime(), run)}, nil)
	})
	router.Post("/runs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		run, err := cancelRun(r.Context(), db, id(r))
		reply(w, 200, run, err)
	})
	router.Post("/runs/{id}/reconcile", func(w http.ResponseWriter, r *http.Request) {
		var body reconcileRequest
		if !platform.Decode(w, r, &body) {
			return
		}
		run, err := reconcileRun(r.Context(), db, id(r), body)
		reply(w, 200, run, err)
	})
	for path, hold := range map[string]bool{"takeover": true, "resume": false} {
		router.Post("/runs/{id}/"+path, func(w http.ResponseWriter, r *http.Request) {
			run, err := holdRun(r.Context(), db, id(r), hold)
			reply(w, 200, run, err)
		})
	}
	router.Get("/schedules", func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		if values.Get("state") == "" && values.Get("status") != "" {
			values.Set("state", values.Get("status"))
		}
		query, args := addListFilters("SELECT "+scheduleColumns+" FROM schedules s WHERE 1=1", nil, values,
			listFilter{"target_kind", "target_kind"}, listFilter{"target", "target"}, listFilter{"state", "state"}, listFilter{"timing_kind", "timing_kind"})
		page, err := readListPage(values)
		if err != nil {
			reply[any](w, 0, nil, err)
			return
		}
		ctx := r.Context()
		result, err := selectListPage(ctx, db, query, args, pageOrder{"created_at", "id", true}, page, scanSchedule,
			func(schedule Schedule) (string, string) { return schedule.CreatedAt, schedule.ID })
		if err == nil {
			err = annotateScheduleTargets(ctx, db, result.Items)
		}
		reply(w, http.StatusOK, result, err)
	})
	router.Get("/schedules/{id}", func(w http.ResponseWriter, r *http.Request) {
		s, err := GetScheduleView(r.Context(), db, id(r))
		reply(w, 200, s, err)
	})
	writeSchedule := func(w http.ResponseWriter, r *http.Request, id string, status int, c scheduleChange) {
		s, err := record(r.Context(), db, func(tx *sql.Tx) (Schedule, error) {
			authority, err := dispatchModelAuthority(r.Context(), tx, r.Header.Get(Header))
			if err != nil {
				return Schedule{}, err
			}
			c.modelAuthority = authority
			if watches.GitLab != nil {
				c.matchGitLabWatch = &watches.GitLab
			}
			c.matchGerritWatch = &watches.Gerrit
			return upsertSchedule(r.Context(), tx, id, c, time.Now())
		})
		reply(w, status, s, err)
	}
	router.Post("/schedules", func(w http.ResponseWriter, r *http.Request) {
		var c scheduleChange
		if platform.Decode(w, r, &c) {
			writeSchedule(w, r, "", 201, c)
		}
	})
	router.Patch("/schedules/{id}", func(w http.ResponseWriter, r *http.Request) {
		var c scheduleChange
		if platform.Decode(w, r, &c) {
			writeSchedule(w, r, id(r), 200, c)
		}
	})
	for path, state := range map[string]string{"pause": "paused", "resume": "active", "cancel": "cancelled"} {
		router.Post("/schedules/{id}/"+path, func(w http.ResponseWriter, r *http.Request) {
			var controls struct {
				Revision  *int   `json:"revision"`
				RequestID string `json:"request_id"`
			}
			if r.ContentLength != 0 && !platform.Decode(w, r, &controls) {
				return
			}
			writeSchedule(w, r, id(r), 200, scheduleChange{State: &state, Revision: controls.Revision, RequestID: controls.RequestID})
		})
	}
	router.Get("/sessions", func(w http.ResponseWriter, r *http.Request) {
		query, args := addListFilters("SELECT "+sessionColumns+" FROM sessions WHERE 1=1", nil, r.URL.Query(),
			listFilter{"harness", "harness"}, listFilter{"host", "host"}, listFilter{"profile", "profile"})
		sendListPage(w, r, db, query, args, pageOrder{"updated_at", "id", true}, scanSession,
			func(session Session) (string, string) { return session.UpdatedAt, session.ID })
	})
	router.Get("/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		data, err := getSession(r.Context(), db, id(r))
		reply(w, 200, data, err)
	})
	router.Get("/events", func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		query, args := addListFilters("SELECT e.id,e.source_key,e.kind,e.artifact_id,e.payload,e.actionable,e.observed_at FROM events e WHERE 1=1",
			nil, values, listFilter{"kind", "e.kind"})
		target, kind := values.Get("target"), values.Get("target_kind")
		if target != "" || kind != "" {
			query += " AND ("
			if kind == "" || kind == "artifact" {
				if target == "" {
					query += "e.artifact_id <> '' OR "
				} else {
					query += "e.artifact_id=? OR "
					args = append(args, target)
				}
			}
			pending, filters := addListFilters("EXISTS (SELECT 1 FROM pending_events p WHERE p.event_id=e.id", args, values,
				listFilter{"target", "p.target"}, listFilter{"target_kind", "p.target_kind"})
			query += pending + "))"
			args = filters
		}
		sendListPage(w, r, db, query, args, pageOrder{"e.observed_at", "e.id", true}, scanEvent,
			func(event Event) (string, string) { return event.ObservedAt, event.ID })
	})
	router.Get("/pending", func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		filter, args := addListFilters(pendingJoin+" WHERE 1=1", nil, values,
			listFilter{"target", "p.target"}, listFilter{"target_kind", "p.target_kind"}, listFilter{"scope", "p.scope"})
		switch state := values.Get("state"); state {
		case "all":
		case "history":
			filter += " AND NOT " + platform.LocalPendingSQL
		case "":
			filter += " AND " + platform.LocalPendingSQL + " AND p.state IN ('queued','claimed','parked')"
		default:
			filter += " AND p.state=?"
			args = append(args, state)
			if state == "queued" || state == "claimed" || state == "parked" {
				filter += " AND " + platform.LocalPendingSQL
			}
		}
		page, err := readListPage(values)
		if err != nil {
			reply[any](w, 0, nil, err)
			return
		}
		result, err := selectCountedListPage(r.Context(), db, pendingColumns, filter, args, pendingOrder, page, scanPending, pendingKey)
		if err == nil {
			err = annotatePending(r.Context(), db, result.Items, watches.Gerrit)
		}
		reply(w, http.StatusOK, result, err)
	})
	router.Post("/checkpoint", func(w http.ResponseWriter, r *http.Request) {
		var c checkpoint
		if !platform.Decode(w, r, &c) {
			return
		}
		v, err := saveCheckpoint(r.Context(), db, r.Header.Get(Header), c)
		reply(w, 200, v, err)
	})
	router.Get("/context", func(w http.ResponseWriter, r *http.Request) {
		serveContext(w, r, db)
	})
	router.Get("/runtime", func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, 200, Status(r.Context(), db))
	})
	registerConcurrency(router, db)
	registerModelPolicy(router, db)
}

func reply[T any](w http.ResponseWriter, status int, v T, err error) {
	if err == nil {
		platform.JSON(w, status, v)
		return
	}
	status, code, message := errorInfo(err)
	if status == 500 {
		slog.Error("execution request failed", "error", err)
	}
	platform.Error(w, status, code, message)
}

func scanEvent(s scanner) (Event, error) {
	var event Event
	var payload string
	err := s.Scan(&event.ID, &event.SourceKey, &event.Kind, &event.ArtifactID, &payload, &event.Actionable, &event.ObservedAt)
	event.Payload = json.RawMessage(payload)
	return event, err
}

func scopedContext(ctx context.Context, q queryer, kind, id, scope string, limit int) (map[string]any, error) {
	result := map[string]any{"target_kind": kind, "target": id}
	var continuation string
	err := q.QueryRowContext(ctx, "SELECT text FROM continuations WHERE scope=?", scope).Scan(&continuation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	result["continuation_md"] = continuation

	switch {
	case kind == "work" || strings.HasPrefix(scope, "work:"):
		workID := strings.TrimPrefix(scope, "work:")
		if kind == "work" {
			workID = id
		}
		var title, status, objective, criteria, contextMD string
		err := q.QueryRowContext(ctx, `SELECT title,status,outcome,acceptance_md,context_md,continuation_md FROM work_items WHERE id=?`, workID).Scan(&title, &status, &objective, &criteria, &contextMD, &continuation)
		if err != nil {
			return nil, err
		}
		result["work"] = map[string]string{"id": workID, "title": title, "status": status, "outcome": objective, "acceptance_md": criteria, "context_md": contextMD, "continuation_md": continuation}
		result["continuation_md"] = continuation
		if status == "open" {
			step, err := platform.ReadWorkNextStep(ctx, q, workID, continuation)
			if err != nil {
				return nil, err
			}
			if step != nil {
				result["next_step"] = step
			}
		}
	case kind == "mission":
		var title, status, objective string
		err := q.QueryRowContext(ctx, "SELECT title,status,objective FROM missions WHERE id=?", id).Scan(&title, &status, &objective)
		if err != nil {
			return nil, err
		}
		result["mission"] = map[string]string{"id": id, "title": title, "status": status, "objective": objective}
		works, err := scanList(ctx, q, `SELECT id,substr(title,1,240),status,substr(continuation_md,1,500) FROM work_items WHERE mission_id=? ORDER BY updated_at DESC,id ASC LIMIT ?`, func(r scanner) (map[string]string, error) {
			var id, title, status, continuation string
			err := r.Scan(&id, &title, &status, &continuation)
			return map[string]string{"id": id, "title": title, "status": status, "continuation_preview": continuation}, err
		}, id, limit)
		if err != nil {
			return nil, err
		}
		var count int
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM work_items WHERE mission_id=?", id).Scan(&count); err != nil {
			return nil, err
		}
		result["works"], result["works_count"] = works, count
	}

	var clause string
	args := []any{}
	switch {
	case kind == "artifact":
		clause = "a.id=?"
		args = append(args, id)
	case kind == "work" || strings.HasPrefix(scope, "work:"):
		clause = "EXISTS (SELECT 1 FROM artifact_links l WHERE l.artifact_id=a.id AND l.work_id=?) OR (a.primary_followup_kind='work' AND a.primary_followup_ref=?)"
		work := strings.TrimPrefix(scope, "work:")
		args = append(args, work, work)
	}
	if clause != "" {
		artifacts, err := scanList(ctx, q, `SELECT a.id,substr(a.title,1,240),a.uri,
            json_object('revision',json_extract(a.snapshot_json,'$.revision'), 'base_revision',json_extract(a.snapshot_json,'$.base_revision'),
                        'merge',`+platform.SCMEffectiveMergeSQL("a")+`, 'merge_source',`+platform.SCMEffectiveMergeSourceSQL("a")+`,
                        'merge_evidence_at',CASE `+platform.SCMEffectiveMergeSourceSQL("a")+` WHEN 'discovery' THEN json_extract(a.snapshot_json,'$.discovered_merge_updated_at')
                            WHEN 'detail' THEN coalesce(nullif(a.external_updated_at,''),nullif(a.observed_at,'')) END,
                        'review',json_extract(a.snapshot_json,'$.review'), 'ci',json_extract(a.snapshot_json,'$.ci')),
            a.observed_at,a.checked_at,a.sync_status,substr(a.last_error,1,240) FROM artifacts a WHERE (`+clause+`) ORDER BY a.updated_at DESC,a.id ASC LIMIT ?`, func(s scanner) (map[string]any, error) {
			var id, title, uri, snapshot, observed, checked, status, lastError string
			err := s.Scan(&id, &title, &uri, &snapshot, &observed, &checked, &status, &lastError)
			return map[string]any{"id": id, "title": title, "uri": uri, "snapshot": json.RawMessage(snapshot), "observed_at": observed, "checked_at": checked, "sync_status": status, "last_error": lastError}, err
		}, append(append([]any{}, args...), limit)...)
		if err != nil {
			return nil, err
		}
		var count int
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM artifacts a WHERE ("+clause+")", args...).Scan(&count); err != nil {
			return nil, err
		}
		result["artifacts"], result["artifacts_count"] = artifacts, count
	}
	return result, nil
}

func serveContext(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	values := r.URL.Query()
	token := r.Header.Get(Header)
	work, mission := values.Get("work_id"), values.Get("mission_id")
	if work != "" && mission != "" {
		reply[any](w, 0, nil, invalid("select a work item or a mission"))
		return
	}
	kind, id := "work", work
	if mission != "" {
		kind, id = "mission", mission
	}
	if token == "" && values.Get("cursor") != "" {
		reply[any](w, 0, nil, invalid("a context cursor requires an active execution context"))
		return
	}
	if token == "" && id == "" {
		platform.Overview(w, r, db)
		return
	}
	page, err := readListPage(values)
	if err != nil {
		reply[any](w, 0, nil, err)
		return
	}
	result, err := readScopedContext(r.Context(), db, token, kind, id, page)
	reply(w, http.StatusOK, result, err)
}

func readScopedContext(ctx context.Context, db *sql.DB, token, kind, id string, page listPage) (map[string]any, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if token == "" {
		return scopedContext(ctx, tx, kind, id, scopeFor(kind, id), page.limit)
	}
	run, hash, err := lookupContext(ctx, tx, token)
	if err != nil {
		return nil, err
	}
	if !activeContext(run, hash) {
		return nil, ErrStaleExecutionContext
	}
	selectedProject := kind == "mission" && id != "" && id == run.ProjectID
	if id != "" && !selectedProject && scopeFor(kind, id) != run.scope && (kind != run.TargetKind || id != run.Target) {
		return nil, invalid("the selected object is outside this execution context")
	}
	target := run.Target
	if run.TargetKind == "artifact" {
		var current string
		err := tx.QueryRowContext(ctx, "SELECT artifact_id FROM artifact_redirects WHERE id=?", target).Scan(&current)
		if err == nil {
			target = current
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	contextKind, contextTarget := run.TargetKind, target
	if run.ProjectID != "" {
		contextKind, contextTarget = "mission", run.ProjectID
	}
	result, err := scopedContext(ctx, tx, contextKind, contextTarget, continuationScope(run), page.limit)
	if err != nil {
		return nil, err
	}
	if run.ProjectID != "" {
		result["project"] = result["mission"]
		delete(result, "mission")
		result["target_kind"], result["target"] = run.TargetKind, target
	}

	// Every captured input is returned because checkpoint settlement can process that set.
	fixed, err := scanList(ctx, tx, "SELECT "+pendingColumns+pendingJoin+
		" JOIN run_inputs i ON i.pending_id=p.id WHERE i.run_id=? ORDER BY p.created_at,p.id", scanPending, run.ID)
	if err != nil {
		return nil, err
	}

	// Later input belongs to future runs. It can be paged independently of this run's input set.
	const laterWhere = " WHERE p.scope=? AND p.project_id=? AND p.state='queued' AND NOT EXISTS (SELECT 1 FROM run_inputs i WHERE i.pending_id=p.id AND i.run_id=?)"
	later, err := selectListPage(ctx, tx, "SELECT "+pendingColumns+pendingJoin+laterWhere, []any{run.scope, run.ProjectID, run.ID},
		pendingOrder, page, scanPending, pendingKey)
	if err != nil {
		return nil, err
	}
	var laterCount int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pending_events p"+laterWhere, run.scope, run.ProjectID, run.ID).Scan(&laterCount); err != nil {
		return nil, err
	}
	if strings.HasPrefix(run.scope, projectGrantScope) {
		g, err := loadProjectGrant(ctx, tx, run.scope)
		if err != nil {
			return nil, err
		}
		result["project_delegation"] = g
	}
	result["run"] = run
	if run.Role == "manager" {
		policy, err := CurrentModelPolicy(ctx, tx)
		if err != nil {
			return nil, err
		}
		result["model_policy"] = policy
	}
	result["inputs"], result["inputs_count"] = fixed, len(fixed)
	result["later_pending"], result["later_pending_count"] = later.Items, laterCount
	result["later_pending_next_cursor"] = later.NextCursor
	if run.SessionID != "" {
		session, err := getSession(ctx, tx, run.SessionID)
		if err != nil {
			return nil, err
		}
		result["session"] = session
	}
	return result, nil
}

func Status(ctx context.Context, db *sql.DB) map[string]any {
	cfg := loadRuntime()
	limits, concurrencyErr := currentConcurrency(ctx, db, cfg)
	_, workerReason := cfg.available("codex")
	_, managerReason := cfg.available("dsh")
	out := map[string]any{
		"worker":  map[string]any{"profile": "codex", "available": workerReason == "", "reason": workerReason},
		"manager": map[string]any{"profile": "dsh", "available": managerReason == "", "reason": managerReason},
		"slots":   map[string]int{"work": limits.Work, "urgent": limits.Urgent, "manager": limits.Manager},
	}
	if concurrencyErr != nil {
		slog.ErrorContext(ctx, "read runtime concurrency", "error", concurrencyErr)
		out["concurrency_error"] = "could not read persisted limits"
	}
	for key, query := range map[string]string{
		"pending":      "SELECT COUNT(*) FROM pending_events p WHERE " + platform.LocalPendingSQL + " AND state IN ('queued','claimed','parked')",
		"queued":       "SELECT COUNT(*) FROM runs WHERE " + platform.RunLocationSQL("runs") + "='' AND status='queued'",
		"active":       "SELECT COUNT(*) FROM runs WHERE " + platform.RunLocationSQL("runs") + "='' AND status IN ('starting','running')",
		"unknown":      "SELECT COUNT(*) FROM runs WHERE " + platform.RunLocationSQL("runs") + "='' AND status='unknown'",
		"needs_review": "SELECT COUNT(*) FROM runs WHERE " + platform.RunLocationSQL("runs") + "='' AND needs_review",
		"schedules":    "SELECT COUNT(*) FROM schedules WHERE state='active'",
	} {
		var n int
		if err := db.QueryRowContext(ctx, query).Scan(&n); err == nil {
			out[key] = n
		}
	}
	return out
}

func attach(run Run) string {
	if run.ExecutionRef == "" {
		return ""
	}
	return fmt.Sprintf("hc attach %s", run.ExecutionRef)
}
