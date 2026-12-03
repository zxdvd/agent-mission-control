package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type Artifact struct {
	listSortKey          string
	ID                   string          `json:"id"`
	Kind                 string          `json:"kind"`
	CanonicalKey         string          `json:"canonical_key"`
	URI                  string          `json:"uri"`
	Title                string          `json:"title"`
	ManagementMode       string          `json:"management_mode"`
	PrimaryFollowupRef   string          `json:"primary_followup_ref"`
	PrimaryFollowupKind  string          `json:"primary_followup_kind"`
	RuntimeBinding       string          `json:"runtime_binding"`
	Hidden               bool            `json:"hidden"`
	Revision             int             `json:"revision"`
	Snapshot             json.RawMessage `json:"snapshot"`
	Project              string          `json:"project"`
	Account              string          `json:"account"`
	DiscoveryReasons     []string        `json:"discovery_reasons"`
	ObservationSupported bool            `json:"observation_supported"`
	SyncStatus           string          `json:"sync_status"`
	ObservedAt           string          `json:"observed_at"`
	CheckedAt            string          `json:"checked_at"`
	LastError            string          `json:"last_error"`
	ExternalUpdatedAt    string          `json:"external_updated_at"`
	observationStartedAt string
	CreatedAt            string           `json:"created_at"`
	UpdatedAt            string           `json:"updated_at"`
	Observation          observationInfo  `json:"observation"`
	Labels               []string         `json:"labels"`
	Delivery             artifactDelivery `json:"delivery"`
	Work                 []artifactLink   `json:"work,omitempty"`
}

type observationInfo struct {
	Supported    bool     `json:"supported"`
	Status       string   `json:"status"`
	Capabilities []string `json:"capabilities"`
}

type ArtifactInput struct {
	Kind, URI, Title, CanonicalKey, WorkID, Relation, Project, Account string
	DiscoveryReasons                                                   []string
	ExternalID                                                         string
	Repoint                                                            func(context.Context, *sql.Tx, string, string) error
	Manual                                                             bool
}

type artifactInput struct {
	ID                  string   `json:"id"`
	Kind                string   `json:"kind"`
	URI                 string   `json:"uri"`
	Title               *string  `json:"title"`
	ExternalID          string   `json:"external_id"`
	WorkID              string   `json:"work_id"`
	Relation            string   `json:"relation"`
	Project             *string  `json:"project"`
	Account             *string  `json:"account"`
	ManagementMode      *string  `json:"management_mode"`
	PrimaryFollowupKind *string  `json:"primary_followup_kind"`
	PrimaryFollowupRef  *string  `json:"primary_followup_ref"`
	RuntimeBinding      *string  `json:"runtime_binding"`
	Hidden              *bool    `json:"hidden"`
	ExpectedRevision    *int     `json:"expected_revision"`
	LabelsAdd           []string `json:"labels_add"`
	LabelsRemove        []string `json:"labels_remove"`
}

const artifactColumns = `a.id,a.kind,a.canonical_key,a.uri,a.title,a.management_mode,a.primary_followup_ref,a.primary_followup_kind,
a.runtime_binding,a.hidden,a.revision,a.snapshot_json,a.project,a.account,a.discovery_reasons,a.observation_supported,a.sync_status,
a.observed_at,a.checked_at,a.last_error,a.external_updated_at,a.observation_started_at,a.created_at,a.updated_at`

