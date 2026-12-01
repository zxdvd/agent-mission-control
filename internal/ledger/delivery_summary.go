package ledger

import (
	"net/http"
)

type deliveryScopeSummary struct {
	Counts   map[string]int   `json:"counts"`
	Coverage deliveryCoverage `json:"coverage"`
}

func (s service) deliverySummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := freshnessLimitSQL + `, facts AS (
		SELECT ` + mineSQL + ` AS mine, a.hidden, a.observation_supported,
			EXISTS(SELECT 1 FROM json_each(a.discovery_reasons) WHERE value='review_requested') AS reviewer,
			` + freshnessSQL + ` AS freshness, ` + mergeStateSQL + ` AS merge_state,
			` + reviewStateSQL + ` AS review_state, ` + mergeabilityStateSQL + ` AS mergeability,
			` + deploymentStateSQL + ` AS deployment
		FROM artifacts a
	), scoped AS (
		SELECT scope, CASE scope WHEN 'hidden' THEN hidden WHEN 'all' THEN NOT hidden
			WHEN 'mine' THEN NOT hidden AND mine ELSE NOT hidden AND reviewer AND merge_state='open' END AS included,
			f.*, (freshness='fresh' AND merge_state='open') AS fresh_open
		FROM (SELECT 'mine' AS scope UNION ALL SELECT 'review' UNION ALL SELECT 'all' UNION ALL SELECT 'hidden') AS scopes LEFT JOIN facts f ON true
	)
	SELECT scope,
		count(*) FILTER (WHERE included),
		count(*) FILTER (WHERE included AND fresh_open),
		count(*) FILTER (WHERE included AND fresh_open AND review_state='not_requested'),
		count(*) FILTER (WHERE included AND fresh_open AND review_state='pending'),
		count(*) FILTER (WHERE included AND fresh_open AND review_state='feedback'),
		count(*) FILTER (WHERE included AND mine AND fresh_open AND mergeability='eligible'),
		count(*) FILTER (WHERE included AND freshness='fresh' AND merge_state='merged' AND deployment='unconfirmed'),
		count(*) FILTER (WHERE included AND freshness IN ('stale','initial')),
		count(*) FILTER (WHERE included AND freshness='fresh' AND merge_state='merged'),
		count(*) FILTER (WHERE included AND observation_supported AND (merge_state='unknown' OR review_state='unknown')),
		count(*) FILTER (WHERE included AND deployment='rolled_back'),
		count(*) FILTER (WHERE scope='review' AND NOT hidden AND reviewer AND (merge_state='unknown' OR (merge_state='open' AND freshness<>'fresh')))
	FROM scoped GROUP BY scope`
	rows, err := s.db.QueryContext(ctx, query, append(freshnessLimits(), env(r.URL.Query()))...)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	defer rows.Close()
	result := make(map[string]deliveryScopeSummary, 4)
	incompleteReview := false
	for rows.Next() {
		var scope string
		var all, open, unrequested, pending, feedback, ready, unconfirmed, sync, merged, unknown, rollback, incomplete int
		if err := rows.Scan(&scope, &all, &open, &unrequested, &pending, &feedback, &ready, &unconfirmed, &sync, &merged, &unknown, &rollback, &incomplete); err != nil {
			respond(w, 0, nil, err)
			return
		}
		incompleteReview = incompleteReview || incomplete > 0
		result[scope] = deliveryScopeSummary{Counts: map[string]int{
			"all": all, "open": open, "unrequested": unrequested, "pending": pending, "feedback": feedback,
			"ready": ready, "unconfirmed": unconfirmed, "sync": sync, "merged": merged, "unknown": unknown, "rollback": rollback,
		}}
	}
	if err := rows.Err(); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if err := rows.Close(); err != nil {
		respond(w, 0, nil, err)
		return
	}
	mine, review := result["mine"], result["review"]
	mine.Coverage, err = s.coverage(ctx, "", "ready", mine.Counts["ready"] == 0)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	review.Coverage = deliveryCoverage{State: "unknown", Scope: "configured_discovery"}
	if s.scmCoverage != nil {
		review.Coverage.State, err = s.scmCoverage(ctx, "")
		if err != nil {
			review.Coverage.State = "error"
		}
	}
	if review.Coverage.State == "confirmed" && incompleteReview {
		review.Coverage.State = "partial"
	}
	review.Coverage.ConfirmedZero = review.Coverage.State == "confirmed" && review.Counts["open"] == 0
	all, hidden := result["all"], result["hidden"]
	all.Coverage = mine.Coverage
	hidden.Coverage = deliveryCoverage{State: "unknown", Scope: "local_archive"}
	result["mine"], result["review"], result["all"], result["hidden"] = mine, review, all, hidden
	respond(w, http.StatusOK, result, nil)
}
