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

type resultFacts struct {
	Title            string `json:"title,omitempty"`
	VerificationKind string `json:"verification_kind,omitempty"`
	Environment      string `json:"environment,omitempty"`
	Verdict          string `json:"verdict,omitempty"`
	Merge            string `json:"merge,omitempty"`
	MergeSource      string `json:"merge_source,omitempty"`
	MergeAt          string `json:"merge_at,omitempty"`
}

type activityEntry struct {
	Result    *resultFacts `json:"result,omitempty"`
	ID        int64        `json:"id"`
	Kind      string       `json:"kind"`
	ObjectID  string       `json:"object_id"`
	Summary   string       `json:"summary"`
	Actor     string       `json:"actor,omitempty"`
	CreatedAt string       `json:"created_at"`
	PlanID    string       `json:"plan_id,omitempty"`
}

func Register(r chi.Router, db *sql.DB, ownerRead ...DeskProjectOwnerReader) {
	var readOwners DeskProjectOwnerReader
	if len(ownerRead) > 0 {
		readOwners = ownerRead[0]
	}
	r.Get("/activity", func(w http.ResponseWriter, r *http.Request) { listActivity(w, r, db) })
	r.Get("/overview", func(w http.ResponseWriter, r *http.Request) { Overview(w, r, db) })
	r.Get("/overview/desk", func(w http.ResponseWriter, r *http.Request) { overviewDesk(w, r, db, readOwners) })
	r.Get("/search", func(w http.ResponseWriter, r *http.Request) { search(w, r, db) })
}

// Older releases recorded terminal transitions using the ordinary update kind.
const WorkCompletionSQL = `(kind='work.completed' OR (kind='work.updated' AND (summary GLOB '* moved from open to done' OR summary GLOB '* moved from paused to done' OR summary GLOB '* moved from backlog to done' OR summary GLOB '* moved from cancelled to done')))`
const externalActivitySQL = `kind LIKE 'artifact.%' AND kind NOT IN ('artifact.registered','artifact.updated','artifact.merged','artifact.binding_conflict')`

