package ledger

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type artifactDelivery struct {
	PersonalReview   string   `json:"personal_review"`
	ReviewSteps      []string `json:"review_steps,omitempty"`
	Mergeability     string   `json:"mergeability"`
	Freshness        string   `json:"freshness"`
	Review           string   `json:"review"`
	ReviewAssignment string   `json:"review_assignment"`
	Mine             bool     `json:"mine"`
	Merge            string   `json:"merge"`
	MergeSource      string   `json:"merge_source"`
	GerritBaseline   bool     `json:"gerrit_watch_baseline,omitempty"`
	Verification     string   `json:"verification"`
	Deployment       string   `json:"deployment"`
	Environment      string   `json:"environment"`
	EverDeployed     bool     `json:"ever_deployed"`
	DeploymentID     string   `json:"deployment_id"`
	DeploymentAt     string   `json:"deployment_observed_at"`
	detailConflict   bool
}

const deploymentEffectiveSQL = ` FROM verification_targets t JOIN verifications v ON v.id=t.verification_id
	WHERE t.target_kind='artifact' AND t.target_id=a.id AND v.kind='deployment' AND v.environment=?
	AND v.verdict IN ('confirmed','rolled_back','withdrawn')
	AND NOT EXISTS (SELECT 1 FROM verifications newer JOIN verification_targets nt ON nt.verification_id=newer.id
		WHERE newer.supersedes=v.id AND nt.target_kind='artifact' AND nt.target_id=a.id)
	ORDER BY v.observed_at DESC,v.created_at DESC,v.id DESC LIMIT 1`

const deploymentStateSQL = `COALESCE((SELECT v.verdict` + deploymentEffectiveSQL + `),'unconfirmed')`

const verificationEffectiveSQL = ` FROM verification_targets t JOIN verifications v ON v.id=t.verification_id
	WHERE t.target_kind='artifact' AND t.target_id=a.id AND v.kind='independent_review' AND v.subject_artifact_id=a.id
	AND NOT EXISTS (SELECT 1 FROM verifications newer JOIN verification_targets nt ON nt.verification_id=newer.id
		WHERE newer.supersedes=v.id AND nt.target_kind='artifact' AND nt.target_id=a.id)`

const hasExactHead = `v.subject_revision<>'' AND v.subject_revision=json_extract(a.snapshot_json,'$.revision')`
const hasExactBase = `v.base_revision=coalesce(json_extract(a.snapshot_json,'$.base_revision'),'')
	AND (a.kind<>'gitlab_mr' OR v.base_revision<>'')`

const findingUnresolvedSQL = `CASE WHEN finding.type='object' THEN
	coalesce(json_extract(finding.value,'$.status'),'') NOT IN ('resolved','addressed','closed')
	AND coalesce(json_extract(finding.value,'$.resolved'),0)<>1 ELSE 1 END`

const unresolvedMajorSQL = `EXISTS(SELECT 1` + verificationEffectiveSQL + ` AND ` + hasExactHead + `
	AND (v.base_revision='' OR v.base_revision=json_extract(a.snapshot_json,'$.base_revision'))
	AND EXISTS(SELECT 1 FROM json_each(v.findings_json) finding WHERE finding.type='object'
		AND (` + findingUnresolvedSQL + `) AND lower(json_extract(finding.value,'$.severity')) IN ('critical','high','major','blocker')))`

const verificationStateSQL = `CASE
	WHEN coalesce(json_extract(a.snapshot_json,'$.revision'),'')='' THEN 'unknown'
	WHEN ` + unresolvedMajorSQL + ` THEN 'failed'
	ELSE coalesce((SELECT CASE
		WHEN v.independence NOT IN ('reported','verified') THEN 'partial'
		WHEN v.verdict='passed' AND NOT EXISTS(SELECT 1 FROM json_each(v.findings_json) finding WHERE ` + findingUnresolvedSQL + `) THEN 'passed'
		WHEN v.verdict IN ('failed','changes_requested','rejected') THEN 'failed' ELSE 'partial' END` + verificationEffectiveSQL + `
		AND ` + hasExactHead + ` AND ` + hasExactBase + ` AND v.scope='full_diff' ORDER BY v.observed_at DESC,v.created_at DESC,v.id DESC LIMIT 1),
		CASE WHEN EXISTS(SELECT 1` + verificationEffectiveSQL + ` AND (v.subject_revision='' OR ((` + hasExactHead + `)
			AND (v.base_revision='' OR coalesce(json_extract(a.snapshot_json,'$.base_revision'),'')='' OR v.base_revision=json_extract(a.snapshot_json,'$.base_revision'))))) THEN 'partial'
			WHEN EXISTS(SELECT 1` + verificationEffectiveSQL + `) THEN 'historical' ELSE 'unknown' END) END`