func scanArtifact(row rowScanner, destinations ...any) (Artifact, error) {
	var a Artifact
	var snapshot, reasons string
	fields := []any{&a.ID, &a.Kind, &a.CanonicalKey, &a.URI, &a.Title, &a.ManagementMode, &a.PrimaryFollowupRef, &a.PrimaryFollowupKind,
		&a.RuntimeBinding, &a.Hidden, &a.Revision, &snapshot, &a.Project, &a.Account, &reasons, &a.ObservationSupported, &a.SyncStatus,
		&a.ObservedAt, &a.CheckedAt, &a.LastError, &a.ExternalUpdatedAt, &a.observationStartedAt, &a.CreatedAt, &a.UpdatedAt}
	if err := row.Scan(append(fields, destinations...)...); err != nil {
		return a, err
	}
	a.Snapshot = json.RawMessage(snapshot)
	if err := json.Unmarshal([]byte(reasons), &a.DiscoveryReasons); err != nil {
		return a, err
	}
	a.Labels = []string{}
	a.Observation = observationInfo{Supported: a.ObservationSupported, Status: a.SyncStatus, Capabilities: []string{}}
	if a.ObservationSupported {
		a.Observation.Capabilities = []string{"revision", "review", "merge"}
		if a.Kind == "gitlab_mr" {
			a.Observation.Capabilities = append(a.Observation.Capabilities, "ci")
		}
	}
	return a, nil
}

func GetArtifact(ctx context.Context, db *sql.DB, id string) (Artifact, error) {
	a, err := getArtifact(ctx, db, id)
	if err != nil && asProblem(err).Status == http.StatusNotFound {
		return Artifact{}, sql.ErrNoRows
	}
	return a, err
}

func getArtifact(ctx context.Context, db queryer, id string) (Artifact, error) {
	id, err := artifactID(ctx, db, id)
	if err != nil {
		return Artifact{}, err
	}
	return scanArtifact(db.QueryRowContext(ctx, "SELECT "+artifactColumns+" FROM artifacts a WHERE id=?", id))
}

