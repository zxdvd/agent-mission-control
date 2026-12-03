package observer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const Migration = `
-- +goose Up
CREATE TABLE observer_discovery (
    source_key TEXT PRIMARY KEY,
    cursor TEXT NOT NULL DEFAULT '',
    checked_at TEXT NOT NULL DEFAULT '',
    queued_at TEXT NOT NULL DEFAULT '',
    last_success_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    failures INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE observer_refresh (
    artifact_id TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE,
    queued_at TEXT NOT NULL DEFAULT '',
    failures INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX observer_refresh_due_idx ON observer_refresh(next_attempt_at);
`

type settings struct {
	watchInterval     time.Duration
	terminalInterval  time.Duration
	discoveryInterval time.Duration
	history           time.Duration
	overlap           time.Duration
}

type source struct {
	transport        string
	provider         string
	adapter          *adapter
	discoveryEnabled bool
	configError      string
}

// A cursor confirms the window and the list facts collected by that version of Discovery.
func (s source) key(window time.Duration) string {
	return s.windowKeyPrefix() + window.String() + "|list-facts=1"
}

func (s source) windowKeyPrefix() string {
	key := "bounded:" + s.provider + ":" + s.adapter.instance() + ":" + s.adapter.user + ":" + strings.Join(s.adapter.projects, ",")
	switch s.adapter.transport {
	case "glab":
		key += ":glab"
	case "ssh":
		key += ":ssh:" + s.adapter.sshAlias
	}
	return key + "|window="
}

type service struct {
	db       *sql.DB
	sources  []source
	settings settings
}

func loadService(db *sql.DB) service {
	return service{
		db:      db,
		sources: []source{loadSource("gitlab"), loadSource("gerrit")},
		settings: settings{
			watchInterval:     envDuration("PMC_SCM_WATCH_INTERVAL", 5*time.Minute),
			terminalInterval:  envDuration("PMC_SCM_TERMINAL_INTERVAL", time.Hour),
			discoveryInterval: envDuration("PMC_SCM_DISCOVERY_INTERVAL", 15*time.Minute),
			history:           platform.SCMActivityWindow(),
			overlap:           envDuration("PMC_SCM_OVERLAP", 2*time.Minute),
		},
	}
}

// WatchesGitLabMR checks the same configured adapter and URL rules as Watch,
// without contacting GitLab or running the CLI.
func WatchesGitLabMR(uri string) bool {
	src := loadSource("gitlab")
	if src.adapter == nil {
		return false
	}
	_, ok := src.adapter.refFromURL(uri)
	return ok
}

// WatchesGerritChange compares the last accepted detail with the active
// instance, transport, account and project scope without a provider request.
func WatchesGerritChange(uri, canonicalKey, project, scope string) bool {
	src := loadSource("gerrit")
	return src.matchesGerritWatch(uri, canonicalKey, project) && scope == src.gerritWatchScope()
}

func (s source) matchesGerritWatch(uri, canonicalKey, project string) bool {
	a := s.adapter
	if a == nil || project == "" || len(a.projects) != 0 && !slices.Contains(a.projects, project) {
		return false
	}
	ref, ok := a.refFromURL(uri)
	return ok && canonicalKey == fmt.Sprintf("gerrit:%s/%d", a.instance(), ref.number) &&
		(ref.project == "" || ref.project == project)
}

func (s source) gerritWatchScope() string {
	// The scope contains no credentials. Include the configured SSH route so
	// evidence obtained under a different route cannot satisfy this arm.
	a := s.adapter
	fields, _ := json.Marshal([]string{a.instance(), a.user, a.transport, a.sshAlias})
	return fmt.Sprintf("%x", sha256.Sum256(fields))
}

func envDuration(name string, fallback time.Duration) time.Duration {
	if value, err := time.ParseDuration(strings.TrimSpace(os.Getenv(name))); err == nil && value > 0 {
		return value
	}
	return fallback
}

func envList(name string) []string {
	return splitList(os.Getenv(name))
}

func splitList(value string) []string {
	var result []string
	for _, entry := range strings.Split(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			result = append(result, entry)
		}
	}
	return result
}