var mergeStateSQL = platform.SCMEffectiveMergeSQL("a")
var openMergeSQL = `(` + mergeStateSQL + `)='open'`
var mergedLifecycleSQL = `(` + mergeStateSQL + `)='merged'`
var unsettledMergeSQL = `(` + mergeStateSQL + `) IN ('open','unknown')`

const reviewStateSQL = `coalesce(nullif(json_extract(a.snapshot_json,'$.review'),''),'unknown')`
const mergeabilityStateSQL = `coalesce(nullif(json_extract(a.snapshot_json,'$.mergeability'),''),'unknown')`

const deliveryContextSQL = `WITH freshness_limit(open_before, terminal_before, activity_before) AS (VALUES(?,?,?)),
	reviewer_account(gitlab, gerrit) AS (VALUES(?,?)) `
const scmArtifactSQL = `a.kind IN ('gitlab_mr','gerrit_change')`

var externalActivitySQL = platform.SCMExternalActivitySQL("a")
var detailActivitySQL = platform.SCMLocalDetailActivitySQL("a")
var detailConflictSQL = platform.SCMDetailLifecycleConflictSQL("a")

// A known old provider timestamp moves an SCM row out of current delivery.
// A missing timestamp is insufficient to rule out in-scope work.
var currentDeliverySQL = `(NOT (` + scmArtifactSQL + `) OR COALESCE((` + externalActivitySQL +
	`) >= julianday((SELECT activity_before FROM freshness_limit)),1))`

var freshnessSQL = `CASE
	WHEN a.observation_supported=0 THEN 'unsupported'
	WHEN a.sync_status='error' THEN 'stale'
	WHEN a.sync_status<>'synced' OR a.observed_at='' THEN 'initial'
	WHEN (` + scmArtifactSQL + `) AND ((` + detailActivitySQL + `) IS NULL OR (` + externalActivitySQL + `) > (` + detailActivitySQL + `) OR (` + detailConflictSQL + `)) THEN 'stale'
	WHEN a.observed_at < (SELECT CASE WHEN ` + mergeStateSQL + ` IN ('merged','closed','abandoned') THEN terminal_before ELSE open_before END FROM freshness_limit) THEN 'stale'
	ELSE 'fresh' END`

var mergeSourceSQL = `CASE WHEN (` + freshnessSQL + `)<>'fresh'
	AND (` + platform.SCMDiscoveryLifecycleOrderSQL("a") + `)=0
	AND (` + platform.SCMDiscoveryMergeSQL("a") + `)=(` + platform.SCMDetailMergeSQL("a") + `)
	THEN 'discovery' ELSE (` + platform.SCMEffectiveMergeSourceSQL("a") + `) END`

const historicalOwnedSQL = `EXISTS(SELECT 1 FROM json_each(a.discovery_reasons) WHERE value='owned')`
const historicalReviewSQL = `EXISTS(SELECT 1 FROM json_each(a.discovery_reasons) WHERE value='review_requested')`
const configuredAccountSQL = `CASE a.kind WHEN 'gitlab_mr' THEN (SELECT gitlab FROM reviewer_account)
	WHEN 'gerrit_change' THEN (SELECT gerrit FROM reviewer_account) ELSE '' END`
const legacyOwnerSQL = `CASE a.kind
	WHEN 'gitlab_mr' THEN json_extract(a.snapshot_json,'$.author.username')
	WHEN 'gerrit_change' THEN json_extract(a.snapshot_json,'$.owner.username') END`
const watchOwnerSQL = `CASE
	WHEN lower(json_extract(a.snapshot_json,'$.owner_assignment_account'))=lower(` + configuredAccountSQL + `)
		THEN COALESCE(json_extract(a.snapshot_json,'$.owner_assignment'),'unknown')
	WHEN json_type(a.snapshot_json,'$.owner_assignment') IS NULL AND coalesce(` + legacyOwnerSQL + `,'')<>''
		THEN CASE WHEN lower(` + legacyOwnerSQL + `)=lower(` + configuredAccountSQL + `) THEN 'owned' ELSE 'not_owned' END
	ELSE 'unknown' END`
