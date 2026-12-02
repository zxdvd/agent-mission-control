package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type subject struct {
	URI          string `json:"uri"`
	Revision     string `json:"revision"`
	BaseRevision string `json:"base_revision"`
	Scope        string `json:"scope"`
}

type Verification struct {
	ID                string          `json:"id"`
	Target            string          `json:"target,omitempty"`
	TargetRefs        []string        `json:"target_refs"`
	Kind              string          `json:"kind"`
	SourceWork        string          `json:"source_work"`
	Subject           subject         `json:"subject"`
	Reviewer          json.RawMessage `json:"reviewer"`
	Independence      string          `json:"independence"`
	Verdict           string          `json:"verdict"`
	Summary           string          `json:"summary"`
	Findings          json.RawMessage `json:"findings"`
	Evidence          json.RawMessage `json:"evidence"`
	EvidenceRefs      []string        `json:"evidence_refs"`
	Details           json.RawMessage `json:"details"`
	Environment       string          `json:"environment"`
	ObservedAt        string          `json:"observed_at"`
	Supersedes        string          `json:"supersedes"`
	RequestID         string          `json:"request_id,omitempty"`
	CreatedAt         string          `json:"created_at"`
	Applicability     string          `json:"applicability,omitempty"`
	subjectArtifactID string
}

type verificationInput struct {
	Target       string          `json:"target"`
	TargetKind   string          `json:"target_kind"`
	TargetRefs   []string        `json:"target_refs"`
	Kind         string          `json:"kind"`
	SourceWork   string          `json:"source_work"`
	Subject      subject         `json:"subject"`
	Reviewer     json.RawMessage `json:"reviewer"`
	Independence string          `json:"independence"`
	Verdict      string          `json:"verdict"`
	Summary      string          `json:"summary"`
	Findings     json.RawMessage `json:"findings"`
	Evidence     json.RawMessage `json:"evidence"`
	EvidenceRefs []string        `json:"evidence_refs"`
	Details      json.RawMessage `json:"details"`
	Environment  string          `json:"environment"`
	ObservedAt   string          `json:"observed_at"`
	Supersedes   string          `json:"supersedes"`
	RequestID    string          `json:"request_id"`
}

type targetRef struct{ kind, id string }

const verificationColumns = `v.id,v.kind,v.source_work,v.subject_uri,v.subject_artifact_id,v.subject_revision,v.base_revision,v.scope,v.reviewer_json,v.independence,v.verdict,v.summary,
v.findings_json,v.evidence_json,v.evidence_refs_json,v.details_json,v.environment,v.observed_at,COALESCE(v.supersedes,''),COALESCE(v.request_id,''),v.created_at`

func scanVerification(row rowScanner) (Verification, error) {
	var v Verification
	var reviewer, findings, evidence, refs, details string
	err := row.Scan(&v.ID, &v.Kind, &v.SourceWork, &v.Subject.URI, &v.subjectArtifactID, &v.Subject.Revision, &v.Subject.BaseRevision, &v.Subject.Scope, &reviewer,
		&v.Independence, &v.Verdict, &v.Summary, &findings, &evidence, &refs, &details, &v.Environment, &v.ObservedAt, &v.Supersedes, &v.RequestID, &v.CreatedAt)
	if err != nil {
		return v, err
	}
	v.Reviewer, v.Findings, v.Evidence, v.Details = json.RawMessage(reviewer), json.RawMessage(findings), json.RawMessage(evidence), json.RawMessage(details)
	if err := json.Unmarshal([]byte(refs), &v.EvidenceRefs); err != nil {
		return v, err
	}
	return v, nil
}

func getVerification(ctx context.Context, db queryer, id string) (Verification, error) {
	id, err := findID(ctx, db, "verifications", id)
	if err != nil {
		return Verification{}, err
	}
	v, err := scanVerification(db.QueryRowContext(ctx, "SELECT "+verificationColumns+" FROM verifications v WHERE id=?", id))
	if err != nil {
		return Verification{}, err
	}
	if err := attachTargets(ctx, db, &v); err != nil {
		return Verification{}, err
	}
	return v, nil
}

func attachTargets(ctx context.Context, db queryer, v *Verification) error {
	rows, err := db.QueryContext(ctx, "SELECT target_id FROM verification_targets WHERE verification_id=? ORDER BY target_id", v.ID)
	if err != nil {
		return err
	}
	v.TargetRefs, err = collectStrings(rows)
	if len(v.TargetRefs) == 1 {
		v.Target = v.TargetRefs[0]
	}
	return err
}

