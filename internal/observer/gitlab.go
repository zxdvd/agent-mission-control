package observer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type gitlabAccount struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	Bot      bool   `json:"bot,omitempty"`
}

type gitlabMR struct {
	ProjectID                   int64            `json:"project_id"`
	IID                         int64            `json:"iid"`
	Title                       string           `json:"title"`
	URL                         string           `json:"web_url"`
	State                       string           `json:"state"`
	SHA                         string           `json:"sha"`
	UpdatedAt                   time.Time        `json:"updated_at"`
	MergedAt                    optionalDate     `json:"merged_at"`
	CreatedAt                   optionalDate     `json:"created_at"`
	Author                      *gitlabAccount   `json:"author"`
	Reviewers                   *[]gitlabAccount `json:"reviewers"`
	Labels                      *[]string        `json:"labels"`
	Draft                       *bool            `json:"draft"`
	WorkInProgress              *bool            `json:"work_in_progress"`
	MergeStatus                 string           `json:"detailed_merge_status"`
	BlockingDiscussionsResolved *bool            `json:"blocking_discussions_resolved"`
	DiffRefs                    *struct {
		HeadSHA string `json:"head_sha"`
		BaseSHA string `json:"base_sha"`
	} `json:"diff_refs"`
	Pipeline *struct {
		ID     int64  `json:"id"`
		SHA    string `json:"sha"`
		Status string `json:"status"`
		URL    string `json:"web_url"`
	} `json:"head_pipeline"`
}

func (a *adapter) gitlabRef(mr gitlabMR) (reviewRef, error) {
	if mr.ProjectID <= 0 || mr.IID <= 0 {
		return reviewRef{}, errors.New("GitLab response is missing the project ID or merge request IID")
	}
	path := fmt.Sprintf("/projects/%d/-/merge_requests/%d", mr.ProjectID, mr.IID)
	uri := a.location(mr.URL, path)
	parsed, _ := a.refFromURL(uri)
	created, _ := time.Parse(time.RFC3339Nano, string(mr.CreatedAt))
	var merge string
	switch mr.State {
	case "opened", "reopened":
		merge = "open"
	case "merged", "closed":
		merge = mr.State
	}
	return reviewRef{
		key: fmt.Sprintf("gitlab:%s/%d!%d", a.instance(), mr.ProjectID, mr.IID),
		uri: uri, title: mr.Title, project: parsed.project, number: mr.IID, projectID: mr.ProjectID,
		updatedAt: mr.UpdatedAt.UTC(),
	}.withEvidence(merge, created), nil
}

func (a *adapter) discoverGitLab(ctx context.Context, cutoff time.Time) ([]reviewRef, error) {
	projects := a.projects
	if len(projects) == 0 {
		projects = []string{""}
	}
	var items []reviewRef
	positions := make(map[string]int)
	for _, project := range projects {
		endpoint := "/api/v4/merge_requests"
		if project != "" {
			endpoint = "/api/v4/projects/" + url.PathEscape(project) + "/merge_requests"
		}
		for _, match := range []struct{ filter, reason string }{
			{"author_username", "owned"}, {"reviewer_username", "review_requested"},
		} {
			for _, state := range []string{"opened", "merged"} {
				q := url.Values{
					"scope": {"all"}, "state": {state}, "order_by": {"updated_at"}, "sort": {"asc"},
					"updated_after": {cutoff.Truncate(time.Second).Format(time.RFC3339)}, match.filter: {a.user},
				}
				seen := make(map[[2]int64]bool)
				rows, err := gitlabPages(ctx, a, endpoint, q, func(mr gitlabMR) error {
					if err := validateDiscoveredTime(mr.UpdatedAt, cutoff); err != nil {
						return err
					}
					key := [2]int64{mr.ProjectID, mr.IID}
					if seen[key] {
						return errors.New("GitLab pagination returned a duplicate merge request")
					}
					seen[key] = true
					return nil
				})
				if err != nil {
					return nil, err
				}
				for _, mr := range rows {
					if mr.UpdatedAt.Before(cutoff) {
						continue
					}
					item, err := a.gitlabRef(mr)
					if err != nil {
						return nil, err
					}
					items = mergeReason(items, positions, item, match.reason)
				}
			}
		}
	}
	return items, nil
}

func gitlabPages[T any](ctx context.Context, a *adapter, endpoint string, q url.Values, validate func(T) error) ([]T, error) {
	rows := make([]T, 0)
	advertisedPage := false
	q.Set("per_page", strconv.Itoa(pageSize))
	for page := 1; page <= maxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var current []T
		header, err := a.get(ctx, endpoint, q, &current)
		if err != nil {
			return rows, err
		}
		if advertisedPage && len(current) == 0 {
			return nil, errors.New("GitLab ended pagination before the advertised next page")
		}
		if validate != nil {
			for _, item := range current {
				if err := validate(item); err != nil {
					return nil, err
				}
			}
		}
		rows = append(rows, current...)
		next, err := gitlabNextPage(header, page, len(current))
		if err != nil {
			return nil, err
		}
		if !next {
			return rows, nil
		}
		advertisedPage = header.Get("X-Next-Page") != "" || strings.Contains(header.Get("Link"), `rel="next"`) || header.Get("X-Total-Pages") != ""
	}
	return nil, errors.New("GitLab pagination exceeded the page limit")
}

