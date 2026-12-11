package ledger

import (
	"encoding/json"
	"strings"
)

// Two Gerrit transports expose the same vote as REST accounts or SSH approval.by.
func matchesReviewer(actor string) string {
	return `lower(` + configuredAccountSQL + `) IN (
 lower(coalesce(json_extract(` + actor + `,'$.username'),'')),
 lower(coalesce(json_extract(` + actor + `,'$.email'),'')),
 cast(coalesce(json_extract(` + actor + `,'$._account_id'),'') AS text))`
}

var personalVoteSQL = `(coalesce(json_extract(a.snapshot_json,'$.revision'),'')<>'' AND (` + configuredAccountSQL + `)<>''
 AND CASE a.kind WHEN 'gitlab_mr' THEN EXISTS(
 SELECT 1 FROM json_each(a.snapshot_json,'$.approvals.approved_by') v WHERE lower(json_extract(v.value,'$.user.username'))=lower(` + configuredAccountSQL + `))
 WHEN 'gerrit_change' THEN (
 ` + matchesReviewer("json_extract(a.snapshot_json,'$.external_labels.Code-Review.approved')") + `
 OR EXISTS(SELECT 1 FROM json_each(a.snapshot_json,'$.external_labels.Code-Review.all') v WHERE
 (CAST(json_extract(v.value,'$.value') AS integer)>=2 OR CAST(json_extract(v.value,'$.value') AS integer)<0) AND ` + matchesReviewer("v.value") + `)
 OR EXISTS(SELECT 1 FROM json_each(CASE WHEN json_type(a.snapshot_json,'$.external_labels.Code-Review')='array'
 THEN json_extract(a.snapshot_json,'$.external_labels.Code-Review') ELSE '[]' END) v WHERE
 (CAST(json_extract(v.value,'$.value') AS integer)>=2 OR CAST(json_extract(v.value,'$.value') AS integer)<0) AND ` + matchesReviewer("json_extract(v.value,'$.by')") + `))
 ELSE 0 END)`

var personalReviewSQL = `CASE WHEN ` + personalVoteSQL + ` THEN 'reviewed'
 WHEN (` + reviewAssignmentSQL + `)<>'assigned' THEN 'unknown'
 WHEN (` + reviewStateSQL + `)='approved' THEN 'review_satisfied'
 WHEN json_type(a.snapshot_json,'$.approvals.approved_by')='array' OR json_type(a.snapshot_json,'$.external_labels')='object' THEN
 CASE WHEN lower(json_extract(a.snapshot_json,'$.previous_review_account'))=lower(` + configuredAccountSQL + `) AND
 json_extract(a.snapshot_json,'$.previous_review_head')<>json_extract(a.snapshot_json,'$.revision') THEN 're_review' ELSE 'awaiting_review' END
 ELSE 'unknown' END`

type reviewSnapshot struct {
	Provider string                            `json:"provider"`
	Revision string                            `json:"revision"`
	Patchset int                               `json:"patchset"`
	Status   string                            `json:"gitlab_detailed_merge_status"`
	Conflict *bool                             `json:"gerrit_conflict"`
	CI       struct{ Status, Revision string } `json:"ci"`
	Submit   []struct {
		Labels []struct{ Label, Status string }
	} `json:"submit_records"`
	Requirements []struct{ Name, Status string } `json:"submit_requirements"`
	Feedback     []json.RawMessage               `json:"feedback"`
}

func feedbackStep(raw json.RawMessage, head string, patch int) string {
	var f struct {
		Kind, Label, Path      string
		Value                  int
		Patchset               int
		Unresolved, Resolvable bool
		LastKnown              bool `json:"last_known"`
		Position               struct {
			Head string `json:"head_sha"`
		}
	}
	if json.Unmarshal(raw, &f) != nil || head == "" || f.LastKnown {
		return ""
	}
	if f.Kind == "vote" && f.Label == "Code-Review" && f.Value < 0 {
		return "changes_requested"
	}
	if f.Kind == "comment" && ((patch > 0 && f.Patchset == patch && f.Path != "" && f.Unresolved) || (f.Resolvable && f.Position.Head == head)) {
		return "unresolved_discussion"
	}
	return ""
}

// Return independent external gates. A passing local verification cannot satisfy them.
func reviewSteps(d artifactDelivery, raw json.RawMessage) []string {
	if d.Merge != "open" {
		return nil
	}
	if d.Freshness != "fresh" {
		return []string{"unknown"}
	}
	var s reviewSnapshot
	if json.Unmarshal(raw, &s) != nil || s.Revision == "" {
		return []string{"unknown"}
	}
	var steps []string
	discussion := false
	if s.Provider == "gerrit" && s.Conflict != nil && *s.Conflict {
		steps = append(steps, "merge_conflict")
	}
	switch s.Status {
	case "conflict":
		steps = append(steps, "merge_conflict")
	case "need_rebase":
		steps = append(steps, "rebase_required")
	}
	change := s.Status == "requested_changes"
	for _, f := range s.Feedback {
		switch feedbackStep(f, s.Revision, s.Patchset) {
		case "changes_requested":
			change = true
		case "unresolved_discussion":
			discussion = true
		}
	}
	if change {
		steps = append(steps, "changes_requested")
	}
	review, checks := s.Status == "not_approved", false
	switch s.Status {
	case "ci_must_pass", "ci_still_running", "external_status_checks", "status_checks_must_pass":
		checks = true
	}
	gate := func(name string) {
		switch strings.ToLower(name) {
		case "code-review":
			review = true
		case "verified":
			checks = true
		}
	}
	for _, r := range s.Submit {
		for _, l := range r.Labels {
			switch l.Status {
			case "NEED", "REJECT", "IMPOSSIBLE":
				gate(l.Label)
			}
		}
	}
	for _, r := range s.Requirements {
		if r.Status == "UNSATISFIED" {
			gate(r.Name)
		}
	}
	// Optional CI and discussions can continue after the provider has confirmed eligibility.
	if d.Mergeability == "eligible" && !checks && !review && len(steps) == 0 {
		return []string{"ready"}
	}
	if discussion {
		steps = append(steps, "unresolved_discussion")
	}
	if review || (d.Review == "pending" && d.PersonalReview != "reviewed" && len(s.Submit) == 0 && len(s.Requirements) == 0 && d.Mergeability != "eligible") {
		steps = append(steps, "waiting_review")
	}
	if checks {
		steps = append(steps, "waiting_checks")
	}
	// A pipeline can be informational; only a provider gate makes it mandatory.
	if s.CI.Revision == s.Revision {
		switch s.CI.Status {
		case "failed", "failure", "error", "canceled", "cancelled":
			steps = append(steps, "ci_failed")
		case "running", "pending":
			if !checks {
				steps = append(steps, "ci_in_progress")
			}
		}
	}
	if s.Provider == "gerrit" && s.Conflict == nil && d.Mergeability != "eligible" {
		steps = append(steps, "merge_conflict_unknown")
	}
	if len(steps) == 0 {
		return []string{"unknown"}
	}
	return steps
}