func loadSource(provider string) source {
	prefix := "PMC_" + strings.ToUpper(provider) + "_"
	transport := strings.ToLower(strings.TrimSpace(os.Getenv(prefix + "TRANSPORT")))
	s := source{provider: provider, transport: transport}
	base := strings.TrimSpace(os.Getenv(prefix + "URL"))
	if base == "" {
		if transport != "" && transport != "http" {
			s.configError = "source URL is required for the selected transport"
		}
		return s
	}
	if transport == "" {
		transport = "http"
	}
	s.transport = transport
	account := strings.TrimSpace(os.Getenv(prefix + "USER"))
	cfg := sourceConfig{provider: provider, rawURL: base, user: account, transport: transport,
		projects: envList(prefix + "PROJECTS"), botUsers: envList(prefix + "BOT_USERS")}
	switch transport {
	case "http":
		cfg.token = os.Getenv(prefix + "TOKEN")
	case "glab":
		cfg.executable = strings.TrimSpace(os.Getenv("PMC_GLAB_BIN"))
		cfg.glabExplicitEndpoint = os.Getenv("PMC_GITLAB_EXPLICIT_ENDPOINT") == "true"
	case "ssh":
		cfg.executable = strings.TrimSpace(os.Getenv("PMC_SSH_BIN"))
		cfg.sshAlias = strings.TrimSpace(os.Getenv(prefix + "SSH_ALIAS"))
	}
	a, err := newAdapter(cfg)
	if err != nil {
		s.configError = err.Error()
		return s
	}
	s.adapter = a
	discovery := strings.TrimSpace(os.Getenv(prefix + "DISCOVERY"))
	enabled, _ := strconv.ParseBool(discovery)
	s.discoveryEnabled = account != "" && (discovery == "" || enabled)
	return s
}

func timestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func timeValue(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return timestamp(t)
}

func afterRetry(interval time.Duration, count int, err error) time.Duration {
	delay := max(time.Second, min(interval, time.Minute))
	for remaining := count - 1; remaining > 0 && delay < time.Hour; remaining-- {
		delay *= 2
	}
	delay = min(delay, time.Hour)
	var status *httpStatusError
	if errors.As(err, &status) {
		delay = max(delay, status.retryAfter)
	}
	return delay
}

// Start resumes discovery and watch queues and closes the returned channel on shutdown.
func Start(ctx context.Context, db *sql.DB) <-chan struct{} {
	s := loadService(db)
	done := make(chan struct{})
	configured := false
	for _, src := range s.sources {
		configured = configured || src.adapter != nil
	}
	if !configured {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		var workers sync.WaitGroup
		workers.Go(func() { s.loop(ctx, s.runDiscovery) })
		workers.Go(func() { s.loop(ctx, s.runWatch) })
		workers.Wait()
	}()
	return done
}