const ownerAssignmentSQL = `CASE
	WHEN (` + configuredAccountSQL + `)='' THEN 'unknown'
	WHEN (` + watchOwnerSQL + `) IN ('owned','not_owned') THEN (` + watchOwnerSQL + `)
	WHEN lower(json_extract(a.snapshot_json,'$.discovered_owner_account'))=lower(` + configuredAccountSQL + `) THEN 'owned'
	ELSE 'unknown' END`
const unknownOwnershipSQL = `(` + historicalOwnedSQL + ` AND (` + ownerAssignmentSQL + `)='unknown')`
const mineSQL = `((` + ownerAssignmentSQL + `)='owned'
	OR (EXISTS(SELECT 1 FROM json_each(a.discovery_reasons) WHERE value='manual')
		AND NOT ` + historicalOwnedSQL + ` AND NOT ` + historicalReviewSQL + `
		AND (` + ownerAssignmentSQL + `)<>'not_owned'))`

const reviewAssignmentSQL = `CASE WHEN coalesce(json_extract(a.snapshot_json,'$.review_assignment_account'),'')<>''
	AND lower(json_extract(a.snapshot_json,'$.review_assignment_account'))=lower(` + configuredAccountSQL + `)
	THEN CASE json_extract(a.snapshot_json,'$.review_assignment')
		WHEN 'assigned' THEN 'assigned' WHEN 'not_assigned' THEN 'not_assigned' ELSE 'unknown' END
	ELSE 'unknown' END`

var reviewQueueSQL = `((` + reviewAssignmentSQL + `)='assigned' AND NOT ` + personalVoteSQL + ` AND (` + reviewStateSQL + `)<>'approved' AND ` + openMergeSQL + `)`

var reviewQueueIncompleteSQL = `(((` + reviewAssignmentSQL + `)='assigned' OR ` + historicalReviewSQL + `)
	AND (` + unsettledMergeSQL + ` OR NOT ` + currentLifecycleSQL + `) AND ((` + freshnessSQL + `)<>'fresh' OR (` + mergeStateSQL + `)='unknown'
	OR (` + reviewAssignmentSQL + `)='unknown' OR ((` + reviewAssignmentSQL + `)='assigned' AND (` + reviewStateSQL + `)='unknown')))`

var readySQL = `(` + mineSQL + ` AND (` + freshnessSQL + `)='fresh' AND ` + openMergeSQL + ` AND (` + mergeabilityStateSQL + `)='eligible')`

func currentDetailSQL(field string) string {
	return `CASE WHEN a.observed_at='' OR (` + detailConflictSQL + `) THEN 'unknown' ELSE (` + field + `) END`
}

var deploymentColumns = currentDetailSQL(personalReviewSQL) + `,` + currentDetailSQL(reviewStateSQL) + `,` + currentDetailSQL(reviewAssignmentSQL) + `,` + mineSQL + `,` + mergeStateSQL + `,` + mergeSourceSQL + `,` + currentDetailSQL(mergeabilityStateSQL) + `,` + freshnessSQL + `,` + detailConflictSQL + `,` + verificationStateSQL + `,` + deploymentStateSQL + `,
	EXISTS(SELECT 1 FROM verification_targets t JOIN verifications v ON v.id=t.verification_id
	WHERE t.target_kind='artifact' AND t.target_id=a.id AND v.kind='deployment' AND v.environment=? AND v.verdict='confirmed'),
	COALESCE((SELECT v.id` + deploymentEffectiveSQL + `),''), COALESCE((SELECT v.observed_at` + deploymentEffectiveSQL + `),''),
	COALESCE(a.kind='gerrit_change' AND json_extract(a.snapshot_json,'$.merge')='open'
	  AND json_extract(a.snapshot_json,'$.gerrit_watch_key')=a.canonical_key
	  AND json_extract(a.snapshot_json,'$.gerrit_watch_scope')<>'',0)`

func (d *artifactDelivery) destinations() []any {
	return []any{&d.PersonalReview, &d.Review, &d.ReviewAssignment, &d.Mine, &d.Merge, &d.MergeSource, &d.Mergeability, &d.Freshness, &d.detailConflict, &d.Verification, &d.Deployment, &d.EverDeployed, &d.DeploymentID, &d.DeploymentAt, &d.GerritBaseline}
}