func gitlabNextPage(h http.Header, page, count int) (bool, error) {
	if raw := h.Get("X-Next-Page"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number != page+1 || count == 0 {
			return false, errors.New("invalid GitLab next page")
		}
		return true, nil
	}
	for _, raw := range strings.Split(h.Get("Link"), ",") {
		if strings.Contains(raw, `rel="next"`) {
			if count == 0 {
				return false, errors.New("invalid GitLab next page")
			}
			return true, nil
		}
	}
	if raw := h.Get("X-Total-Pages"); raw != "" {
		total, err := strconv.Atoi(raw)
		if err != nil || total < 0 || count == 0 && page < total {
			return false, errors.New("invalid GitLab page total")
		}
		return page < total, nil
	}
	return count == pageSize, nil
}

type gitlabDiscussion struct {
	ID    string       `json:"id"`
	Notes []gitlabNote `json:"notes"`
}

type gitlabNote struct {
	ID         int64           `json:"id"`
	Body       string          `json:"body"`
	Author     gitlabAccount   `json:"author"`
	System     bool            `json:"system"`
	Resolvable *bool           `json:"resolvable"`
	Resolved   *bool           `json:"resolved"`
	Position   json.RawMessage `json:"position"`
}

type gitlabApproval struct {
	Approved          *bool `json:"approved"`
	ApprovalsRequired *int  `json:"approvals_required"`
	ApprovalsLeft     *int  `json:"approvals_left"`
	ApprovedBy        *[]struct {
		User gitlabAccount `json:"user"`
	} `json:"approved_by"`
}

