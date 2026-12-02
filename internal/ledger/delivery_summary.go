package ledger

import (
	"context"
	"net/http"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// A dated list lifecycle can settle an open/merged filter while Watch is
// pending. Detail-only cache entries retain their normal freshness limit.
var currentListLifecycleSQL = `COALESCE((` + platform.SCMDiscoveryLifecycleOrderSQL("a") + `) >= 0,0)`
var currentLifecycleSQL = `((` + freshnessSQL + `)='fresh' OR ` + currentListLifecycleSQL + `)`

type deliveryScopeSummary struct {
	Counts        map[string]int   `json:"counts"`
	Coverage      deliveryCoverage `json:"coverage"`
	ReadyCoverage deliveryCoverage `json:"ready_coverage"`
}

func (s service) deliverySummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := deliveryContextSQL + `, facts AS MATERIALIZED (
		SELECT ` + mineSQL + ` AS mine, ` + unknownOwnershipSQL + ` AS owner_unknown, a.hidden, a.observation_supported,
			` + currentDeliverySQL + ` AS current_delivery, ` + currentListLifecycleSQL + ` AS listed,
			` + reviewQueueSQL + ` AS reviewer, ` + reviewQueueIncompleteSQL + ` AS review_incomplete,
			` + freshnessSQL + ` AS freshness, ` + mergeStateSQL + ` AS merge_state,
			` + currentDetailSQL(reviewStateSQL) + ` AS review_state, ` + mergeabilityStateSQL + ` AS mergeability,
			` + deploymentStateSQL + ` AS deployment
		FROM artifacts a
	), scoped AS (
		SELECT scope, CASE scope WHEN 'hidden' THEN hidden WHEN 'all' THEN NOT hidden
			WHEN 'mine' THEN NOT hidden AND current_delivery AND mine ELSE NOT hidden AND current_delivery AND reviewer END AS included,
			f.*, (current_delivery OR scope='hidden') AS current_view, (listed OR freshness='fresh') AS known_lifecycle,
			((current_delivery OR scope='hidden') AND freshness='fresh' AND merge_state='open') AS fresh_open
		FROM (SELECT 'mine' AS scope UNION ALL SELECT 'review' UNION ALL SELECT 'all' UNION ALL SELECT 'hidden') AS scopes LEFT JOIN facts f ON true
	)
	SELECT scope,
		count(*) FILTER (WHERE included),
		count(*) FILTER (WHERE included AND current_view AND known_lifecycle AND merge_state='open' AND (scope<>'review' OR freshness='fresh')),
		count(*) FILTER (WHERE included AND fresh_open AND review_state='not_requested'),
		count(*) FILTER (WHERE included AND fresh_open AND review_state='pending'),
		count(*) FILTER (WHERE included AND fresh_open AND review_state='feedback'),
		count(*) FILTER (WHERE included AND mine AND fresh_open AND mergeability='eligible'),
		count(*) FILTER (WHERE included AND current_view AND freshness='fresh' AND merge_state='merged' AND deployment='unconfirmed'),
		count(*) FILTER (WHERE included AND current_view AND freshness IN ('stale','initial')),
		count(*) FILTER (WHERE included AND current_view AND known_lifecycle AND merge_state='merged'),
		count(*) FILTER (WHERE included AND current_view AND observation_supported AND (merge_state='unknown' OR (merge_state='open' AND review_state='unknown'))),
		count(*) FILTER (WHERE included AND deployment='rolled_back'),
		count(*) FILTER (WHERE current_delivery AND observation_supported AND (
			(scope='review' AND NOT hidden AND review_incomplete) OR
			(scope='mine' AND NOT hidden AND owner_unknown) OR
			(scope<>'review' AND included AND
				(NOT known_lifecycle OR merge_state='unknown' OR (merge_state='open' AND
					(freshness<>'fresh' OR review_state='unknown' OR (mine AND mergeability='unknown')))))))
	FROM scoped GROUP BY scope`
	rows, err := s.db.QueryContext(ctx, query, append(deliveryContext(), env(r.URL.Query()))...)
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
	base := s.sourceCoverage(ctx, "")
	ready, err := s.coverage(ctx, "", "ready", result["mine"].Counts["ready"] == 0)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	for scope, item := range result {
		item.Coverage = base
		item.ReadyCoverage = ready
		if item.Coverage.State == "confirmed" && incompleteScope[scope] {
			item.Coverage.State = "partial"
		}
		switch scope {
		case "mine":
			item.Coverage.ConfirmedZero = item.Coverage.State == "confirmed" && item.Counts["ready"] == 0
		case "review":
			if item.ReadyCoverage.State == "confirmed" && item.Coverage.State != "confirmed" {
				item.ReadyCoverage.State = item.Coverage.State
			}
			item.Coverage.ConfirmedZero = item.Coverage.State == "confirmed" && item.Counts["open"] == 0
		case "hidden":
			item.Coverage = deliveryCoverage{State: "unknown", Scope: "local_archive"}
			item.ReadyCoverage = item.Coverage
		}
		item.ReadyCoverage.ConfirmedZero = item.ReadyCoverage.State == "confirmed" && item.Counts["ready"] == 0
		result[scope] = item
	}
	respond(w, http.StatusOK, result, nil)
}

func (s service) sourceCoverage(ctx context.Context, provider string) deliveryCoverage {
	coverage := deliveryCoverage{State: "unknown", Scope: "configured_discovery"}
	if s.scmCoverage != nil {
		state, err := s.scmCoverage(ctx, provider)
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
	var open, incomplete int
	ctx := r.Context()
	err := s.db.QueryRowContext(ctx, deliveryContextSQL+`
		SELECT (SELECT count(*) FROM attentions WHERE state='open'),
			(SELECT count(*) FROM work_items WHERE status='open'),
			count(*) FILTER (WHERE `+mineSQL+` AND `+currentLifecycleSQL+` AND `+openMergeSQL+`),
			count(*) FILTER (WHERE NOT `+currentLifecycleSQL+` OR (`+mergeStateSQL+`)='unknown' OR (`+unknownOwnershipSQL+` AND `+openMergeSQL+`))
		FROM artifacts a WHERE a.hidden=0 AND a.observation_supported=1 AND `+currentDeliverySQL+` AND (`+mineSQL+` OR `+unknownOwnershipSQL+`)`,
		deliveryContext()...).Scan(&counts.Attentions, &counts.Work, &open, &incomplete)
	if err != nil {
		respond(w, 0, nil, err)
		return
	}
	counts.Coverage = s.sourceCoverage(ctx, "").State
	if counts.Coverage == "confirmed" && incomplete > 0 {
		counts.Coverage = "partial"
	}
	if open > 0 || counts.Coverage == "confirmed" {
		counts.Delivery = &open
	}
	respond(w, http.StatusOK, counts, nil)
}