func deliveryContext() []any {
	at := time.Now()
	return []any{
		timestamp(platform.SCMDetailFreshnessCutoff(at, false)), timestamp(platform.SCMDetailFreshnessCutoff(at, true)),
		platform.SCMActivityCutoff(at),
		strings.TrimSpace(os.Getenv("PMC_GITLAB_USER")), strings.TrimSpace(os.Getenv("PMC_GERRIT_USER")),
	}
}

type deliveryCoverage struct {
	State         string `json:"state"`
	Scope         string `json:"scope"`
	ConfirmedZero bool   `json:"confirmed_zero"`
}

func (s service) coverage(ctx context.Context, provider, view string, emptyOnFirstPage bool) (deliveryCoverage, error) {
	result := deliveryCoverage{State: "unknown", Scope: "configured_discovery"}
	if s.scmCoverage != nil {
		state, err := s.scmCoverage(ctx, provider)
		if err != nil {
			result.State = "error"
			return result, nil
		}
		result.State = state
	}
	if result.State == "confirmed" {
		query := deliveryContextSQL + `SELECT EXISTS(SELECT 1 FROM artifacts a WHERE a.hidden=0 AND a.observation_supported=1
			AND ` + currentDeliverySQL + ` AND (` + unsettledMergeSQL + ` OR NOT ` + currentLifecycleSQL + `)
			AND (` + unknownOwnershipSQL + ` OR (` + mineSQL + ` AND ((` + freshnessSQL + `)<>'fresh'
				OR (` + mergeStateSQL + `)='unknown' OR ((` + mergeStateSQL + `)='open' AND (` + mergeabilityStateSQL + `)='unknown'))))`
		args := deliveryContext()
		switch provider {
		case "gitlab":
			query += ` AND a.kind='gitlab_mr'`
		case "gerrit":
			query += ` AND a.kind='gerrit_change'`
		}
		var incomplete bool
		if err := s.db.QueryRowContext(ctx, query+")", args...).Scan(&incomplete); err != nil {
			return result, err
		}
		if incomplete {
			result.State = "partial"
		}
		result.ConfirmedZero = view == "ready" && emptyOnFirstPage && !incomplete
	}
	return result, nil
}

func (s service) reviewCoverage(ctx context.Context, provider string, emptyOnFirstPage bool) (deliveryCoverage, error) {
	result := s.sourceCoverage(ctx, provider)
	if result.State != "confirmed" {
		return result, nil
	}
	query := deliveryContextSQL + `SELECT EXISTS(SELECT 1 FROM artifacts a
		WHERE a.hidden=0 AND a.observation_supported=1 AND ` + currentDeliverySQL + ` AND ` + reviewQueueIncompleteSQL
	switch provider {
	case "gitlab":
		query += ` AND a.kind='gitlab_mr'`
	case "gerrit":
		query += ` AND a.kind='gerrit_change'`
	case "other":
		query += ` AND a.kind NOT IN ('gitlab_mr','gerrit_change')`
	}
	var incomplete bool
	if err := s.db.QueryRowContext(ctx, query+")", deliveryContext()...).Scan(&incomplete); err != nil {
		return result, err
	}
	if incomplete {
		result.State = "partial"
	}
	result.ConfirmedZero = emptyOnFirstPage && !incomplete
	return result, nil
}

func env(q url.Values) string {
	if value := strings.ToLower(strings.TrimSpace(q.Get("environment"))); value != "" {
		return value
	}
	return "production"
}

func artDelivery(ctx context.Context, db queryer, a *Artifact, environment string) error {
	a.Delivery.Environment = environment
	args := append(deliveryContext(), environment, environment, environment, environment, a.ID)
	err := db.QueryRowContext(ctx, deliveryContextSQL+"SELECT "+deploymentColumns+" FROM artifacts a WHERE a.id=?", args...).Scan(a.Delivery.destinations()...)
	if err == nil {
		a.Delivery.ReviewSteps = reviewSteps(a.Delivery, a.Snapshot)
	}
	return err
}

// GetArtifactDelivery returns the artifact with the same delivery and freshness facts as the detail API.
func GetArtifactDelivery(ctx context.Context, db queryer, id, environment string) (Artifact, error) {
	a, err := getArtifact(ctx, db, id)
	if err == nil {
		err = artDelivery(ctx, db, &a, environment)
	}
	return a, err
}

