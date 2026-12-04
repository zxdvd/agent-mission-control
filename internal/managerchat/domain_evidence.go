package managerchat

import (
	"encoding/json"
	"errors"
	"github.com/zxdvd/agent-mission-control/internal/platform"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

const maxReadEvidence = 48 << 10

// domainReadEvidence receives the already-redacted API result. Keep full small
// responses. For bulky pages, send whole records that fit and disclose omissions.
func domainReadEvidence(call managerops.Input, result json.RawMessage) (json.RawMessage, error) {
	if len(result) > maxReadEvidence {
		var page struct {
			Items    []json.RawMessage `json:"items"`
			Next     string            `json:"next_cursor"`
			Coverage json.RawMessage   `json:"coverage"`
		}
		if err := json.Unmarshal(result, &page); err != nil || page.Items == nil {
			return nil, errors.New("operation result exceeds summary limit")
		}
		rows := make([]json.RawMessage, 0, len(page.Items))
		remaining := maxReadEvidence - len(page.Coverage) - 256
		for _, row := range page.Items {
			if call.Name == "list_artifacts" || call.Name == "list_delivery" {
				row = compactArtifactEvidence(row)
			}
			if len(row) == 0 || len(row)+1 > remaining {
				continue
			}
			rows = append(rows, row)
			remaining -= len(row) + 1
		}
		var err error
		result, err = json.Marshal(struct {
			Items    []json.RawMessage `json:"items"`
			PageRows int               `json:"rows_on_page"`
			Omitted  int               `json:"omitted_rows"`
			More     bool              `json:"has_next_page"`
			Coverage json.RawMessage   `json:"coverage,omitempty"`
		}{rows, len(page.Items), len(page.Items) - len(rows), page.Next != "", page.Coverage})
		if err != nil || len(result) > maxReadEvidence || len(rows) == 0 && len(page.Items) > 0 {
			return nil, errors.New("operation records exceed summary limit")
		}
	}
	return json.Marshal(struct {
		Name   string            `json:"operation"`
		Query  map[string]string `json:"query,omitempty"`
		AsOf   string            `json:"as_of"`
		Result json.RawMessage   `json:"result"`
	}{call.Name, call.Query, time.Now().UTC().Format(time.RFC3339), result})
}

func compactArtifactEvidence(raw json.RawMessage) json.RawMessage {
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil
	}
	keep := func(fields map[string]json.RawMessage, keys ...string) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for _, key := range keys {
			if value := fields[key]; len(value) > 0 && string(value) != `""` {
				out[key] = value
			}
		}
		return out
	}
	out := keep(record, "id", "kind", "title", "uri", "project", "discovery_reasons", "observed_at", "external_updated_at", "labels")
	var snapshot, delivery map[string]json.RawMessage
	_ = json.Unmarshal(record["snapshot"], &snapshot)
	_ = json.Unmarshal(record["delivery"], &delivery)
	out["snapshot"], _ = json.Marshal(keep(snapshot, "revision", "ci", "author", "draft", "gitlab_detailed_merge_status",
		"blocking_discussions_resolved", "feedback_count", "discussion_coverage", "discovered_updated_at", "discovered_merge_updated_at", "scm_detail_activity_unconfirmed"))
	out["delivery"], _ = json.Marshal(keep(delivery, "mine", "merge", "merge_source", "freshness", "personal_review", "review", "review_assignment", "review_steps", "mergeability", "verification", "deployment"))
	row, _ := json.Marshal(out)
	return row
}

// Keep source links and activity evidence in the single-turn read receipt.
func artifactListReceipt(current job, call managerops.Input, result json.RawMessage, fallback string) string {
	var page struct {
		Items []struct {
			Title, Project, URI string
			Updated             string `json:"external_updated_at"`
			Snapshot            struct {
				Discovered string `json:"discovered_updated_at"`
			}
		}
		Next string `json:"next_cursor"`
	}
	if json.Unmarshal(result, &page) != nil || len(page.Items) == 0 {
		return fallback
	}
	iid := platform.GitLabMRQueryIID(call.Query["q"])
	lines := []string{}
	missing := 0
	for _, item := range page.Items[:min(len(page.Items), 8)] {
		label := item.Title
		if iid != "" {
			label = item.Project + " !" + iid
		}
		line := "- " + receiptLink(label, item.URI)
		if item.Updated == "" && item.Snapshot.Discovered == "" {
			missing++
		} else {
			if item.Updated != "" {
				line += " · " + domainDisplay(item.Updated, 64)
			}
			if item.Snapshot.Discovered != "" && item.Snapshot.Discovered != item.Updated {
				line += " · " + domainDisplay(item.Snapshot.Discovered, 64)
			}
		}
		lines = append(lines, line)
	}
	if missing == len(lines) {
		lines = append([]string{localizedDomain(current, "Source activity dates are missing for the following changes.", "证据不足，以下变更缺少 SCM 活动日期。")}, lines...)
	} else if missing > 0 {
		lines = append(lines, localizedDomain(current, "Some changes have no confirmed source activity date.", "部分变更缺少已确认的 SCM 活动日期。"))
	}
	if iid != "" && len(page.Items) > 1 {
		lines = append(lines, localizedDomain(current, "Which repository do you mean?", "你指的是哪个仓库？"))
	}
	if page.Next != "" || len(page.Items) > 8 {
		lines = append(lines, localizedDomain(current, "More results are available.", "还有更多结果。"))
	}
	return strings.Join(lines, "\n")
}