func resolveTarget(ctx context.Context, db queryer, kind, id string) (targetRef, error) {
	if kind == "" && len(id) > 0 {
		// Short IDs preserve the object prefix.
		switch id[0] {
		case 'A', 'a':
			kind = "artifact"
		case 'W', 'w':
			kind = "work"
		}
	}
	switch kind {
	case "artifact":
		found, err := artifactID(ctx, db, id)
		return targetRef{kind, found}, err
	case "work":
		found, err := findID(ctx, db, "work_items", id)
		return targetRef{kind, found}, err
	default:
		return targetRef{}, invalid("verification targets must be a work item or artifact")
	}
}

func (s service) listVerifications(w http.ResponseWriter, r *http.Request) {
	p, err := page(r)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	query := "SELECT " + verificationColumns + " FROM verifications v WHERE 1=1"
	var args []any
	var target targetRef
	if id := q.Get("target"); id != "" {
		target, err = resolveTarget(ctx, s.db, q.Get("target_kind"), id)
		if err != nil {
			respond(w, 0, nil, err)
			return
		}
		query += ` AND EXISTS(SELECT 1 FROM verification_targets t WHERE t.verification_id=v.id AND t.target_kind=? AND t.target_id=?)`
		args = append(args, target.kind, target.id)
	}
	for _, field := range []struct{ key, column string }{
		{"kind", "kind"}, {"scope", "scope"}, {"verdict", "verdict"}, {"environment", "environment"},
		{"revision", "subject_revision"}, {"base_revision", "base_revision"}, {"source_work", "source_work"}, {"independence", "independence"},
	} {
		if value := q.Get(field.key); value != "" {
			query += " AND v." + field.column + "=?"
			args = append(args, value)
		}
	}
	if term := q.Get("q"); term != "" {
		query += " AND instr(lower(v.summary || ' ' || v.subject_uri || ' ' || v.id),lower(?))>0"
		args = append(args, term)
	}
	if p.id != "" {
		query += " AND (v.observed_at,v.id)<(?,?)"
		args = append(args, p.time, p.id)
	}
	query += " ORDER BY v.observed_at DESC,v.id DESC LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, p.limit+1)...)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	items := []Verification{}
	for rows.Next() {
		v, err := scanVerification(rows)
		if err != nil {
			rows.Close()
			respond(w, 0, nil, err)
			return
		}
		items = append(items, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		respond(w, 0, nil, err)
		return
	}
	result := paginate(items, p, func(v Verification) (string, string) { return v.ObservedAt, v.ID })
	for i := range result.Items {
		if err := attachTargets(ctx, s.db, &result.Items[i]); err != nil {
			respond(w, 0, nil, err)
			return
		}
		if err := verifyApplicability(ctx, s.db, &result.Items[i], target); err != nil {
			respond(w, 0, nil, err)
			return
		}
	}
	respond(w, http.StatusOK, result, nil)
}

func verifyApplicability(ctx context.Context, db queryer, v *Verification, t targetRef) error {
	if v.Kind == "deployment" {
		return nil
	}
	if t.kind == "" && v.Target != "" && (strings.HasPrefix(v.Target, "A_") || strings.HasPrefix(v.Target, "A-")) {
		t = targetRef{"artifact", v.Target}
	}
	if t.kind != "artifact" {
		return nil
	}
	a, err := getArtifact(ctx, db, t.id)
	if err != nil {
		return err
	}
	snapshot, err := readSnapshot(a.Snapshot)
	if err != nil {
		return err
	}
	var superseded bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM verifications s JOIN verification_targets st ON st.verification_id=s.id
		WHERE s.supersedes=? AND st.target_kind='artifact' AND st.target_id=?)`, v.ID, t.id).Scan(&superseded)
	if err != nil {
		return err
	}
	if v.Kind == "production_check" && !superseded && v.Subject.URI != "" {
		v.Applicability, err = observationSubjectApplicability(ctx, db, a, v.Subject)
		if err != nil || v.Applicability != "" {
			return err
		}
	}
	head, base := snapshotString(snapshot, "revision"), snapshotString(snapshot, "base_revision")
	switch {
	case v.Kind == "independent_review" && v.subjectArtifactID != t.id:
		v.Applicability = "different_subject"
	case superseded:
		v.Applicability = "superseded"
	case head == "" || v.Subject.Revision == "":
		v.Applicability = "unknown"
	case head != v.Subject.Revision || (base != "" && v.Subject.BaseRevision != "" && base != v.Subject.BaseRevision):
		v.Applicability = "historical"
	case v.Kind == "production_check" && v.Subject.Scope != "" && (v.Subject.BaseRevision == "" || base == v.Subject.BaseRevision):
		// Runtime observations can identify a version without describing its diff base.
		v.Applicability = "current"
	case v.Subject.Scope == "" || base != v.Subject.BaseRevision || (a.Kind == "gitlab_mr" && base == "") ||
		(v.Kind == "independent_review" && isSCM(a.Kind) && v.Subject.Scope != "full_diff"):
		v.Applicability = "partial"
	default:
		v.Applicability = "current"
	}
	return nil
}

func observationSubjectApplicability(ctx context.Context, db queryer, artifact Artifact, observed subject) (string, error) {
	uri, kind, _, _, err := identity(ArtifactInput{URI: observed.URI})
	if err != nil {
		return "unknown", nil
	}
	if subjectMatchesArtifact(artifact, uri, observed.Revision) {
		return "", nil
	}
	if !isSCM(kind) {
		return "unknown", nil
	}
	id, err := ResolveArtifactURI(ctx, db, observed.URI)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && id != artifact.ID) {
		return "different_subject", nil
	}
	return "", err
}

func (s service) verificationDetail(w http.ResponseWriter, r *http.Request) {
	v, err := getVerification(r.Context(), s.db, chi.URLParam(r, "id"))
	if err == nil {
		err = verifyApplicability(r.Context(), s.db, &v, targetRef{})
	}
	respond(w, http.StatusOK, v, err)
}

func (s service) createVerification(w http.ResponseWriter, r *http.Request) {
	var in verificationInput
	if !platform.Decode(w, r, &in) {
		return
	}
	if in.RequestID == "" {
		in.RequestID = r.Header.Get("Idempotency-Key")
	}
	v, created, err := s.saveVerification(r, in)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	respond(w, status, v, err)
}

func (s service) bulkVerifications(w http.ResponseWriter, r *http.Request) {
	bulk(w, r, func(raw json.RawMessage) (any, error) {
		var in verificationInput
		if err := strictJSON(raw, &in); err != nil {
			return nil, err
		}
		v, _, err := s.saveVerification(r, in)
		return v, err
	})
}

func (s service) saveVerification(r *http.Request, in verificationInput) (Verification, bool, error) {
	ctx := r.Context()
	run, err := s.executionRef(r)
	if err != nil {
		return Verification{}, false, err
	}
	if run.ID != "" {
		ctx = platform.WithActor(ctx, run.ID)
	}
	if in.Target == "" && len(in.TargetRefs) == 0 && isOneOf(run.TargetKind, "work", "artifact") {
		in.TargetKind, in.Target = run.TargetKind, run.Target
	}
	if err := normalizeVerification(&in); err != nil {
		return Verification{}, false, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(jsonValue(in))))
	created := false
	v, err := write(ctx, s.db, func(tx *sql.Tx) (Verification, error) {
		if in.RequestID != "" {
			var id, existing string
			err := tx.QueryRowContext(ctx, "SELECT id,fingerprint FROM verifications WHERE request_id=?", in.RequestID).Scan(&id, &existing)
			if err == nil {
				if existing != fingerprint {
					return Verification{}, conflict("request_id already belongs to different verification evidence")
				}
				return getVerification(ctx, tx, id)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return Verification{}, err
			}
		}
		refs := make([]targetRef, 0, len(in.TargetRefs)+1)
		for _, id := range in.TargetRefs {
			ref, err := resolveTarget(ctx, tx, "", id)
			if err != nil {
				return Verification{}, err
			}
			refs = append(refs, ref)
		}
		if in.Target != "" {
			ref, err := resolveTarget(ctx, tx, in.TargetKind, in.Target)
			if err != nil {
				return Verification{}, err
			}
			refs = append(refs, ref)
		}
		if in.Kind == "deployment" {
			for _, ref := range refs {
				if ref.kind != "artifact" {
					return Verification{}, invalid("deployment targets must be artifacts; use source_work for release work")
				}
			}
		}
		if in.SourceWork != "" {
			var err error
			in.SourceWork, err = findID(ctx, tx, "work_items", in.SourceWork)
			if err != nil {
				return Verification{}, err
			}
		}
		createdAt := now()
		if in.ObservedAt == "" {
			in.ObservedAt = createdAt
		}
		if in.Supersedes != "" {
			older, err := getVerification(ctx, tx, in.Supersedes)
			if err != nil {
				return Verification{}, err
			}
			if older.Kind != in.Kind || older.Environment != in.Environment || changedAfter(older.ObservedAt, in.ObservedAt) {
				return Verification{}, invalid("a correction must use the same kind and environment and cannot precede the evidence it supersedes")
			}
			in.Supersedes = older.ID
		}
		anchor := ""
		if in.Kind == "independent_review" {
			var err error
			anchor, err = reviewAnchor(ctx, tx, in.Subject, refs)
			if err != nil {
				return Verification{}, err
			}
		}
		id := platform.ID("V")
		_, err := tx.ExecContext(ctx, `INSERT INTO verifications(id,kind,source_work,subject_uri,subject_artifact_id,subject_revision,base_revision,scope,reviewer_json,independence,verdict,summary,findings_json,evidence_json,evidence_refs_json,details_json,environment,observed_at,supersedes,request_id,fingerprint,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, in.Kind, in.SourceWork, in.Subject.URI, anchor, in.Subject.Revision, in.Subject.BaseRevision, in.Subject.Scope, string(in.Reviewer), in.Independence, in.Verdict, in.Summary,
			string(in.Findings), string(in.Evidence), jsonValue(in.EvidenceRefs), string(in.Details), in.Environment, in.ObservedAt, nullable(in.Supersedes), nullable(in.RequestID), fingerprint, createdAt)
		if err != nil {
			return Verification{}, err
		}
		for _, ref := range refs {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO verification_targets(verification_id,target_kind,target_id) VALUES(?,?,?)", id, ref.kind, ref.id); err != nil {
				return Verification{}, err
			}
		}
		if err := platform.Activity(ctx, tx, "verification.recorded", id, in.Summary); err != nil {
			return Verification{}, err
		}
		created = true
		return getVerification(ctx, tx, id)
	})
	return v, created, err
}