func (s service) loop(ctx context.Context, run func(context.Context) error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := run(ctx); err != nil && ctx.Err() == nil {
			slog.Error("observer could not update local state")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type discoveryState struct {
	cursor        string
	checkedAt     string
	queuedAt      string
	lastSuccessAt string
	lastError     string
	failures      int
	nextAttemptAt string
}

func (s service) discoveryState(ctx context.Context, src source) (discoveryState, error) {
	var state discoveryState
	err := s.db.QueryRowContext(ctx, `
		SELECT cursor, checked_at, queued_at, last_success_at, last_error, failures, next_attempt_at
		FROM observer_discovery WHERE source_key = ?`, src.key(s.settings.history)).Scan(
		&state.cursor, &state.checkedAt, &state.queuedAt, &state.lastSuccessAt, &state.lastError, &state.failures, &state.nextAttemptAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return state, err
}

func (s service) runDiscovery(ctx context.Context) error {
	for _, src := range s.sources {
		if src.adapter == nil || src.adapter.user == "" {
			continue
		}
		state, err := s.discoveryState(ctx, src)
		if err != nil {
			return err
		}
		if !src.discoveryEnabled && state.queuedAt == "" || state.nextAttemptAt > timestamp(time.Now()) {
			continue
		}
		if err := s.discover(ctx, src, state); err != nil {
			return err
		}
	}
	return nil
}

func (s service) discover(ctx context.Context, src source, state discoveryState) error {
	started := time.Now()
	cursor, _ := time.Parse(time.RFC3339Nano, state.cursor)
	if !cursor.IsZero() {
		cursor = cursor.Add(-s.settings.overlap)
	}
	items, fetchErr := src.adapter.discover(ctx, cursor, started, s.settings.history)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if fetchErr != nil {
		checked := time.Now()
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO observer_discovery (source_key, checked_at, last_error, failures, next_attempt_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(source_key) DO UPDATE SET checked_at = excluded.checked_at,
			  last_error = excluded.last_error, failures = excluded.failures, next_attempt_at = excluded.next_attempt_at
			WHERE observer_discovery.checked_at <= ? AND observer_discovery.queued_at <= ?`,
			src.key(s.settings.history), timestamp(checked), fetchErr.Error(), state.failures+1,
			timestamp(checked.Add(afterRetry(s.settings.discoveryInterval, state.failures+1, fetchErr))),
			timestamp(started), timestamp(started),
		)
		return err
	}
	for _, item := range items {
		if err := s.registerDiscovered(ctx, src, item, started); err != nil {
			return err
		}
	}
	checked := time.Now()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO observer_discovery (source_key, cursor, checked_at, last_success_at, next_attempt_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(source_key) DO UPDATE SET cursor = excluded.cursor, checked_at = excluded.checked_at,
		  last_success_at = excluded.last_success_at, last_error = '', failures = 0,
		  queued_at = CASE WHEN observer_discovery.queued_at <= excluded.cursor THEN '' ELSE observer_discovery.queued_at END,
		  next_attempt_at = CASE WHEN observer_discovery.queued_at <= excluded.cursor THEN excluded.next_attempt_at ELSE '' END
		WHERE observer_discovery.checked_at <= excluded.cursor`,
		src.key(s.settings.history), timestamp(started), timestamp(checked), timestamp(checked),
		timestamp(checked.Add(s.settings.discoveryInterval)),
	)
	return err
}

func (s service) registerDiscovered(ctx context.Context, src source, item reviewRef, started time.Time) error {
	ctx = platform.WithActor(ctx, "observer:"+src.provider)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	record, err := ledger.RegisterArtifact(ctx, tx, ledger.ArtifactInput{
		Kind: src.adapter.kind(), URI: item.uri, Title: item.title, CanonicalKey: item.key,
		Project: item.project, Account: src.adapter.user, DiscoveryReasons: item.reasons, Repoint: repointRefresh,
	})
	if err != nil {
		return err
	}
	if slices.Contains(item.reasons, "owned") {
		if _, err := tx.ExecContext(ctx, `
			UPDATE artifacts SET snapshot_json=json_set(snapshot_json,'$.discovered_owner_account',?)
			WHERE id=? AND coalesce(json_extract(snapshot_json,'$.discovered_owner_account'),'')<>?`,
			src.adapter.user, record.ID, src.adapter.user,
		); err != nil {
			return err
		}
	}
	if item.updatedAt.IsZero() {
		return tx.Commit()
	}
	if err := ledger.MergeDiscoveryEvidence(ctx, tx, record.ID, ledger.DiscoveryEvidence{
		Merge: item.merge, UpdatedAt: item.mergeUpdatedAt, CreatedAt: item.createdAt,
	}); err != nil {
		return err
	}
	proof := timestamp(item.updatedAt)
	evidence, err := tx.ExecContext(ctx, `
		UPDATE artifacts SET snapshot_json = json_set(snapshot_json, '$.discovered_updated_at', ?)
		WHERE id = ? AND COALESCE(json_extract(snapshot_json, '$.discovered_updated_at'), '') < ?`,
		proof, record.ID, proof,
	)
	if err != nil {
		return err
	}
	advanced, err := evidence.RowsAffected()
	if err != nil {
		return err
	}
	detailTime, _ := time.Parse(time.RFC3339Nano, record.ExternalUpdatedAt)
	cutoff := started.Add(-s.settings.history)
	reopened := item.merge == "open" && !item.mergeUpdatedAt.Before(detailTime) && hasTerminalDetail(record.Snapshot)
	if advanced != 0 && !record.Hidden && !item.updatedAt.Before(detailTime) &&
		(detailTime.Before(cutoff) || reopened) {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO observer_refresh (artifact_id, queued_at) VALUES (?, ?)
			ON CONFLICT(artifact_id) DO UPDATE SET queued_at = excluded.queued_at, next_attempt_at = ''
			WHERE observer_refresh.failures = 0 AND observer_refresh.queued_at < excluded.queued_at`,
			record.ID, timestamp(started),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Carry the most recent accepted request into the surviving canonical artifact.
// Periodic checks are scheduled independently for the surviving record.
func repointRefresh(ctx context.Context, tx *sql.Tx, from, to string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO observer_refresh (artifact_id, queued_at, failures, next_attempt_at)
		SELECT ?, queued_at, failures, next_attempt_at FROM observer_refresh
		WHERE artifact_id = ? AND queued_at <> ''
		ON CONFLICT(artifact_id) DO UPDATE SET queued_at = excluded.queued_at,
		   failures = excluded.failures, next_attempt_at = excluded.next_attempt_at
		WHERE observer_refresh.queued_at < excluded.queued_at`, to, from)
	return err
}

type watchTask struct {
	id       string
	ref      reviewRef
	src      source
	failures int
}

const watchRequestAt = "COALESCE(json_extract(a.snapshot_json, '$.refresh_requested_at'), '')"

const outstandingMergeWait = `s.timing_spec=a.id AND (s.state='active' OR (s.state='completed' AND EXISTS (
	SELECT 1 FROM pending_events p WHERE p.schedule_id=s.id AND p.state IN ('queued','claimed','parked'))))`

// Keep equality predicates for both providers so SQLite can use the partial schedule indexes.
var watchEligibility = `a.observation_supported = 1 AND a.hidden = 0
	AND (` + watchRequestAt + ` <> '' OR
	     ((` + platform.SCMExternalActivitySQL("a") + ` >= julianday(?) OR
	         EXISTS (SELECT 1 FROM schedules s WHERE (s.timing_kind='gitlab_merged' OR s.timing_kind='gerrit_merged') AND ` + outstandingMergeWait + `))
	       AND COALESCE(r.next_attempt_at, '') <= ?))`

// The slower interval requires terminal detail that agrees with the latest lifecycle evidence.
var watchTerminalSQL = `COALESCE((` + platform.SCMDetailMergeSQL("a") + `) IN ('merged','closed','abandoned'), 0)
	AND NOT (` + platform.SCMDetailLifecycleConflictSQL("a") + `)`

func (s service) runWatch(ctx context.Context) error {
	now := time.Now()
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.kind, a.uri, a.canonical_key, COALESCE(r.failures, 0),
		       COALESCE(json_extract(a.snapshot_json, '$.gerrit_patchset_lineage.project'), json_extract(a.snapshot_json, '$.gerrit_project'), ''),
		       COALESCE(json_extract(a.snapshot_json, '$.gerrit_patchset_lineage.branch'), CASE
		         WHEN json_extract(a.snapshot_json, '$.gerrit_watch_key')=a.canonical_key THEN json_extract(a.snapshot_json, '$.branch') END, ''),
		       COALESCE(json_extract(a.snapshot_json, '$.gerrit_patchset_lineage.change_id'), CASE
		         WHEN json_extract(a.snapshot_json, '$.gerrit_watch_key')=a.canonical_key THEN json_extract(a.snapshot_json, '$.change_id') END, '')
		FROM artifacts a LEFT JOIN observer_refresh r ON r.artifact_id = a.id
		WHERE `+watchEligibility+`
		ORDER BY (`+watchRequestAt+` <> '') DESC, `+watchRequestAt+`,
		         (COALESCE(r.queued_at, '') <> '') DESC, COALESCE(r.queued_at, ''), a.checked_at, a.id`,
		timestamp(now.Add(-s.settings.history)), timestamp(now),
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tasks []watchTask
	for len(tasks) < 20 && rows.Next() {
		var id, kind, uri, key, watchedProject, branch, changeID string
		var failures int
		if err := rows.Scan(&id, &kind, &uri, &key, &failures, &watchedProject, &branch, &changeID); err != nil {
			return err
		}
		src, ref, found := s.artifactSource(kind, uri, key)
		if found {
			if src.provider == "gerrit" {
				ref.watchedProject, ref.branch, ref.changeID = watchedProject, branch, changeID
				if !strings.HasPrefix(key, "pending:") {
					ref.key = key
				}
			}
			tasks = append(tasks, watchTask{id, ref, src, failures})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, task := range tasks {
		if err := s.watch(ctx, task); err != nil {
			return err
		}
	}
	return nil
}

func (s service) artifactSource(kind, uri, key string) (source, reviewRef, bool) {
	for _, src := range s.sources {
		a := src.adapter
		if a == nil || a.kind() != kind {
			continue
		}
		canonical, stable := strings.CutPrefix(key, a.provider+":"+a.instance()+"/")
		if parsed, ok := a.refFromURL(uri); ok {
			if stable && a.provider == "gitlab" {
				projectID, number, _ := strings.Cut(canonical, "!")
				if n := reviewNumber(number, "/"); n == parsed.number {
					parsed.projectID = reviewNumber(projectID, "/")
				}
			}
			return src, parsed, true
		}
	}
	return source{}, reviewRef{}, false
}

func (s service) watch(ctx context.Context, task watchTask) error {
	ctx = platform.WithActor(ctx, "observer:"+task.src.provider)
	started := time.Now()
	// Earlier requests in the batch can be slow or merge duplicate identities.
	err := s.db.QueryRowContext(ctx, `SELECT CASE WHEN a.kind='gerrit_change' THEN EXISTS (
		SELECT 1 FROM schedules s WHERE s.timing_kind='gerrit_merged' AND `+outstandingMergeWait+`) ELSE 0 END
		FROM artifacts a LEFT JOIN observer_refresh r ON r.artifact_id = a.id
		WHERE a.id = ? AND `+watchEligibility+`
	`, task.id, timestamp(started.Add(-s.settings.history)), timestamp(started)).Scan(&task.ref.needsGerritMergeEvidence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	snapshot, fetchErr := task.src.adapter.fetch(ctx, task.ref)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	checked := time.Now()
	observation := ledger.Observation{ObservedAt: timestamp(started), CheckedAt: timestamp(checked), Status: "synced", Repoint: repointRefresh}
	if fetchErr == nil && (snapshot.updatedAt.IsZero() || snapshot.updatedAt.After(checked.Add(time.Second))) {
		fetchErr = errors.New("provider did not confirm a valid external update time")
		observation.UnconfirmedActivity = true
	}
	observation.UnconfirmedActivity = observation.UnconfirmedActivity || errors.Is(fetchErr, errInvalidSourceJSON)
	if fetchErr == nil {
		if created := timeValue(snapshot.ref.createdAt); created != "" {
			snapshot.fields["external_created_at"] = created
		}
		var err error
		observation.Snapshot, err = json.Marshal(snapshot.fields)
		if err != nil {
			return err
		}
		observation.CanonicalKey = snapshot.ref.key
		observation.URI = snapshot.ref.uri
		observation.Title = snapshot.ref.title
		observation.Project = snapshot.ref.project
		observation.Account = task.src.adapter.user
		observation.ExternalUpdatedAt = timeValue(snapshot.updatedAt)
		if snapshot.gerritIdentityConfirmed && task.src.matchesGerritWatch(snapshot.ref.uri, snapshot.ref.key, snapshot.ref.project) {
			observation.GerritWatchScope = task.src.gerritWatchScope()
		}
		observation.SuppressContinuation = snapshot.updatedAt.Before(started.Add(-s.settings.history))
	} else {
		observation.Status = "error"
		observation.Error = fetchErr.Error()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	record, err := ledger.Observe(ctx, tx, task.id, observation)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	consumed, err := tx.ExecContext(ctx, `
		UPDATE artifacts SET snapshot_json = json_remove(snapshot_json, '$.refresh_requested_at')
		WHERE id = ? AND json_extract(snapshot_json, '$.refresh_requested_at') <= ?`,
		record.ID, timestamp(started),
	)
	if err != nil {
		return err
	}
	removed, err := consumed.RowsAffected()
	if err != nil {
		return err
	}
	failures := 0
	delay := s.settings.watchInterval
	var terminal bool
	if err := tx.QueryRowContext(ctx, `SELECT `+watchTerminalSQL+` FROM artifacts a WHERE a.id=?`, record.ID).Scan(&terminal); err != nil {
		return err
	}
	if terminal {
		delay = s.settings.terminalInterval
	}
	// An older successful response does not advance the retained check timestamp.
	ignored := fetchErr == nil && record.CheckedAt != observation.CheckedAt
	switch {
	case ignored:
		failures = task.failures
	case fetchErr != nil || record.SyncStatus == "error":
		failures = task.failures + 1
	}
	if failures > 0 {
		delay = afterRetry(delay, failures, fetchErr)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO observer_refresh (artifact_id, failures, next_attempt_at) VALUES (?, ?, ?)
		ON CONFLICT(artifact_id) DO UPDATE SET
		  queued_at = CASE WHEN ? = 0 OR ? <> 0 THEN '' ELSE observer_refresh.queued_at END,
		  failures = excluded.failures,
		  next_attempt_at = CASE WHEN ? AND observer_refresh.next_attempt_at > ?
		    THEN observer_refresh.next_attempt_at ELSE excluded.next_attempt_at END
		WHERE observer_refresh.queued_at <= ?`,
		record.ID, failures, timestamp(checked.Add(delay)), failures, removed, ignored, observation.CheckedAt, observation.ObservedAt,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func hasTerminalDetail(snapshot json.RawMessage) bool {
	var fields struct {
		Merge string `json:"merge"`
	}
	_ = json.Unmarshal(snapshot, &fields)
	return isTerminalMerge(fields.Merge)
}
