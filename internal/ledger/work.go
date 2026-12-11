package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type Work struct {
	ManualStartedAt   string         `json:"manual_started_at,omitempty"`
	ID                string         `json:"id"`
	MissionID         string         `json:"mission_id"`
	ParentID          string         `json:"parent_id"`
	Title             string         `json:"title"`
	Outcome           string         `json:"outcome"`
	Acceptance        string         `json:"acceptance_md"`
	Status            string         `json:"status"`
	Phase             string         `json:"phase"`
	Priority          string         `json:"priority"`
	Context           string         `json:"context_md"`
	Continuation      string         `json:"continuation_md"`
	RuntimeBinding    string         `json:"runtime_binding"`
	Health            string         `json:"health"`
	HealthReason      string         `json:"health_reason"`
	HealthUpdatedAt   string         `json:"health_updated_at"`
	CancelReason      string         `json:"cancel_reason"`
	Revision          int            `json:"revision"`
	CreatedAt         string         `json:"created_at"`
	UpdatedAt         string         `json:"updated_at"`
	Operational       string         `json:"operational,omitempty"`
	OperationalReason string         `json:"operational_reason,omitempty"`
	NextDueAt         string         `json:"next_due_at,omitempty"`
	Delivery          workDelivery   `json:"delivery"`
	Artifacts         []artifactLink `json:"artifacts,omitempty"`
	Progress          *workProgress  `json:"progress,omitempty"`
	Dependencies      []dependency   `json:"dependencies,omitempty"`

	LatestUpdate string                 `json:"latest_update,omitempty"`
	NextStep     *platform.WorkNextStep `json:"next_step,omitempty"`
}

type workDelivery struct {
	Total       int    `json:"total"`
	Merged      int    `json:"merged"`
	Deployed    int    `json:"deployed"`
	Environment string `json:"environment"`
}

type workInput struct {
	StartWork        bool    `json:"start_work"`
	ID               string  `json:"id"`
	ExpectedRevision *int    `json:"expected_revision"`
	MissionID        *string `json:"mission_id"`
	ParentID         *string `json:"parent_id"`
	Title            *string `json:"title"`
	Outcome          *string `json:"outcome"`
	Acceptance       *string `json:"acceptance_md"`
	Status           *string `json:"status"`
	Phase            *string `json:"phase"`
	Priority         *string `json:"priority"`
	Context          *string `json:"context_md"`
	Continuation     *string `json:"continuation_md"`
	RuntimeBinding   *string `json:"runtime_binding"`
	Health           *string `json:"health"`
	HealthReason     *string `json:"health_reason"`
	CancelReason     *string `json:"cancel_reason"`
}

type dependency struct {
	Target string `json:"target"`
	Note   string `json:"note"`
}

type artifactLink struct {
	WorkID     string `json:"work_id"`
	ArtifactID string `json:"artifact_id"`
	Relation   string `json:"relation"`
	Note       string `json:"note"`
	Title      string `json:"title,omitempty"`
	Kind       string `json:"kind,omitempty"`
	URI        string `json:"uri,omitempty"`
}

const workColumns = `id, mission_id, COALESCE(parent_id,''), title, outcome, acceptance_md, status, phase, priority,
context_md, continuation_md, runtime_binding, health, health_reason, health_updated_at, cancel_reason, revision, created_at, updated_at`

func scanWork(row rowScanner, includeOperational bool) (Work, error) {
	var work Work
	fields := []any{&work.ID, &work.MissionID, &work.ParentID, &work.Title, &work.Outcome, &work.Acceptance,
		&work.Status, &work.Phase, &work.Priority, &work.Context, &work.Continuation, &work.RuntimeBinding,
		&work.Health, &work.HealthReason, &work.HealthUpdatedAt, &work.CancelReason, &work.Revision, &work.CreatedAt, &work.UpdatedAt, &work.ManualStartedAt}
	if includeOperational {
		fields = append(fields, &work.Operational, &work.OperationalReason, &work.NextDueAt, &work.LatestUpdate)
	}
	err := row.Scan(fields...)
	return work, err
}

func getWork(ctx context.Context, db queryer, id string) (Work, error) {
	id, err := findID(ctx, db, "work_items", id)
	if err != nil {
		return Work{}, err
	}
	return scanWork(db.QueryRowContext(ctx, "SELECT "+workColumns+", "+platform.ManualStartSQL+" FROM work_items w WHERE w.id=?", id), false)
}