func artifactID(ctx context.Context, db queryer, id string) (string, error) {
	var match string
	err := db.QueryRowContext(ctx, `SELECT id FROM artifacts WHERE id=? UNION ALL SELECT artifact_id FROM artifact_redirects WHERE id=? LIMIT 1`, id, id).Scan(&match)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return match, err
	}
	if len(id) < 5 {
		return "", missing("artifact not found")
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM artifacts WHERE substr(id,1,length(?))=? UNION
		SELECT artifact_id FROM artifact_redirects WHERE substr(id,1,length(?))=? LIMIT 2`, id, id, id, id)
	if err != nil {
		return "", err
	}
	matches, err := collectStrings(rows)
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", missing("artifact not found")
	default:
		return "", conflict("artifact ID prefix matches multiple records")
	}
}

var gitLabPath = regexp.MustCompile(`^/(.+?)/(?:-/)?merge_requests/([0-9]+)(?:/(?:diffs|commits|pipelines|changes))?/?$`)
var gerritPath = regexp.MustCompile(`^((?:/[^/]+)*?)/c/(?:(.+?)/\+/)?([0-9]+)(?:/[0-9]+)?(?:/.*)?$`)

func identity(in ArtifactInput) (uri, kind, key, project string, err error) {
	u, parseErr := url.Parse(strings.TrimSpace(in.URI))
	if parseErr != nil || !u.IsAbs() || u.User != nil {
		return "", "", "", "", invalid("artifact URI must be absolute and contain no credentials")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme == "http" || u.Scheme == "https") && u.Host == "" {
		return "", "", "", "", invalid("HTTP artifact URI requires a hostname")
	}
	if u.Host != "" {
		host, port := strings.ToLower(u.Hostname()), u.Port()
		if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
			port = ""
		}
		u.Host = host
		if port != "" {
			u.Host = net.JoinHostPort(host, port)
		} else if strings.Contains(host, ":") {
			u.Host = "[" + host + "]"
		}
	}
	kind, project = strings.TrimSpace(in.Kind), strings.TrimSpace(in.Project)
	if u.Scheme == "http" || u.Scheme == "https" {
		gitLabMatch := gitLabPath.FindStringSubmatch(u.Path)
		gerritMatch := gerritPath.FindStringSubmatch(u.Path)
		var gerritPrefix string
		classic := false
		if gerritMatch == nil && strings.HasPrefix(u.Fragment, "/c/") {
			fragment, _, _ := strings.Cut(u.Fragment, "?")
			fragment, _, _ = strings.Cut(fragment, "#")
			if match := gerritPath.FindStringSubmatch(fragment); match != nil && match[1] == "" {
				gerritMatch, classic = match, true
				u.Fragment, u.RawFragment = fragment, ""
				gerritPrefix = strings.TrimRight(u.Path, "/")
			}
		}
		var inferred, number, pathProject string
		switch {
		case gitLabMatch != nil:
			inferred, pathProject, number = "gitlab_mr", gitLabMatch[1], gitLabMatch[2]
			u.Path = "/" + pathProject + "/-/merge_requests/" + normalizeNumber(number)
		case gerritMatch != nil:
			inferred, pathProject, number = "gerrit_change", gerritMatch[2], gerritMatch[3]
			if !classic {
				gerritPrefix = gerritMatch[1]
			}
		}
		if inferred != "" {
			if normalizeNumber(number) == "0" {
				return "", "", "", "", invalid("SCM artifact number must be positive")
			}
			if kind != "" && kind != inferred {
				return "", "", "", "", invalid("artifact kind disagrees with its SCM URL")
			}
			kind = inferred
			if project == "" {
				project = pathProject
			}
			u.RawQuery, u.ForceQuery = "", false
			if !classic {
				u.Fragment, u.RawFragment = "", ""
			}
			if kind == "gerrit_change" {
				instancePath := (&url.URL{Path: gerritPrefix}).EscapedPath()
				key = "pending:" + kind + ":" + u.Scheme + "://" + u.Host + instancePath + "/" + normalizeNumber(number)
			} else {
				u.RawPath = ""
				key = "pending:" + kind + ":" + u.String()
			}
		}
	}
	if kind == "" {
		kind = "link"
	}
	if key == "" {
		if isSCM(kind) {
			return "", "", "", "", invalid("SCM artifacts require a recognized merge request or change URL")
		}
		key = kind + ":" + u.String()
		if id := strings.TrimSpace(in.ExternalID); id != "" {
			key = "external:" + kind + ":" + u.Host + ":" + id
		}
	}
	return u.String(), kind, key, project, nil
}

func normalizeNumber(value string) string {
	if result := strings.TrimLeft(value, "0"); result != "" {
		return result
	}
	return "0"
}

func isSCM(kind string) bool { return kind == "gitlab_mr" || kind == "gerrit_change" }

func lookupKey(ctx context.Context, tx queryer, key string) (string, error) {
	if key == "" {
		return "", nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM artifacts WHERE canonical_key=? UNION ALL SELECT artifact_id FROM artifact_aliases WHERE key=? LIMIT 1`, key, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ResolveArtifactURI resolves a known locator without discovering or creating a record.
func ResolveArtifactURI(ctx context.Context, db queryer, raw string) (string, error) {
	uri, _, key, _, err := identity(ArtifactInput{URI: raw})
	if err != nil {
		return "", sql.ErrNoRows
	}
	id, err := lookupKey(ctx, db, key)
	if err != nil || id != "" {
		return id, err
	}
	err = db.QueryRowContext(ctx, `SELECT min(id) FROM artifacts WHERE uri=? HAVING count(*)=1`, uri).Scan(&id)
	return id, err
}

func RegisterArtifact(ctx context.Context, tx *sql.Tx, input ArtifactInput) (Artifact, error) {
	a, _, err := registerArtifact(ctx, tx, input, false)
	return a, err
}

func registerArtifact(ctx context.Context, tx *sql.Tx, in ArtifactInput, observeNewLink bool) (Artifact, bool, error) {
	uri, kind, key, project, err := identity(in)
	if err != nil {
		return Artifact{}, false, err
	}
	id, err := lookupKey(ctx, tx, key)
	if err != nil {
		return Artifact{}, false, err
	}
	if id != "" && in.CanonicalKey != "" {
		current, err := getArtifact(ctx, tx, id)
		if err != nil {
			return Artifact{}, false, err
		}
		if current.CanonicalKey != in.CanonicalKey && !strings.HasPrefix(current.CanonicalKey, "pending:") {
			// A project path can be reused by a different external object.
			id = ""
		}
	}
	authoritativeID, err := lookupKey(ctx, tx, in.CanonicalKey)
	if err != nil {
		return Artifact{}, false, err
	}
	if authoritativeID != "" && id != "" && authoritativeID != id {
		if err := mergeArtifacts(ctx, tx, id, authoritativeID, in.Repoint); err != nil {
			return Artifact{}, false, err
		}
	}
	if authoritativeID != "" {
		id = authoritativeID
	}
	created := id == ""
	reasons := unionLabels(nil, in.DiscoveryReasons)
	if in.Manual {
		reasons = unionLabels(reasons, []string{"manual"})
	}
	title := strings.TrimSpace(in.Title)
	if created {
		id = platform.ID("A")
		if title == "" {
			title = uri
		}
		status := "unsupported"
		if isSCM(kind) {
			status = "pending_initial_sync"
		}
		canonical := key
		if in.CanonicalKey != "" {
			canonical = in.CanonicalKey
		}
		stamp := now()
		snapshot := "{}"
		if observeNewLink && isSCM(kind) {
			snapshot = jsonValue(map[string]string{"refresh_requested_at": stamp})
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifacts(id,kind,canonical_key,uri,title,project,account,discovery_reasons,observation_supported,sync_status,snapshot_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, kind, canonical, uri, title, project, in.Account, jsonValue(reasons), isSCM(kind), status, snapshot, stamp, stamp); err != nil {
			return Artifact{}, false, err
		}
		if err := platform.Activity(ctx, tx, "artifact.registered", id, title); err != nil {
			return Artifact{}, false, err
		}
	} else {
		current, err := getArtifact(ctx, tx, id)
		if err != nil {
			return Artifact{}, false, err
		}
		if in.CanonicalKey != "" && current.CanonicalKey != in.CanonicalKey && strings.HasPrefix(current.CanonicalKey, "pending:") {
			if _, err := tx.ExecContext(ctx, "UPDATE artifacts SET canonical_key=? WHERE id=?", in.CanonicalKey, id); err != nil {
				return Artifact{}, false, err
			}
		}
		reasons = unionLabels(reasons, current.DiscoveryReasons)
		if !slices.Equal(current.DiscoveryReasons, reasons) {
			if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET discovery_reasons=? WHERE id=?`, jsonValue(reasons), id); err != nil {
				return Artifact{}, false, err
			}
		}
		if in.Manual && (current.Hidden || (title != "" && title != current.Title)) {
			if title == "" {
				title = current.Title
			}
			if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET title=?,hidden=0,revision=revision+1,updated_at=? WHERE id=?`, title, now(), id); err != nil {
				return Artifact{}, false, err
			}
			if current.Hidden {
				if err := execution.Rebind(ctx, tx, id); err != nil {
					return Artifact{}, false, err
				}
			}
			if err := platform.Activity(ctx, tx, "artifact.updated", id, title); err != nil {
				return Artifact{}, false, err
			}
		}
	}
	alias := `INSERT INTO artifact_aliases(key,artifact_id) VALUES(?,?) ON CONFLICT(key) DO NOTHING`
	if in.CanonicalKey != "" {
		alias = `INSERT INTO artifact_aliases(key,artifact_id) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET artifact_id=excluded.artifact_id`
	}
	if _, err := tx.ExecContext(ctx, alias, key, id); err != nil {
		return Artifact{}, false, err
	}
	if in.WorkID != "" {
		if err := changeLink(ctx, tx, in.WorkID, id, in.Relation, "", false); err != nil {
			return Artifact{}, false, err
		}
	}
	a, err := getArtifact(ctx, tx, id)
	return a, created, err
}

func unionLabels(a, b []string) []string {
	combined := make([]string, 0, len(a)+len(b))
	for _, value := range append(slices.Clone(a), b...) {
		if value := strings.TrimSpace(value); value != "" {
			combined = append(combined, value)
		}
	}
	slices.Sort(combined)
	return slices.Compact(combined)
}

func jsonValue(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "null"
	}
	return string(raw)
}

