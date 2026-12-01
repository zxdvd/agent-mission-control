package ledger

import (
	"context"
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
		count(*) FILTER (WHERE observation_supported AND
			(included OR (scope='review' AND NOT hidden AND reviewer))
			AND (freshness<>'fresh' OR merge_state='unknown' OR (merge_state='open' AND
				(review_state='unknown' OR (mine AND mergeability='unknown')))))
	FROM scoped GROUP BY scope`
	rows, err := s.db.QueryContext(ctx, query, append(freshnessLimits(), env(r.URL.Query()))...)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	defer rows.Close()
	result := make(map[string]deliveryScopeSummary, 4)
	incompleteScope := make(map[string]bool, 4)
	for rows.Next() {
		var scope string
		var all, open, unrequested, pending, feedback, ready, unconfirmed, sync, merged, unknown, rollback, incomplete int
		if err := rows.Scan(&scope, &all, &open, &unrequested, &pending, &feedback, &ready, &unconfirmed, &sync, &merged, &unknown, &rollback, &incomplete); err != nil {
			respond(w, 0, nil, err)
			return
		}
		incompleteScope[scope] = incomplete > 0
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
	base := s.sourceCoverage(ctx)
	for scope, item := range result {
		item.Coverage = base
		if item.Coverage.State == "confirmed" && incompleteScope[scope] {
			item.Coverage.State = "partial"
		}
		switch scope {
		case "mine":
			item.Coverage.ConfirmedZero = item.Coverage.State == "confirmed" && item.Counts["ready"] == 0
		case "review":
			item.Coverage.ConfirmedZero = item.Coverage.State == "confirmed" && item.Counts["open"] == 0
		case "hidden":
			item.Coverage = deliveryCoverage{State: "unknown", Scope: "local_archive"}
		}
		result[scope] = item
	}
	respond(w, http.StatusOK, result, nil)
}

func (s service) sourceCoverage(ctx context.Context) deliveryCoverage {
	coverage := deliveryCoverage{State: "unknown", Scope: "configured_discovery"}
	if s.scmCoverage != nil {
		state, err := s.scmCoverage(ctx, "")
		if err != nil {
			state = "error"
		}
		coverage.State = state
	}
	return coverage
}

type navigationCounts struct {
	Attentions int    `json:"attentions"`
	Work       int    `json:"work"`
	Delivery   *int   `json:"delivery"`
	Coverage   string `json:"delivery_coverage"`
}

func (s service) navigationCounts(w http.ResponseWriter, r *http.Request) {
	var counts navigationCounts
	var freshOpen, incomplete int
	ctx := r.Context()
	err := s.db.QueryRowContext(ctx, freshnessLimitSQL+`
		SELECT (SELECT count(*) FROM attentions WHERE state='open'),
			(SELECT count(*) FROM work_items WHERE status='open'),
			count(*) FILTER (WHERE (`+freshnessSQL+`)='fresh' AND (`+mergeStateSQL+`)='open'),
			count(*) FILTER (WHERE (`+mergeStateSQL+`)='unknown' OR (`+freshnessSQL+`)<>'fresh')
		FROM artifacts a WHERE a.hidden=0 AND a.observation_supported=1 AND `+mineSQL,
		freshnessLimits()...).Scan(&counts.Attentions, &counts.Work, &freshOpen, &incomplete)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	counts.Coverage = s.sourceCoverage(ctx).State
	if counts.Coverage == "confirmed" && incomplete > 0 {
		counts.Coverage = "partial"
	}
	if freshOpen > 0 || counts.Coverage == "confirmed" {
		counts.Delivery = &freshOpen
	}
	respond(w, http.StatusOK, counts, nil)
}
