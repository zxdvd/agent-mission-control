package managerchat

import (
	"encoding/json"
	"errors"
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