func value(ptr *string) string {
	if ptr == nil {
		return ""
	}
	return *ptr
}

func (s service) addArtifact(w http.ResponseWriter, r *http.Request) {
	var in artifactInput
	if !platform.Decode(w, r, &in) {
		return
	}
	a, created, err := s.saveArtifact(r, "", in, true)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	respond(w, status, a, err)
}

func (s service) updateArtifact(w http.ResponseWriter, r *http.Request) {
	var in artifactInput
	if !platform.Decode(w, r, &in) {
		return
	}
	a, _, err := s.saveArtifact(r, chi.URLParam(r, "id"), in, false)
	respond(w, http.StatusOK, a, err)
}

func (s service) bulkArtifacts(w http.ResponseWriter, r *http.Request) {
	bulk(w, r, func(raw json.RawMessage) (any, error) {
		var in artifactInput
		if err := strictJSON(raw, &in); err != nil {
			return nil, err
		}
		a, _, err := s.saveArtifact(r, in.ID, in, false)
		return a, err
	})
}

func (s service) executionRef(r *http.Request) (execution.Run, error) {
	token := r.Header.Get(execution.Header)
	if token == "" {
		return execution.Run{}, nil
	}
	run, err := execution.Resolve(r.Context(), s.db, token)
	if err == nil {
		return run, nil
	}
	code, message := "invalid_execution_context", "execution context is invalid"
	if errors.Is(err, execution.ErrStaleExecutionContext) {
		code, message = "stale_execution_context", "execution context is no longer active"
	}
	return execution.Run{}, &problem{Status: http.StatusConflict, Code: code, Message: message}
}