func (s service) listWork(w http.ResponseWriter, r *http.Request) {
	p, err := page(r)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	workSQL := platform.WorkOperationalSQL
	if q.Get("unarranged") == "true" {
		workSQL = platform.WorkCandidateSQL
	}
	query := workSQL + "SELECT " + workColumns + `,
		(SELECT manual_start FROM categorized WHERE categorized.id=work_items.id),
		(SELECT state FROM categorized WHERE categorized.id=work_items.id),
		(SELECT reason FROM categorized WHERE categorized.id=work_items.id),
		(SELECT next_due_at FROM categorized WHERE categorized.id=work_items.id),
		coalesce((SELECT substr(u.summary,1,240) FROM updates u WHERE u.target_type='work' AND u.target_id=work_items.id
		  AND trim(u.summary)<>''
		  ORDER BY u.created_at DESC,u.id DESC LIMIT 1),'')
		FROM work_items WHERE 1=1`
	var args []any
	for _, field := range []string{"status", "mission_id", "parent_id", "phase", "priority", "health"} {
		if value := q.Get(field); value != "" {
			query += " AND " + field + "=?"
			args = append(args, value)
		}
	}
	if operational := q.Get("operational"); operational != "" && operational != "all" {
		if !isOneOf(operational, "running", "waiting", "queued", "reconcile", "other") {
			respond(w, 0, nil, invalid("invalid operational state"))
			return
		}
		query += " AND work_items.id IN (SELECT id FROM categorized WHERE state=?)"
		args = append(args, operational)
	}
	if term := q.Get("q"); term != "" {
		match := "instr(lower(" + platform.WorkSearchTextSQL + "),lower(?))>0"
		if reference := platform.WorkIdentifierQuery(term); reference != "" {
			match = "(w.id=? COLLATE NOCASE OR " + platform.WorkIdentifierMatchSQL("?") + ")"
			args = append(args, strings.TrimSpace(term), reference)
		} else {
			args = append(args, term)
		}
		query += " AND EXISTS(SELECT 1 FROM work_items w WHERE w.id=work_items.id AND " + match + ")"
	}
	if q.Get("unarranged") == "true" {
		query += " AND id IN (SELECT id FROM unarranged_work)"
	}
	if p.id != "" {
		query += " AND (created_at,id)<(?,?)"
		args = append(args, p.time, p.id)
	}
	query += " ORDER BY created_at DESC,id DESC LIMIT ?"
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, query, append(args, p.limit+1)...)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	items := []Work{}
	for rows.Next() {
		item, err := scanWork(rows, true)
		if err != nil {
			rows.Close()
			respond(w, 0, nil, err)
			return
		}
		items = append(items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		respond(w, 0, nil, err)
		return
	}
	result := paginate(items, p, func(w Work) (string, string) { return w.CreatedAt, w.ID })
	for i := range result.Items {
		if err := summarizeWork(ctx, tx, &result.Items[i], env(q)); err != nil {
			respond(w, 0, nil, err)
			return
		}
		if err := readWorkNextStep(ctx, tx, &result.Items[i]); err != nil {
			respond(w, 0, nil, err)
			return
		}
	}
	respond(w, http.StatusOK, result, tx.Commit())
}

func (s service) workDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	defer tx.Rollback()
	item, err := getWork(ctx, tx, chi.URLParam(r, "id"))
	if err == nil {
		err = tx.QueryRowContext(ctx, platform.WorkOperationalSQL+
			"SELECT state, reason, next_due_at FROM categorized WHERE id=?", item.ID).
			Scan(&item.Operational, &item.OperationalReason, &item.NextDueAt)
	}
	if err == nil {
		err = summarizeWork(ctx, tx, &item, env(r.URL.Query()))
	}
	if err == nil {
		item.Artifacts, err = readLinks(ctx, tx, item.ID, "")
	}
	if err == nil {
		err = readWorkNextStep(ctx, tx, &item)
	}
	if err == nil {
		item.Progress, err = readWorkProgress(ctx, tx, item)
	}
	if err == nil {
		item.Dependencies, err = readDependencies(ctx, tx, item.ID)
	}
	if err == nil {
		err = tx.Commit()
	}
	respond(w, http.StatusOK, item, err)
}