func (a *adapter) fetchGitLab(ctx context.Context, ref reviewRef) (externalSnapshot, error) {
	project := ref.project
	if ref.projectID > 0 {
		project = strconv.FormatInt(ref.projectID, 10)
	}
	endpoint := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d", url.PathEscape(project), ref.number)
	var mr gitlabMR
	if _, err := a.get(ctx, endpoint, nil, &mr); err != nil {
		return externalSnapshot{}, fmt.Errorf("GitLab merge request: %w", err)
	}
	if _, valid := a.refFromURL(mr.URL); !valid {
		mr.URL = ref.uri
	}
	authoritative, err := a.gitlabRef(mr)
	if err != nil {
		return externalSnapshot{}, err
	}
	if mr.IID != ref.number || ref.projectID != 0 && mr.ProjectID != ref.projectID {
		return externalSnapshot{}, errors.New("GitLab returned a different merge request identity")
	}
	endpoint = fmt.Sprintf("/api/v4/projects/%d/merge_requests/%d", mr.ProjectID, mr.IID)
	discussionCoverage := "complete"
	discussions, discussionErr := gitlabPages[gitlabDiscussion](ctx, a, endpoint+"/discussions", url.Values{}, nil)
	if discussionErr != nil {
		var status *httpStatusError
		if a.transport == "glab" || a.token != "" || len(discussions) > 0 || !errors.As(discussionErr, &status) || status.status != http.StatusUnauthorized {
			return externalSnapshot{}, fmt.Errorf("GitLab discussions: %w", discussionErr)
		}
		discussionCoverage = "authentication_required"
	}
	var approval gitlabApproval
	_, approvalErr := a.get(ctx, endpoint+"/approvals", nil, &approval)
	if approvalErr != nil && !optionalEndpoint(approvalErr) {
		return externalSnapshot{}, fmt.Errorf("GitLab approvals: %w", approvalErr)
	}
	fields := map[string]any{
		"provider": "gitlab", "project_id": mr.ProjectID, "iid": mr.IID, "discussion_coverage": discussionCoverage,
	}
	if mr.State == "" {
		return externalSnapshot{}, errors.New("GitLab response is missing merge request state")
	}
	fields["merge"] = authoritative.merge
	if authoritative.merge == "" {
		fields["merge"] = "unknown"
	}
	fields["gitlab_state"] = mr.State
	if authoritative.merge == "merged" {
		if merged, err := time.Parse(time.RFC3339Nano, string(mr.MergedAt)); err == nil && !merged.IsZero() && !merged.After(mr.UpdatedAt) {
			fields["merged_at"] = timestamp(merged)
		}
	}
	if mr.Title != "" {
		fields["title"] = mr.Title
	}
	head := mr.SHA
	if mr.DiffRefs != nil {
		if head == "" {
			head = mr.DiffRefs.HeadSHA
		}
		if head != "" && head == mr.DiffRefs.HeadSHA && mr.DiffRefs.BaseSHA != "" {
			fields["base_revision"] = mr.DiffRefs.BaseSHA
		}
	}
	if head != "" {
		fields["revision"] = head
	}
	if mr.Pipeline != nil {
		fields["head_pipeline"] = mr.Pipeline
		if head != "" && mr.Pipeline.SHA == head && mr.Pipeline.Status != "" {
			fields["ci"] = map[string]any{"id": mr.Pipeline.ID, "revision": head, "status": mr.Pipeline.Status, "url": mr.Pipeline.URL}
		}
	}
	setOwnership(fields, a.user, "unknown")
	if mr.Author != nil {
		fields["author"] = mr.Author
		assignment := reviewerAssignment(a.user, []gitlabAccount{*mr.Author}, func(author gitlabAccount) string {
			return author.Username
		})
		setOwnership(fields, a.user, assignment)
	}
	if mr.Labels != nil {
		labels := *mr.Labels
		sort.Strings(labels)
		fields["external_labels"] = labels
	}
	draft := mr.Draft
	if draft == nil {
		draft = mr.WorkInProgress
	}
	if draft != nil {
		fields["draft"] = *draft
	}
	fields["mergeability"] = gitlabMergeability(mr.State, head, mr.MergeStatus, draft)
	if mr.MergeStatus != "" {
		fields["gitlab_detailed_merge_status"] = mr.MergeStatus
	}
	if mr.BlockingDiscussionsResolved != nil {
		fields["blocking_discussions_resolved"] = *mr.BlockingDiscussionsResolved
	}
	fields["review"] = "unknown"
	fields["review_assignment"] = "unknown"
	fields["review_assignment_account"] = a.user
	if mr.Reviewers != nil {
		fields["review_assignment"] = reviewerAssignment(a.user, *mr.Reviewers, func(reviewer gitlabAccount) string {
			return reviewer.Username
		})
		fields["reviewers"] = *mr.Reviewers
		if discussionErr == nil {
			if len(*mr.Reviewers) == 0 {
				fields["review"] = "not_requested"
			} else {
				fields["review"] = "pending"
			}
		}
	}
	fields["approvals"] = map[string]any{}
	if approvalErr == nil {
		fields["approvals"] = approval
		if approval.Approved != nil && *approval.Approved {
			fields["review"] = "approved"
		}
	}
	feedback := make([]map[string]any, 0)
	seenDiscussion := make(map[string]bool)
	for _, discussion := range discussions {
		if discussion.ID == "" || seenDiscussion[discussion.ID] {
			return externalSnapshot{}, errors.New("GitLab discussions returned a missing or duplicate identity")
		}
		seenDiscussion[discussion.ID] = true
		for _, note := range discussion.Notes {
			if note.ID == 0 || note.System || note.Author.Bot || note.Body == "" || a.ignoreActor(note.Author.Username) {
				continue
			}
			if mr.Author != nil && note.Author.ID != 0 && note.Author.ID == mr.Author.ID {
				continue
			}
			if note.Resolved != nil && *note.Resolved {
				continue
			}
			actor := note.Author.Username
			if note.Author.ID != 0 {
				actor = strconv.FormatInt(note.Author.ID, 10)
			}
			feedback = append(feedback, map[string]any{
				"key": fmt.Sprintf("gitlab:note:%d", note.ID), "kind": "comment",
				"discussion_id": discussion.ID, "body": note.Body, "actor": actor,
				"resolvable": note.Resolvable, "position": note.Position,
			})
		}
	}
	if len(feedback) > 0 && fields["review"] != "approved" {
		fields["review"] = "feedback"
	}
	if discussionErr == nil {
		fields["discussions"] = discussions
		fields["feedback"] = feedback
	}
	return externalSnapshot{ref: authoritative, updatedAt: mr.UpdatedAt, fields: fields}, nil
}

func gitlabMergeability(state, head, status string, draft *bool) string {
	if state == "merged" || state == "closed" || draft != nil && *draft {
		return "blocked"
	}
	switch status {
	case "blocked_status", "broken_status", "ci_must_pass", "ci_still_running", "commits_status",
		"conflict", "discussions_not_resolved", "draft_status", "external_status_checks",
		"jira_association_missing", "locked_paths", "locked_lfs_files", "merge_request_blocked",
		"merge_time", "need_rebase", "not_approved", "not_open", "policies_denied", "requested_changes",
		"security_policy_violations", "status_checks_must_pass", "title_regex":
		return "blocked"
	case "mergeable":
		if (state == "opened" || state == "reopened") && head != "" && draft != nil && !*draft {
			return "eligible"
		}
	}
	return "unknown"
}