func (s service) executionWork(r *http.Request, run execution.Run) (string, error) {
	switch run.TargetKind {
	case "work":
		return run.Target, nil
	case "artifact":
		a, err := getArtifact(r.Context(), s.db, run.Target)
		if err != nil {
			return "", err
		}
		if a.PrimaryFollowupKind == "work" {
			return a.PrimaryFollowupRef, nil
		}
	}
	return "", nil
}

func (s service) saveArtifact(r *http.Request, id string, in artifactInput, observeNewLink bool) (Artifact, bool, error) {
	ctx := r.Context()
	if id == "" {
		run, err := s.executionRef(r)
		if err != nil {
			return Artifact{}, false, err
		}
		if run.ID != "" {
			ctx = platform.WithActor(ctx, run.ID)
		}
		if in.WorkID == "" {
			in.WorkID, err = s.executionWork(r, run)
			if err != nil {
				return Artifact{}, false, err
			}
		}
	}
	var created bool
	a, err := write(ctx, s.db, func(tx *sql.Tx) (Artifact, error) {
		var current Artifact
		var err error
		if id == "" {
			current, created, err = registerArtifact(ctx, tx, ArtifactInput{Kind: in.Kind, URI: in.URI, Title: value(in.Title),
				WorkID: in.WorkID, Relation: in.Relation, Project: value(in.Project), Account: value(in.Account), ExternalID: in.ExternalID, Manual: true}, observeNewLink)
		} else {
			if in.URI != "" || in.Kind != "" || in.ExternalID != "" {
				return Artifact{}, invalid("artifact identity cannot be edited")
			}
			current, err = getArtifact(ctx, tx, id)
		}
		if err != nil {
			return Artifact{}, err
		}
		if in.ExpectedRevision != nil && *in.ExpectedRevision != current.Revision {
			return Artifact{}, staleRevision(current.ID, current.Revision)
		}
		if id != "" && in.WorkID != "" {
			if err := changeLink(ctx, tx, in.WorkID, current.ID, in.Relation, "", false); err != nil {
				return Artifact{}, err
			}
		}
		if id == "" {
			in.Title = nil
		}
		current, err = patchArtifact(ctx, tx, current, in)
		if err != nil {
			return Artifact{}, err
		}
		if err := artDelivery(ctx, tx, &current, "production"); err != nil {
			return Artifact{}, err
		}
		return current, nil
	})
	return a, created, err
}