func normalizeVerification(in *verificationInput) error {
	if !isOneOf(in.Kind, "self_check", "test", "independent_review", "external_review", "acceptance", "deployment", "production_check") {
		return invalid("unknown verification kind")
	}
	in.Summary = strings.TrimSpace(in.Summary)
	in.Subject.Scope = strings.TrimSpace(in.Subject.Scope)
	in.Subject.URI = strings.TrimSpace(in.Subject.URI)
	in.Subject.Revision = strings.TrimSpace(in.Subject.Revision)
	in.Subject.BaseRevision = strings.TrimSpace(in.Subject.BaseRevision)
	if in.Summary == "" || in.Verdict == "" {
		return invalid("verification summary and verdict are required")
	}
	if in.Independence == "" {
		in.Independence = "unknown"
	}
	if !isOneOf(in.Independence, "verified", "reported", "not_independent", "unknown") {
		return invalid("invalid independence value")
	}
	in.TargetRefs = unionLabels(nil, in.TargetRefs)
	in.EvidenceRefs = unionLabels(nil, in.EvidenceRefs)
	in.Environment = strings.ToLower(strings.TrimSpace(in.Environment))
	if in.Target == "" && len(in.TargetRefs) == 0 && in.Subject.URI == "" {
		return invalid("verification requires a target or subject URI")
	}
	if in.Subject.URI != "" {
		uri, err := url.Parse(in.Subject.URI)
		if err != nil || !uri.IsAbs() || uri.User != nil {
			return invalid("verification subject URI must be absolute and contain no credentials")
		}
	}
	if in.ObservedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, in.ObservedAt)
		if err != nil {
			return invalid("observed_at must use RFC3339")
		}
		in.ObservedAt = timestamp(parsed)
	}
	for _, field := range []struct {
		raw      *json.RawMessage
		fallback string
	}{
		{&in.Reviewer, "{}"}, {&in.Details, "{}"}, {&in.Findings, "[]"}, {&in.Evidence, "[]"},
	} {
		if len(*field.raw) == 0 || bytes.Equal(bytes.TrimSpace(*field.raw), []byte("null")) {
			*field.raw = json.RawMessage(field.fallback)
		}
		var raw any
		decoder := json.NewDecoder(bytes.NewReader(*field.raw))
		decoder.UseNumber()
		if err := decoder.Decode(&raw); err != nil {
			return invalid("invalid verification evidence")
		}
		switch raw.(type) {
		case map[string]any:
			if field.fallback != "{}" {
				return invalid("verification findings and evidence must be arrays")
			}
		case []any:
			if field.fallback != "[]" {
				return invalid("verification reviewer and details must be objects")
			}
		default:
			return invalid("unexpected verification JSON field shape")
		}
		*field.raw = json.RawMessage(jsonValue(raw))
	}
	if in.Kind == "deployment" {
		if in.Environment == "" || (in.Target == "" && len(in.TargetRefs) == 0) {
			return invalid("deployment requires an environment and covered artifacts")
		}
		switch in.Verdict {
		case "confirmed", "deployed", "passed":
			in.Verdict = "confirmed"
		case "rolled_back", "reverted":
			in.Verdict = "rolled_back"
		case "withdrawn", "revoked":
			in.Verdict = "withdrawn"
		case "unconfirmed", "attempted", "failed":
		default:
			return invalid("invalid deployment verdict")
		}
		if isOneOf(in.Verdict, "confirmed", "rolled_back", "withdrawn") && len(in.EvidenceRefs) == 0 && string(in.Evidence) == "[]" {
			return invalid("confirmed deployment or rollback requires evidence")
		}
	}
	return nil
}