func listActivity(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	query := r.URL.Query()
	limit, err := pageLimit(query.Get("limit"), 50)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_limit", err.Error())
		return
	}
	order := query.Get("order")
	if order != "" && order != "desc" {
		Error(w, http.StatusBadRequest, "invalid_order", "activity order must be desc")
		return
	}
	older := order == "desc"
	cursor := query.Get("cursor")
	if older && query.Get("after_id") != "" {
		Error(w, http.StatusBadRequest, "invalid_cursor", "use cursor for older activity pages")
		return
	}
	if cursor == "" {
		cursor = query.Get("after_id")
	}
	var boundary int64
	if cursor != "" {
		boundary, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || boundary < 0 {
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
	category := query.Get("category")
	statement := `SELECT id, kind, object_id, summary, actor, created_at`
	if category == "planning" {
		statement += `, CASE WHEN kind='plan.updated' THEN object_id
			ELSE coalesce((SELECT plan_id FROM plan_entries WHERE id=activity.object_id),'') END`
	}
	statement += ` FROM activity WHERE (? = '' OR object_id = ?) AND (? = '' OR kind = ?) AND (? = '' OR actor = ?)`
	args := []any{objectID, objectID, kind, kind, actor, actor}
	switch category {
	case "", "all":
	case "feed":
		// The reader can inspect individual observations in the external facts tab.
		// Group before applying the page limit so SCM bursts cannot displace business activity.
		filter := "SELECT * FROM activity WHERE (?='' OR object_id=?) AND (?='' OR kind=?) AND (?='' OR actor=?)"
		if !since.IsZero() {
			filter += " AND julianday(created_at)>=julianday(?)"
			args = append(args, since.UTC().Format(time.RFC3339Nano))
		}
		statement = `WITH filtered AS (` + filter + `),
        feed AS (SELECT * FROM filtered WHERE NOT (` + externalActivitySQL + `)
        UNION ALL SELECT max(id),'scm.digest','','SCM 同步 · '||count(*)||' 条观察','',max(created_at) FROM filtered
        WHERE ` + externalActivitySQL + ` GROUP BY date(created_at))
        SELECT id,kind,object_id,summary,actor,created_at FROM feed WHERE 1=1`
	case "results":
		statement += ` AND (kind LIKE 'verification.%' OR kind IN ('update.highlight','update.result') OR (kind='update.finding' AND object_id GLOB 'A_*') OR ` + WorkCompletionSQL + `)`
	case "external":
		statement += ` AND kind LIKE 'artifact.%' AND kind NOT IN ('artifact.registered','artifact.updated','artifact.merged','artifact.binding_conflict')`
	case "operations":
		statement += ` AND (kind LIKE 'update.%' OR kind LIKE 'attention.%' OR kind LIKE 'mission.%' OR kind LIKE 'plan.%' OR kind LIKE 'schedule.%')`
	case "planning":
		statement += ` AND kind IN ('plan.updated','plan.entry.updated')`
	default:
		Error(w, http.StatusBadRequest, "invalid_category", "activity category must be all, feed, results, external, operations or planning")
		return
	}
	if category != "feed" && !since.IsZero() {
		statement += " AND julianday(created_at) >= julianday(?)"
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	if category == "results" && query.Get("group_by") == "artifact" {
		// Limit the overview after choosing the most recent result per original Artifact.
		// The full feed keeps every event. The inner lookup can use activity_by_object.
		statement = `WITH matching AS NOT MATERIALIZED (` + statement + `)
			SELECT id, kind, object_id, summary, actor, created_at FROM matching AS m
			WHERE (m.object_id NOT GLOB 'A_*' OR NOT EXISTS (
				SELECT 1 FROM matching AS newer WHERE newer.object_id=m.object_id AND newer.id>m.id
			))`
	}
	if older && cursor != "" {
		statement += " AND id < ?"
		args = append(args, boundary)
	} else if !older {
		statement += " AND id > ?"
		args = append(args, boundary)
	}
	switch {
	case older:
		statement += " ORDER BY id DESC LIMIT ?"
		args = append(args, limit+1)
	case cursor == "":
		statement = "SELECT * FROM (" + statement + " ORDER BY id DESC LIMIT ?) ORDER BY id"
		args = append(args, limit)
	default:
		statement += " ORDER BY id LIMIT ?"
		args = append(args, limit)
	}
	withResults := query.Get("view") == "result_summary" && (category == "results" || (category == "" && kind != ""))
	if withResults {
		// Resolve the objects of this page only. Verification verdicts belong to their own record.
		statement = `WITH page AS MATERIALIZED (` + statement + `),
            subjects AS (
              SELECT p.id,p.kind,p.object_id,p.summary,p.actor,p.created_at,v.summary AS verification_summary,
                v.kind AS verification_kind,v.environment,v.verdict,
                CASE WHEN v.id IS NULL THEN p.object_id
                  WHEN p.kind='verification.target_linked' THEN p.summary
                  ELSE (SELECT min(target_id) FROM verification_targets WHERE verification_id=v.id HAVING count(*)=1)
                END AS subject_id
              FROM page p LEFT JOIN verifications v ON v.id=p.object_id
            )
            SELECT p.id,p.kind,p.object_id,p.summary,p.actor,p.created_at,
              coalesce(nullif(w.title,''),nullif(a.title,''),nullif(m.title,''),p.verification_summary,''),
              coalesce(p.verification_kind,''),coalesce(p.environment,''),coalesce(p.verdict,''),
              CASE WHEN a.id=p.object_id AND a.kind IN ('gitlab_mr','gerrit_change') THEN ` + SCMEffectiveMergeSQL("a") + ` ELSE '' END,
              CASE WHEN a.id=p.object_id THEN ` + SCMEffectiveMergeSourceSQL("a") + ` ELSE '' END,
              coalesce(CASE WHEN a.id=p.object_id THEN CASE WHEN ` + SCMEffectiveMergeSourceSQL("a") + `='discovery'
                THEN json_extract(a.snapshot_json,'$.discovered_merge_updated_at') ELSE a.observed_at END END,'')
            FROM subjects p LEFT JOIN work_items w ON w.id=p.subject_id LEFT JOIN missions m ON m.id=p.subject_id
            LEFT JOIN artifacts a ON a.id=p.subject_id
            ORDER BY p.id`
		if older {
			statement += " DESC"
		}
	}
	rows, err := db.QueryContext(r.Context(), statement, args...)
	if err != nil {
		Error(w, http.StatusInternalServerError, "activity_unavailable", "could not read activity")
		return
	}
	defer rows.Close()
	items, err := scanActivityPage(rows, category == "planning", withResults)
	if err != nil {
		Error(w, http.StatusInternalServerError, "activity_unavailable", "could not read activity")
		return
	}
	if older {
		cursor = ""
		if len(items) > limit {
			items = items[:limit]
			cursor = strconv.FormatInt(items[limit-1].ID, 10)
		}
	} else if len(items) > 0 {
		cursor = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	JSON(w, http.StatusOK, page[activityEntry]{Items: items, NextCursor: cursor})
}

func readActivityRows(rows *sql.Rows, withPlanID bool) ([]activityEntry, error) {
	return scanActivityPage(rows, withPlanID, false)
}

func scanActivityPage(rows *sql.Rows, withPlanID, withResults bool) ([]activityEntry, error) {
	items := make([]activityEntry, 0)
	for rows.Next() {
		var entry activityEntry
		fields := []any{&entry.ID, &entry.Kind, &entry.ObjectID, &entry.Summary, &entry.Actor, &entry.CreatedAt}
		if withPlanID {
			fields = append(fields, &entry.PlanID)
		}
		if withResults {
			f := new(resultFacts)
			fields = append(fields, &f.Title, &f.VerificationKind, &f.Environment, &f.Verdict, &f.Merge, &f.MergeSource, &f.MergeAt)
			entry.Result = f
		}
		if err := rows.Scan(fields...); err != nil {
			return nil, err
		}
		items = append(items, entry)
	}
	return items, rows.Err()
}