func patchArtifact(ctx context.Context, tx *sql.Tx, before Artifact, in artifactInput) (Artifact, error) {
	after := before
	for _, field := range []struct{ dest, source *string }{
		{&after.Title, in.Title}, {&after.Project, in.Project}, {&after.Account, in.Account},
		{&after.ManagementMode, in.ManagementMode}, {&after.PrimaryFollowupKind, in.PrimaryFollowupKind},
		{&after.PrimaryFollowupRef, in.PrimaryFollowupRef}, {&after.RuntimeBinding, in.RuntimeBinding},
	} {
		if field.source != nil {
			*field.dest = strings.TrimSpace(*field.source)
		}
	}
	if in.Hidden != nil {
		after.Hidden = *in.Hidden
	}
	if after.Title == "" || !isOneOf(after.ManagementMode, "tracked", "managed") {
		return Artifact{}, invalid("title and a valid management mode are required")
	}
	if after.ManagementMode == "tracked" {
		after.PrimaryFollowupKind, after.PrimaryFollowupRef = "", ""
	} else {
		if after.PrimaryFollowupKind == "" && after.PrimaryFollowupRef == "" {
			return Artifact{}, invalid("managed artifacts require an explicit primary follow-up target")
		}
		if after.PrimaryFollowupRef == "self" || (after.PrimaryFollowupRef == "" && after.PrimaryFollowupKind == "artifact") {
			after.PrimaryFollowupKind, after.PrimaryFollowupRef = "artifact", after.ID
		}
		if after.PrimaryFollowupKind == "" && after.PrimaryFollowupRef != "" {
			after.PrimaryFollowupKind = "work"
			if strings.HasPrefix(after.PrimaryFollowupRef, "A-") || strings.HasPrefix(after.PrimaryFollowupRef, "A_") || after.PrimaryFollowupRef == after.ID {
				after.PrimaryFollowupKind = "artifact"
			}
		}
		switch after.PrimaryFollowupKind {
		case "work":
			id, err := findID(ctx, tx, "work_items", after.PrimaryFollowupRef)
			if err != nil {
				return Artifact{}, err
			}
			after.PrimaryFollowupRef = id
		case "artifact":
			id, err := artifactID(ctx, tx, after.PrimaryFollowupRef)
			if err != nil {
				return Artifact{}, err
			}
			if id != after.ID {
				return Artifact{}, invalid("artifact follow-up must target itself or a work item")
			}
			after.PrimaryFollowupRef = id
		default:
			return Artifact{}, invalid("primary_followup_kind must be artifact or work")
		}
	}
	changedLabels, err := patchLabels(ctx, tx, after.ID, in.LabelsAdd, in.LabelsRemove)
	if err != nil {
		return Artifact{}, err
	}
	routingChanged := before.ManagementMode != after.ManagementMode || before.Hidden != after.Hidden ||
		before.PrimaryFollowupRef != after.PrimaryFollowupRef || before.PrimaryFollowupKind != after.PrimaryFollowupKind || before.RuntimeBinding != after.RuntimeBinding
	if changedLabels || routingChanged || before.Title != after.Title || before.Project != after.Project || before.Account != after.Account {
		after.Revision, after.UpdatedAt = before.Revision+1, now()
		if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET title=?,project=?,account=?,management_mode=?,primary_followup_kind=?,primary_followup_ref=?,runtime_binding=?,hidden=?,revision=?,updated_at=? WHERE id=?`,
			after.Title, after.Project, after.Account, after.ManagementMode, after.PrimaryFollowupKind, after.PrimaryFollowupRef, after.RuntimeBinding, after.Hidden, after.Revision, after.UpdatedAt, after.ID); err != nil {
			return Artifact{}, err
		}
		if routingChanged {
			if err := execution.Rebind(ctx, tx, after.ID); err != nil {
				return Artifact{}, err
			}
		}
		if err := platform.Activity(ctx, tx, "artifact.updated", after.ID, after.Title); err != nil {
			return Artifact{}, err
		}
	}
	after.Labels, err = labels(ctx, tx, after.ID)
	return after, err
}

func patchLabels(ctx context.Context, tx *sql.Tx, id string, add, remove []string) (bool, error) {
	changed := false
	for _, change := range []struct {
		query string
		names []string
	}{
		{`INSERT OR IGNORE INTO artifact_labels(artifact_id,label) VALUES(?,?)`, add},
		{`DELETE FROM artifact_labels WHERE artifact_id=? AND label=?`, remove},
	} {
		for _, label := range unionLabels(nil, change.names) {
			if len(label) > 100 {
				return false, invalid("labels must be at most 100 bytes")
			}
			result, err := tx.ExecContext(ctx, change.query, id, label)
			if err != nil {
				return false, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return false, err
			}
			changed = changed || n > 0
		}
	}
	return changed, nil
}

func labels(ctx context.Context, db queryer, id string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT label FROM artifact_labels WHERE artifact_id=? ORDER BY label`, id)
	if err != nil {
		return nil, err
	}
	return collectStrings(rows)
}

