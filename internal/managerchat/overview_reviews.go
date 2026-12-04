package managerchat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

// Manager chooses a single read per turn. The workspace overview supplies the
// open decisions, but only the review queue knows the current user's SCM votes.
func (s *Service) withOverviewReviews(ctx context.Context, overview json.RawMessage) json.RawMessage {
	var groups map[string]json.RawMessage
	if json.Unmarshal(overview, &groups) != nil || groups == nil {
		return overview
	}
	queue, _ := json.Marshal(s.overviewReviews(ctx))
	safe, _ := managerops.Redact(managerops.Operation{Name: "list_delivery"}, queue)
	groups["personal_reviews"] = filterPrivateResult(safe)
	result, _ := json.Marshal(groups)
	if len(result) <= maxReadEvidence {
		return result
	}
	// Keep the counts and both handoff sources when an unrelated overview
	// group is large. Disclose which groups lost detail.
	omitted := []string{}
	for _, name := range []string{"activity", "artifacts", "highlights", "runs", "schedules", "work", "focus", "plans", "missions"} {
		if len(groups[name]) <= 2 {
			continue
		}
		delete(groups, name)
		omitted = append(omitted, name)
		groups["omitted_groups"], _ = json.Marshal(omitted)
		result, _ = json.Marshal(groups)
		if len(result) <= maxReadEvidence {
			break
		}
	}
	return result
}

type overviewReview struct {
	Title      string `json:"title"`
	URI        string `json:"uri"`
	ObservedAt string `json:"observed_at"`
	Delivery   struct {
		PersonalReview   string   `json:"personal_review"`
		ReviewAssignment string   `json:"review_assignment"`
		Freshness        string   `json:"freshness"`
		ReviewSteps      []string `json:"review_steps"`
	} `json:"delivery"`
}

type overviewReviewQueue struct {
	Source     string           `json:"source"`
	Items      []overviewReview `json:"items"`
	Coverage   json.RawMessage  `json:"coverage"`
	More       bool             `json:"has_more"`
	Unverified int              `json:"unverified_on_read_pages,omitempty"`
}

func (s *Service) overviewReviews(ctx context.Context) overviewReviewQueue {
	const limit = 10 // Same sample size as the workspace overview.
	const source = "/api/v1/delivery?audience=review&view=open"
	result := overviewReviewQueue{Source: source, Items: []overviewReview{}}
	cursor := ""
	for {
		path := source + "&limit=" + strconv.Itoa(limit)
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		response := s.callDomain(ctx, http.MethodGet, path, nil)
		var page struct {
			Items    []overviewReview `json:"items"`
			Coverage json.RawMessage  `json:"coverage"`
			Next     string           `json:"next_cursor"`
		}
		if response.code != http.StatusOK || response.truncated || json.Unmarshal(response.body.Bytes(), &page) != nil || page.Items == nil || len(page.Coverage) == 0 {
			result.Coverage = json.RawMessage(`{"state":"error","confirmed_zero":false}`)
			return result
		}
		if cursor == "" {
			result.Coverage = page.Coverage // confirmed_zero is meaningful only on the first page.
		}
		result.More = page.Next != ""
		for i, item := range page.Items {
			if item.Delivery.PersonalReview != "awaiting_review" && item.Delivery.PersonalReview != "re_review" {
				result.Unverified++
				continue
			}
			result.Items = append(result.Items, item)
			if len(result.Items) == limit {
				result.More = result.More || i+1 < len(page.Items)
				return result
			}
		}
		if !result.More {
			return result
		}
		cursor = page.Next
	}
}

// The global ACP turn has already used its model decision. Render these
// two independent read results from their recorded facts.
func (s *Service) overviewReceipt(ctx context.Context, current job, overview json.RawMessage) string {
	var facts struct {
		Counts     struct{ Attentions int }
		Attentions []struct{ ID, Title string }
	}
	if json.Unmarshal(overview, &facts) != nil {
		return localizedDomain(current, "The overview could not be read.", "未能读取总览。")
	}
	lines := []string{localizedDomain(current, fmt.Sprintf("Open decisions: %d", facts.Counts.Attentions), fmt.Sprintf("待决定 %d 项", facts.Counts.Attentions))}
	for _, item := range facts.Attentions {
		if requestIDPattern.MatchString(item.ID) {
			lines = append(lines, "- "+receiptLink(item.Title, "#/overview/attention/"+item.ID))
		}
	}
	queue := s.overviewReviews(ctx)
	var coverage struct {
		ConfirmedZero bool `json:"confirmed_zero"`
		State         string
	}
	_ = json.Unmarshal(queue.Coverage, &coverage)
	if len(queue.Items) > 0 {
		lines = append(lines, localizedDomain(current, "Assigned reviews", "指派给我的评审"))
		for _, item := range queue.Items {
			lines = append(lines, "- "+receiptLink(item.Title, item.URI))
		}
	} else if coverage.ConfirmedZero && coverage.State == "confirmed" {
		lines = append(lines, localizedDomain(current, "No open assigned reviews.", "没有待我处理的开放评审。"))
	}
	if coverage.State != "confirmed" || queue.Unverified > 0 {
		lines = append(lines, localizedDomain(current, "Review coverage or assignment is unconfirmed.", "评审覆盖或指派情况尚未完全确认。"))
	}
	if queue.More {
		lines = append(lines, localizedDomain(current, "More reviews are available.", "还有更多评审。"))
	}
	return strings.Join(lines, "\n")
}

func receiptLink(title, target string) string {
	title = strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]").Replace(domainDisplay(title, 200))
	u, err := url.Parse(target)
	internal := strings.HasPrefix(target, "#/overview/attention/") || (strings.HasPrefix(target, "#/manager/") && workspaceLinkReference(target).ID != "")
	if containsPrivateValue(target) || err != nil || (!internal && ((u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil)) || strings.ContainsAny(target, "() \r\n") {
		return title
	}
	return "[" + title + "](" + target + ")"
}