func summarizeWork(ctx context.Context, db queryer, item *Work, environment string) error {
	item.Delivery.Environment = environment
	return db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum((`+mergeStateSQL+`)='merged'),0),
		COALESCE(sum((`+deploymentStateSQL+`)='confirmed'),0)
		FROM artifact_links l JOIN artifacts a ON l.artifact_id=a.id
		WHERE l.work_id=? AND l.relation='produces' AND a.kind IN ('gitlab_mr','gerrit_change','commit','code')`, environment, item.ID).
		Scan(&item.Delivery.Total, &item.Delivery.Merged, &item.Delivery.Deployed)
}

func readWorkNextStep(ctx context.Context, db queryer, item *Work) error {
	if item.Status != "open" {
		return nil
	}
	var err error
	item.NextStep, err = platform.ReadWorkNextStep(ctx, db, item.ID, item.Continuation)
	return err
}

func (s service) createWork(w http.ResponseWriter, r *http.Request) {
	var input workInput
	if !platform.Decode(w, r, &input) {
		return
	}
	item, err := s.saveWork(r.Context(), "", input, r.Header.Get(execution.Header))
	respond(w, http.StatusCreated, item, err)
}

func (s service) updateWork(w http.ResponseWriter, r *http.Request) {
	var input workInput
	if !platform.Decode(w, r, &input) {
		return
	}
	item, err := s.saveWork(r.Context(), chi.URLParam(r, "id"), input, r.Header.Get(execution.Header))
	respond(w, http.StatusOK, item, err)
}

func (s service) bulkWork(w http.ResponseWriter, r *http.Request) {
	bulk(w, r, func(raw json.RawMessage) (any, error) {
		var input workInput
		if err := strictJSON(raw, &input); err != nil {
			return nil, err
		}
		if input.ID == "" {
			return nil, invalid("work update requires id")
		}
		return s.saveWork(r.Context(), input.ID, input, r.Header.Get(execution.Header))
	})
}

func (s service) saveWork(ctx context.Context, id string, in workInput, token string) (Work, error) {
	return write(ctx, s.db, func(tx *sql.Tx) (Work, error) {
		if err := execution.CheckChatWorkWrite(ctx, tx, token); err != nil {
			if errors.Is(err, execution.ErrStaleExecutionContext) {
				err = &problem{Status: http.StatusConflict, Code: "stale_execution_context", Message: "execution was superseded by revised Work instructions"}
			}
			return Work{}, err
		}
		item, err := saveWorkInTx(ctx, tx, id, in)
		if err == nil {
			err = summarizeWork(ctx, tx, &item, "production")
		}
		return item, err
	})
}

func saveWorkInTx(ctx context.Context, tx *sql.Tx, id string, in workInput) (Work, error) {
	creating := id == ""
	before := Work{Status: "open"}
	if !creating {
		var err error
		before, err = getWork(ctx, tx, id)
		if err != nil {
			return Work{}, err
		}
		if in.ExpectedRevision != nil && *in.ExpectedRevision != before.Revision {
			return Work{}, staleRevision(before.ID, before.Revision)
		}
	}
	after, err := prepareWork(ctx, tx, before, in)
	if err != nil {
		return Work{}, err
	}
	// An explicit human start has its own lifetime; ordinary edits cannot start or renew it.
	if in.StartWork && (creating || before.Status != "open" || after.Status != "open") {
		return Work{}, invalid("manual start requires an existing open Work")
	}
	time := now()
	if in.StartWork && before.ManualStartedAt == "" {
		after.ManualStartedAt = time
		_, err = tx.ExecContext(ctx, `INSERT INTO activity(kind,object_id,summary,actor,created_at)
   VALUES('work.started',?,'Manually started work',?,?)`, id, platform.Actor(ctx), time)
	} else if before.ManualStartedAt != "" && after.Status != "open" {
		after.ManualStartedAt = ""
		err = platform.Activity(ctx, tx, "work.start_ended", id, "Manual work ended")
	}
	if err != nil {
		return Work{}, err
	}
	if creating {
		after.ID, after.Revision, after.CreatedAt, after.UpdatedAt = platform.ID("W"), 1, time, time
		_, err = tx.ExecContext(ctx, `INSERT INTO work_items (id,mission_id,parent_id,title,outcome,acceptance_md,status,phase,priority,context_md,continuation_md,runtime_binding,health,health_reason,health_updated_at,cancel_reason,revision,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			after.ID, after.MissionID, nullable(after.ParentID), after.Title, after.Outcome, after.Acceptance, after.Status, after.Phase, after.Priority, after.Context, after.Continuation, after.RuntimeBinding, after.Health, after.HealthReason, after.HealthUpdatedAt, after.CancelReason, after.Revision, after.CreatedAt, after.UpdatedAt)
	} else if !sameWork(before, after) {
		after.Revision, after.UpdatedAt = before.Revision+1, time
		_, err = tx.ExecContext(ctx, `UPDATE work_items SET mission_id=?,parent_id=?,title=?,outcome=?,acceptance_md=?,status=?,phase=?,priority=?,context_md=?,continuation_md=?,runtime_binding=?,health=?,health_reason=?,health_updated_at=?,cancel_reason=?,revision=?,updated_at=? WHERE id=?`,
			after.MissionID, nullable(after.ParentID), after.Title, after.Outcome, after.Acceptance, after.Status, after.Phase, after.Priority, after.Context, after.Continuation, after.RuntimeBinding, after.Health, after.HealthReason, after.HealthUpdatedAt, after.CancelReason, after.Revision, after.UpdatedAt, after.ID)
	}
	if err != nil {
		return Work{}, err
	}
	if before.Continuation != after.Continuation {
		if err := platform.Activity(ctx, tx, platform.WorkHandoffSaved, after.ID, "Saved Work handoff"); err != nil {
			return Work{}, err
		}
	}
	if creating || after.Revision != before.Revision {
		kind := "work.updated"
		if creating {
			kind = "work.created"
		}
		if after.Status == "done" && (creating || before.Status != "done") {
			kind = "work.completed"
		}
		summary := after.Title
		if before.Status != after.Status && !creating {
			summary += " moved from " + before.Status + " to " + after.Status
		}
		activityAt := time
		if before.HealthUpdatedAt != after.HealthUpdatedAt {
			// The digest can identify the actor for this exact health change even
			// after an unrelated edit updates the Work again.
			activityAt = after.HealthUpdatedAt
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO activity(kind,object_id,summary,actor,created_at)
			VALUES(?,?,?,?,?)`, kind, after.ID, summary, platform.Actor(ctx), activityAt); err != nil {
			return Work{}, err
		}
	}
	if !creating && before.Status != after.Status && isOneOf(after.Status, "paused", "done", "cancelled") {
		if err := execution.RecheckMergeWaitScope(ctx, tx, after.ID, ""); err != nil {
			return Work{}, err
		}
	}
	if !creating && (before.Status != after.Status || before.RuntimeBinding != after.RuntimeBinding) {
		if err := rebindWorkArtifacts(ctx, tx, after.ID); err != nil {
			return Work{}, err
		}
	}
	return after, nil
}

func prepareWork(ctx context.Context, tx *sql.Tx, w Work, in workInput) (Work, error) {
	if in.MissionID != nil {
		w.MissionID = strings.TrimSpace(*in.MissionID)
		if w.MissionID != "" {
			var err error
			w.MissionID, err = findID(ctx, tx, "missions", w.MissionID)
			if err != nil {
				return Work{}, err
			}
		}
	}
	if in.ParentID != nil {
		w.ParentID = strings.TrimSpace(*in.ParentID)
		if w.ParentID != "" {
			parent, err := findID(ctx, tx, "work_items", w.ParentID)
			if err != nil {
				return Work{}, err
			}
			var cycles bool
			err = tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(id) AS (VALUES(?) UNION SELECT parent_id FROM work_items JOIN ancestors USING(id) WHERE parent_id IS NOT NULL) SELECT EXISTS(SELECT 1 FROM ancestors WHERE id=?)`, parent, w.ID).Scan(&cycles)
			if err != nil {
				return Work{}, err
			}
			if cycles {
				return Work{}, invalid("parent cannot create a work hierarchy cycle")
			}
			w.ParentID = parent
		}
	}
	for _, field := range []struct{ dest, source *string }{
		{&w.Title, in.Title}, {&w.Outcome, in.Outcome}, {&w.Acceptance, in.Acceptance}, {&w.Status, in.Status},
		{&w.Phase, in.Phase}, {&w.Priority, in.Priority}, {&w.Context, in.Context}, {&w.Continuation, in.Continuation},
		{&w.RuntimeBinding, in.RuntimeBinding}, {&w.CancelReason, in.CancelReason},
	} {
		if field.source != nil {
			*field.dest = *field.source
		}
	}
	for _, field := range []struct{ dest, source *string }{{&w.Health, in.Health}, {&w.HealthReason, in.HealthReason}} {
		if field.source != nil && *field.dest != *field.source {
			w.HealthUpdatedAt = now()
			*field.dest = *field.source
		}
	}
	w.Title, w.Status = strings.TrimSpace(w.Title), strings.TrimSpace(w.Status)
	if w.Title == "" || !isOneOf(w.Status, "backlog", "open", "paused", "done", "cancelled") {
		return Work{}, invalid("title and a valid work status are required")
	}
	return w, nil
}