func changeLink(ctx context.Context, tx *sql.Tx, workID, artifact, relation, note string, remove bool) error {
	if relation == "" {
		relation = "produces"
	}
	if !isOneOf(relation, "produces", "related", "reference", "covers") {
		return invalid("invalid artifact relationship")
	}
	workID, err := findID(ctx, tx, "work_items", workID)
	if err != nil {
		return err
	}
	id, err := artifactID(ctx, tx, artifact)
	if err != nil {
		return err
	}
	var result sql.Result
	if remove {
		result, err = tx.ExecContext(ctx, `DELETE FROM artifact_links WHERE work_id=? AND artifact_id=? AND relation=?`, workID, id, relation)
	} else {
		result, err = tx.ExecContext(ctx, `INSERT INTO artifact_links(work_id,artifact_id,relation,note) VALUES(?,?,?,?)
			ON CONFLICT(work_id,artifact_id,relation) DO UPDATE SET note=excluded.note WHERE excluded.note<>'' AND note<>excluded.note`, workID, id, relation, note)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if remove {
		if err := execution.RecheckMergeWaitScope(ctx, tx, workID, id); err != nil {
			return err
		}
	}
	return platform.Activity(ctx, tx, "work.artifact_changed", workID, relation+" "+id)
}

func (s service) linkArtifact(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Relation string `json:"relation"`
		Note     string `json:"note"`
	}
	if !platform.Decode(w, r, &in) {
		return
	}
	s.editLink(w, r, in.Relation, in.Note, false)
}

func (s service) unlinkArtifact(w http.ResponseWriter, r *http.Request) {
	s.editLink(w, r, r.URL.Query().Get("relation"), "", true)
}

func (s service) editLink(w http.ResponseWriter, r *http.Request, relation, note string, remove bool) {
	ctx := r.Context()
	_, err := write(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, changeLink(ctx, tx, chi.URLParam(r, "id"), chi.URLParam(r, "artifactID"), relation, note, remove)
	})
	respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func readLinks(ctx context.Context, db queryer, work, artifact string) ([]artifactLink, error) {
	query := `SELECT l.work_id,l.artifact_id,l.relation,l.note,a.title,a.kind,a.uri FROM artifact_links l JOIN artifacts a ON l.artifact_id=a.id WHERE l.work_id=? ORDER BY l.relation,l.artifact_id`
	id := work
	if artifact != "" {
		query = `SELECT l.work_id,l.artifact_id,l.relation,l.note,w.title,'','' FROM artifact_links l JOIN work_items w ON l.work_id=w.id WHERE l.artifact_id=? ORDER BY l.relation,l.work_id`
		id = artifact
	}
	rows, err := db.QueryContext(ctx, query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []artifactLink{}
	for rows.Next() {
		var item artifactLink
		if err := rows.Scan(&item.WorkID, &item.ArtifactID, &item.Relation, &item.Note, &item.Title, &item.Kind, &item.URI); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