func (s service) linkVerification(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v, err := write(ctx, s.db, func(tx *sql.Tx) (Verification, error) {
		v, err := getVerification(ctx, tx, chi.URLParam(r, "id"))
		if err != nil {
			return Verification{}, err
		}
		ref, err := resolveTarget(ctx, tx, "", chi.URLParam(r, "targetID"))
		if err != nil {
			return Verification{}, err
		}
		if v.Kind == "deployment" && ref.kind != "artifact" {
			return Verification{}, invalid("deployment targets must be artifacts")
		}
		if v.Kind == "independent_review" && v.subjectArtifactID == "" && v.Subject.URI != "" {
			anchor, err := reviewAnchor(ctx, tx, v.Subject, []targetRef{ref})
			if err != nil {
				return Verification{}, err
			}
			if anchor != "" {
				if _, err := tx.ExecContext(ctx, "UPDATE verifications SET subject_artifact_id=? WHERE id=?", anchor, v.ID); err != nil {
					return Verification{}, err
				}
			}
		}
		if slices.Contains(v.TargetRefs, ref.id) {
			return getVerification(ctx, tx, v.ID)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO verification_targets(verification_id,target_kind,target_id) VALUES(?,?,?)", v.ID, ref.kind, ref.id); err != nil {
			return Verification{}, err
		}
		if err := platform.Activity(ctx, tx, "verification.target_linked", v.ID, ref.id); err != nil {
			return Verification{}, err
		}
		return getVerification(ctx, tx, v.ID)
	})
	respond(w, http.StatusOK, v, err)
}