func (s service) artifactDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	a, err := GetArtifactDelivery(ctx, s.db, chi.URLParam(r, "id"), env(r.URL.Query()))
	if err == nil {
		a.Labels, err = labels(ctx, s.db, a.ID)
	}
	if err == nil {
		a.Work, err = readLinks(ctx, s.db, "", a.ID)
	}
	respond(w, http.StatusOK, a, err)
}

func (s service) listArtifacts(w http.ResponseWriter, r *http.Request) {
	p, err := page(r)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	environment := env(q)
	delivery := strings.HasSuffix(r.URL.Path, "/delivery")
	filter := " FROM artifacts a WHERE 1=1"
	var filterArgs []any
	if hidden := q.Get("hidden"); hidden != "any" {
		filter += ` AND a.hidden=?`
		filterArgs = append(filterArgs, hidden == "true")
	}
	audience := q.Get("audience")
	if audience == "" && delivery {
		audience = "mine"
	}
	personal := q.Get("personal_review")
	if personal != "" {
		if !isOneOf(personal, "awaiting_review", "re_review", "reviewed", "review_satisfied", "unknown") {
			respond(w, 0, nil, invalid("unknown personal review state"))
			return
		}
		filter += " AND (" + currentDetailSQL(personalReviewSQL) + ")=?"
		filterArgs = append(filterArgs, personal)
	}
	switch audience {
	case "authored":
		if delivery {
			respond(w, 0, nil, invalid("use /artifacts to search authored history"))
			return
		}
		filter += " AND (" + ownerAssignmentSQL + ")='owned'"
	case "mine":
		filter += " AND " + mineSQL
	case "review":
		if personal == "reviewed" || personal == "review_satisfied" {
			filter += " AND " + openMergeSQL + " AND (" + reviewAssignmentSQL + ")='assigned'"
		} else {
			filter += " AND " + reviewQueueSQL
		}
	case "all", "":
	default:
		respond(w, 0, nil, invalid("audience must be mine, authored, review or all"))
		return
	}
	if raw := q.Get("inactive_days"); raw != "" {
		if delivery {
			respond(w, 0, nil, invalid("use /artifacts to search by SCM inactivity"))
			return
		}
		days, err := strconv.Atoi(raw)
		if err != nil || days < 1 {
			respond(w, 0, nil, invalid("inactive_days must be a positive integer"))
			return
		}
		filter += " AND a.kind IN ('gitlab_mr','gerrit_change') AND (" + externalActivitySQL + ")<=julianday('now')-?"
		filterArgs = append(filterArgs, days)
	}
	provider := strings.ToLower(q.Get("platform"))
	switch provider {
	case "", "all":
		provider = ""
	case "gitlab":
		filter += ` AND a.kind='gitlab_mr'`
	case "gerrit":
		filter += ` AND a.kind='gerrit_change'`
	case "other":
		filter += ` AND a.kind NOT IN ('gitlab_mr','gerrit_change')`
	default:
		respond(w, 0, nil, invalid("platform must be gitlab, gerrit or other"))
		return
	}
	view := q.Get("view")
	currentView := view != "" && view != "all" && view != "rollback"
	currentAudience := delivery && (audience == "mine" || audience == "review")
	if q.Get("hidden") != "true" && (currentView || currentAudience) {
		filter += " AND " + currentDeliverySQL
	}
	switch view {
	case "", "all":
	case "open":
		filter += " AND " + openMergeSQL + " AND " + currentLifecycleSQL
		if audience == "review" {
			filter += " AND (" + freshnessSQL + ")='fresh'"
		}
	case "ready":
		filter += " AND " + readySQL
	case "unrequested", "feedback", "pending":
		filter += ` AND (` + freshnessSQL + `)='fresh' AND ` + openMergeSQL + ` AND (` + reviewStateSQL + `)=?`
		if view == "unrequested" {
			filterArgs = append(filterArgs, "not_requested")
		} else {
			filterArgs = append(filterArgs, view)
		}
	case "unconfirmed":
		filter += ` AND (` + freshnessSQL + `)='fresh' AND ` + mergedLifecycleSQL + ` AND (` + deploymentStateSQL + `)='unconfirmed'`
		filterArgs = append(filterArgs, environment)
	case "merged":
		filter += " AND " + mergedLifecycleSQL + " AND " + currentLifecycleSQL
	case "unknown":
		filter += ` AND a.observation_supported=1 AND ((` + mergeStateSQL + `)='unknown' OR (` + openMergeSQL + ` AND (` + currentDetailSQL(reviewStateSQL) + `)='unknown'))`
	case "sync":
		filter += ` AND (` + freshnessSQL + `) IN ('stale','initial')`
	case "rollback":
		filter += ` AND (` + deploymentStateSQL + `)='rolled_back'`
		filterArgs = append(filterArgs, environment)
	default:
		respond(w, 0, nil, invalid("unknown delivery view"))
		return
	}
	if condition := q.Get("freshness"); condition != "" && condition != "all" {
		if condition == "issues" {
			filter += ` AND (` + freshnessSQL + `) IN ('stale','initial')`
		} else {
			filter += ` AND (` + freshnessSQL + `)=?`
			filterArgs = append(filterArgs, condition)
		}
	}
	for _, field := range []string{"kind", "project", "account", "sync_status", "management_mode"} {
		if v := q.Get(field); v != "" {
			filter += " AND a." + field + "=?"
			filterArgs = append(filterArgs, v)
		}
	}
	for _, field := range []struct{ key, expr string }{
		{"review", currentDetailSQL(reviewStateSQL)}, {"merge", mergeStateSQL}, {"mergeability", currentDetailSQL(mergeabilityStateSQL)},
		{"verification", verificationStateSQL}, {"deployment", deploymentStateSQL},
	} {
		v := q.Get(field.key)
		if v == "" || v == "all" {
			continue
		}
		switch field.key {
		case "deployment":
			filterArgs = append(filterArgs, environment)
			switch v {
			case "deployed":
				v = "confirmed"
			case "rollback":
				v = "rolled_back"
			case "na":
				filter += ` AND a.observation_supported=0`
				v = "unconfirmed"
			}
		case "review":
			if v == "unrequested" {
				v = "not_requested"
			}
		case "verification":
			if v == "stale" {
				v = "historical"
			}
			if v == "none" {
				filter += " AND (" + field.expr + ") IN ('unknown','partial')"
				continue
			}
		}
		filter += " AND (" + field.expr + ")=?"
		filterArgs = append(filterArgs, v)
	}
	for _, label := range q["label"] {
		if label != "" {
			filter += ` AND EXISTS(SELECT 1 FROM artifact_labels l WHERE l.artifact_id=a.id AND l.label=?)`
			filterArgs = append(filterArgs, label)
		}
	}
	for _, label := range q["external_label"] {
		if label != "" {
			filter += ` AND EXISTS(SELECT 1 FROM json_each(a.snapshot_json,'$.external_labels') tag
				WHERE (typeof(tag.key)='integer' AND tag.type='text' AND tag.value=?) OR (typeof(tag.key)='text' AND tag.key=?))`
			filterArgs = append(filterArgs, label, label)
		}
	}
	if work := q.Get("work_id"); work != "" {
		workID, err := findID(ctx, s.db, "work_items", work)
		if err != nil {
			respond(w, 0, nil, err)
			return
		}
		filter += ` AND EXISTS(SELECT 1 FROM artifact_links l WHERE l.artifact_id=a.id AND l.work_id=?)`
		filterArgs = append(filterArgs, workID)
	}
	if work := q.Get("primary_followup_work_id"); work != "" {
		workID, err := findID(ctx, s.db, "work_items", work)
		if err != nil {
			respond(w, 0, nil, err)
			return
		}
		filter += ` AND a.primary_followup_kind='work' AND a.primary_followup_ref=?`
		filterArgs = append(filterArgs, workID)
	}
	term := q.Get("q")
	if iid := platform.GitLabMRQueryIID(term); iid != "" {
		filter += " AND " + platform.GitLabMRMatchSQL("?")
		filterArgs = append(filterArgs, iid, iid)
	} else if term != "" {
		filter += ` AND (instr(lower(a.title || ' ' || a.uri || ' ' || a.project || ' ' || a.account || ' ' || a.id),lower(?))>0
			OR EXISTS(SELECT 1 FROM artifact_labels l WHERE l.artifact_id=a.id AND instr(lower(l.label),lower(?))>0))`
		filterArgs = append(filterArgs, term, term)
	}
	sortColumn, direction, operator := "a.created_at", "DESC", "<"
	args := append(deliveryContext(), environment, environment, environment, environment)
	switch q.Get("sort") {
	case "oldest":
		direction, operator = "ASC", ">"
	case "updated":
		sortColumn = "a.updated_at"
	case "observed":
		sortColumn = "coalesce(nullif(a.observed_at,''),a.created_at)"
	case "title":
		sortColumn, direction, operator = "lower(a.title)", "ASC", ">"
	case "repo":
		sortColumn, direction, operator = "lower(a.project) || char(31) || lower(a.title)", "ASC", ">"
	case "attention":
		direction, operator = "ASC", ">"
		sortColumn = `CAST(CASE
			WHEN (` + freshnessSQL + `)='fresh' AND (` + mergeStateSQL + `)='open' AND (` + mergeabilityStateSQL + `)='eligible' THEN 0
			WHEN (` + freshnessSQL + `) IN ('initial','stale') THEN 1
			WHEN (` + reviewStateSQL + `)='feedback' THEN 2
			WHEN (` + reviewStateSQL + `)='not_requested' THEN 3
			WHEN (` + mergeStateSQL + `)='open' THEN 4
			WHEN (` + deploymentStateSQL + `)='unconfirmed' THEN 5 ELSE 6 END AS TEXT)`
		args = append(args, environment)
	case "", "newest":
	default:
		respond(w, 0, nil, invalid("sort must be newest, oldest, updated, observed, title, repo or attention"))
		return
	}
	selection := "SELECT " + artifactColumns + "," + deploymentColumns + "," + sortColumn + " AS sort_key" + filter
	query := deliveryContextSQL + "SELECT * FROM (" + selection + ")"
	args = append(args, filterArgs...)
	if p.id != "" {
		query += " WHERE (sort_key,id)" + operator + "(?,?)"
		args = append(args, p.time, p.id)
	}
	query += " ORDER BY sort_key " + direction + ",id " + direction + " LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, p.limit+1)...)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	items := []Artifact{}
	for rows.Next() {
		d := artifactDelivery{Environment: environment}
		var sortKey string
		a, err := scanArtifact(rows, append(d.destinations(), &sortKey)...)
		if err != nil {
			rows.Close()
			respond(w, 0, nil, err)
			return
		}
		d.ReviewSteps = reviewSteps(d, a.Snapshot)
		a.Delivery = d
		a.listSortKey = sortKey
		a.Snapshot = snapshotSummary(a.Snapshot, a.ObservedAt != "" && !d.detailConflict)
		items = append(items, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		respond(w, 0, nil, err)
		return
	}
	result := paginate(items, p, func(a Artifact) (string, string) { return a.listSortKey, a.ID })
	for i := range result.Items {
		result.Items[i].Labels, err = labels(ctx, s.db, result.Items[i].ID)
		if err != nil {
			respond(w, 0, nil, err)
			return
		}
	}
	if delivery || view == "ready" {
		var coverage deliveryCoverage
		var err error
		empty := len(result.Items) == 0 && p.id == ""
		if audience == "review" && view != "ready" {
			coverage, err = s.reviewCoverage(ctx, provider, empty && (view == "" || view == "all" || view == "open"))
		} else {
			coverage, err = s.coverage(ctx, provider, view, empty)
		}
		if err != nil {
			respond(w, 0, nil, err)
			return
		}
		result.Coverage = &coverage
	}
	respond(w, http.StatusOK, result, nil)
}

func snapshotSummary(raw json.RawMessage, includeDetailState bool) json.RawMessage {
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return json.RawMessage("{}")
	}
	summary := map[string]json.RawMessage{}
	fields := []string{"revision", "base_revision", "merge", "external_labels", "draft", "discussion_coverage", "state", "number", "author",
		"discovered_merge", "discovered_merge_updated_at", "discovered_updated_at", "scm_detail_activity_unconfirmed", "external_created_at"}
	if includeDetailState {
		fields = append(fields, "review", "mergeability", "ci", "gitlab_detailed_merge_status", "blocking_discussions_resolved", "feedback_coverage")
		var feedback []json.RawMessage
		if string(snapshot["feedback_coverage"]) != `"partial"` && json.Unmarshal(snapshot["feedback"], &feedback) == nil && feedback != nil {
			summary["feedback_count"] = json.RawMessage(strconv.Itoa(len(feedback)))
		}
	}
	for _, field := range fields {
		if value, ok := snapshot[field]; ok {
			summary[field] = value
		}
	}
	return json.RawMessage(jsonValue(summary))
}