func sameWork(a, b Work) bool {
	return a.ManualStartedAt == b.ManualStartedAt && a.MissionID == b.MissionID && a.ParentID == b.ParentID && a.Title == b.Title && a.Outcome == b.Outcome &&
		a.Acceptance == b.Acceptance && a.Status == b.Status && a.Phase == b.Phase && a.Priority == b.Priority &&
		a.Context == b.Context && a.Continuation == b.Continuation && a.RuntimeBinding == b.RuntimeBinding &&
		a.Health == b.Health && a.HealthReason == b.HealthReason && a.CancelReason == b.CancelReason
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func rebindWorkArtifacts(ctx context.Context, tx *sql.Tx, workID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM artifacts WHERE management_mode='managed' AND primary_followup_kind='work' AND primary_followup_ref=?`, workID)
	if err != nil {
		return err
	}
	ids, err := collectStrings(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := execution.Rebind(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

func collectStrings(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	items := []string{}
	for rows.Next() {
		var item string
		if err := rows.Scan(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s service) addDependency(w http.ResponseWriter, r *http.Request) {
	var input dependency
	if !platform.Decode(w, r, &input) {
		return
	}
	s.changeDependency(w, r, input, false)
}

func (s service) removeDependency(w http.ResponseWriter, r *http.Request) {
	s.changeDependency(w, r, dependency{Target: r.URL.Query().Get("target")}, true)
}

func (s service) changeDependency(w http.ResponseWriter, r *http.Request, input dependency, remove bool) {
	ctx := r.Context()
	item, err := write(ctx, s.db, func(tx *sql.Tx) (dependency, error) {
		workID, err := findID(ctx, tx, "work_items", chi.URLParam(r, "id"))
		if err != nil {
			return input, err
		}
		input.Target = strings.TrimSpace(input.Target)
		u, err := url.Parse(input.Target)
		if err != nil || !u.IsAbs() {
			input.Target, err = findID(ctx, tx, "work_items", input.Target)
			if err != nil {
				return input, err
			}
		}
		if input.Target == workID {
			return input, invalid("a work item cannot depend on itself")
		}
		var result sql.Result
		if remove {
			result, err = tx.ExecContext(ctx, "DELETE FROM work_dependencies WHERE work_id=? AND target=?", workID, input.Target)
		} else {
			result, err = tx.ExecContext(ctx, `INSERT INTO work_dependencies(work_id,target,note) VALUES(?,?,?) ON CONFLICT(work_id,target) DO UPDATE SET note=excluded.note WHERE note<>excluded.note`, workID, input.Target, input.Note)
		}
		if err != nil {
			return input, err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return input, err
		}
		return input, platform.Activity(ctx, tx, "work.dependency_changed", workID, input.Target)
	})
	respond(w, http.StatusOK, item, err)
}

func readDependencies(ctx context.Context, db queryer, id string) ([]dependency, error) {
	rows, err := db.QueryContext(ctx, "SELECT target,note FROM work_dependencies WHERE work_id=? ORDER BY target", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []dependency{}
	for rows.Next() {
		var item dependency
		if err := rows.Scan(&item.Target, &item.Note); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