// A versioned review can be related to other work, but the reviewed subject remains singular.
func reviewAnchor(ctx context.Context, tx *sql.Tx, subject subject, refs []targetRef) (string, error) {
	var normalizedURI string
	if subject.URI != "" {
		uri, kind, key, _, err := identity(ArtifactInput{URI: subject.URI})
		if err != nil {
			return "", err
		}
		if isSCM(kind) {
			return lookupKey(ctx, tx, key)
		}
		normalizedURI = uri
	}
	var match string
	for _, ref := range refs {
		if ref.kind != "artifact" || ref.id == match {
			continue
		}
		if normalizedURI != "" {
			a, err := getArtifact(ctx, tx, ref.id)
			if err != nil {
				return "", err
			}
			if !subjectMatchesArtifact(a, normalizedURI, subject.Revision) {
				continue
			}
		}
		if match != "" {
			return "", nil
		}
		match = ref.id
	}
	return match, nil
}

func subjectMatchesArtifact(a Artifact, subjectURI, revision string) bool {
	if a.URI == subjectURI {
		return true
	}
	if revision == "" || !isSCM(a.Kind) || a.Project == "" {
		return false
	}
	artifactURL, _ := url.Parse(a.URI)
	subjectURL, _ := url.Parse(subjectURI)
	if artifactURL.Scheme != subjectURL.Scheme || artifactURL.Host != subjectURL.Host || subjectURL.RawQuery != "" || subjectURL.Fragment != "" {
		return false
	}
	// Evidence can predate a review object when its URI and revision identify the same repository.
	var repository string
	if a.Kind == "gitlab_mr" {
		match := gitLabPath.FindStringSubmatch(artifactURL.Path)
		if match != nil {
			repository = "/" + match[1]
		}
	} else if strings.HasPrefix(artifactURL.Fragment, "/c/") {
		repository = strings.TrimRight(artifactURL.Path, "/") + "/" + a.Project
	} else if i := strings.Index(artifactURL.Path, "/c/"); i >= 0 {
		repository = artifactURL.Path[:i] + "/" + a.Project
	}
	if repository == "" {
		return false
	}
	path := strings.TrimSuffix(subjectURL.Path, "/")
	return path == repository || (a.Kind == "gitlab_mr" && path == repository+"/-/commit/"+revision)
}
