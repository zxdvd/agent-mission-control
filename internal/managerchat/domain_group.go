package managerchat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

// Resolve within the selected project first. Bind the write to the project
// and category observed here so the later HTTP transaction checks both.
func prepareWorkGroupMove(ctx context.Context, q factQueries, call managerops.Input, body map[string]any, input ReasoningInput) error {
	source := input.Message.Text
	var project string
	if input.CurrentFocus != nil && input.CurrentFocus.Kind == "project" {
		project = input.CurrentFocus.ID
	}
	if hint, _ := body["project_id"].(string); hint != "" && hint != project {
		ref, err := resolveDomainReference(ctx, q, "project", hint)
		if err != nil {
			return err
		}
		// Only the operator or the selected project may narrow a same-name Work lookup.
		// Re-resolve a written project title even if the model supplies an ID.
		switch {
		case strings.Contains(source, ref.ID):
			project = ref.ID
		case strings.Contains(strings.ToLower(source), strings.ToLower(ref.Label)):
			named, err := resolveDomainReference(ctx, q, "project", ref.Label)
			if err != nil {
				return err
			}
			project = named.ID
		}
	}
	value := call.Path["id"]
	work, err := resolveScopedDomainReference(ctx, q, "work", value, project)
	if err != nil {
		return err
	}
	var workProject, oldGroup, title string
	if err := q.QueryRowContext(ctx, `SELECT w.mission_id,coalesce(m.group_id,''),w.title FROM work_items w
		LEFT JOIN work_group_memberships m ON m.work_id=w.id WHERE w.id=?`, work.ID).Scan(&workProject, &oldGroup, &title); err != nil {
		return err
	}
	// An ID chosen by the model alone cannot decide between two same-name Works.
	selected := input.CurrentFocus != nil && *input.CurrentFocus == (Reference{Kind: "work", ID: work.ID})
	suggestion := lastWorkGroupSuggestion(input.History, work.ID, workProject)
	if !selected && !messageNamesWork(source, work.ID) && suggestion == "" {
		if !strings.Contains(strings.ToLower(source), strings.ToLower(title)) {
			return &missingDomainReference{Kind: "work"}
		}
		match, err := resolveScopedDomainReference(ctx, q, "work", title, project)
		if err != nil {
			return err
		}
		if match.ID != work.ID {
			return &missingDomainReference{Kind: "work"}
		}
	}
	call.Path["id"] = work.ID
	if project != "" {
		body["project_id"] = project
	} else if workProject != "" {
		body["project_id"] = workProject
	}
	if _, ok := body["expected_group_id"]; !ok {
		body["expected_group_id"] = oldGroup
	}

	// Preserve a bare destination supplied by the operator. A guessed parent
	// or category ID must not choose one of several identically named leaves.
	named := func(value string) bool {
		return value != "" && (strings.Contains(strings.ToLower(source), strings.ToLower(value)) ||
			strings.Contains(strings.ToLower(suggestion), strings.ToLower(value)))
	}
	if id, ok := body["group_id"].(string); ok && body["path"] == nil && !named(id) {
		var name, parent string
		err := q.QueryRowContext(ctx, `SELECT g.title,coalesce(p.title,'') FROM project_work_groups g
			LEFT JOIN project_work_groups p ON p.id=g.parent_id WHERE g.project_id=? AND g.id=?`, workProject, id).Scan(&name, &parent)
		if err != nil {
			return err
		}
		delete(body, "group_id")
		body["path"] = []any{name}
		if named(parent) {
			body["path"] = []any{parent, name}
		}
	}
	if path, ok := body["path"].([]any); ok && len(path) > 0 {
		leaf, _ := path[len(path)-1].(string)
		if !named(leaf) {
			return &missingDomainReference{Kind: "work_group"}
		}
		parent, _ := path[0].(string)
		if len(path) == 2 && !named(parent) {
			body["path"] = []any{leaf}
		}
	}
	return nil
}

// A single proposal from the preceding project read can be applied by reference.
func lastWorkGroupSuggestion(history []Turn, work, project string) string {
	if len(history) == 0 {
		return ""
	}
	turn := history[len(history)-1]
	if turn.Action == nil || turn.Action.Name != "list_project_work_groups" || turn.Action.Status != "completed" ||
		!messageNamesWork(turn.Reply, work) {
		return ""
	}
	for _, token := range contextLocators.FindAllString(turn.Reply, -1) {
		ref := workspaceLinkReference(strings.TrimRight(token, ".,!?;:)]}"))
		if contextFullID.MatchString(token) {
			ref = Reference{Kind: contextEntityKinds[token[0]], ID: token}
		}
		if ref.Kind == "work" && ref.ID != work {
			return ""
		}
	}
	for _, ref := range turn.Action.Refs {
		if ref.Kind == "project" && ref.ID == project {
			return turn.Reply
		}
	}
	return ""
}

// Only publish a proposal when the read still identifies both records in
// the focused project. Applying it remains a separate, validated Work move.
func groupProposalReceipt(current job, summary *domainSummaryInput, result json.RawMessage, action *ActionReceipt) string {
	missing := localizedDomain(current, "I could not verify a move within this project. Choose a Work and destination.", "未能核实这个项目内的分组建议，请指定工作和目标分组。")
	type group struct {
		ID, Title string
		ParentID  string `json:"parent_id"`
	}
	var layout struct {
		ProjectID string `json:"project_id"`
		Work      []struct {
			ID, Title string
			GroupID   string `json:"group_id"`
		}
		Groups []group
	}
	focus := summary.Reasoning.CurrentFocus
	if json.Unmarshal(result, &layout) != nil || focus == nil || focus.Kind != "project" || focus.ID != layout.ProjectID {
		return missing
	}
	proposed := summary.GroupProposal
	groups := make(map[string]group, len(layout.Groups))
	for _, g := range layout.Groups {
		groups[g.ID] = g
	}
	dest, ok := groups[proposed.GroupID]
	if !ok {
		return missing
	}
	path := domainDisplay(dest.Title, 240)
	if path == "" {
		return missing
	}
	if dest.ParentID != "" {
		parent := domainDisplay(groups[dest.ParentID].Title, 240)
		if parent == "" {
			return missing
		}
		path = parent + " → " + path
	}
	for _, w := range layout.Work {
		if w.ID == proposed.WorkID && w.GroupID != dest.ID {
			title := domainDisplay(w.Title, 240)
			if title == "" {
				return missing
			}
			action.GroupProposal = proposed
			return localizedDomain(current, fmt.Sprintf("Suggested move: %s (%s) → %s.", title, w.ID, path), fmt.Sprintf("建议将「%s」(%s) 移到 %s。", title, w.ID, path))
		}
	}
	return missing
}

// Render the stored record for the original conversation, without another model call.
func groupPlanReceipt(current job, raw json.RawMessage) string {
	var plan struct {
		Title, Goal string
		Revision    int
		Unavailable int `json:"unavailable_refs"`
		Evidence    []struct {
			Scope, Summary, Environment, Verdict string
			RecordedScope                        string `json:"recorded_scope"`
			SubjectRevision                      string `json:"subject_revision"`
			BaseRevision                         string `json:"base_revision"`
			UpdateID                             string `json:"update_id"`
			VerificationID                       string `json:"verification_id"`
			Superseded                           int
			WorkID                               string `json:"work_id"`
			WorkTitle                            string `json:"work_title"`
		}
		Steps []struct {
			Action, Owner string
			WorkID        string `json:"work_id"`
			WorkTitle     string `json:"work_title"`
		}
	}
	if json.Unmarshal(raw, &plan) != nil || plan.Title == "" {
		return localizedDomain(current, "The plan could not be verified.", "无法核实主线计划。")
	}
	if plan.Revision == 0 {
		return localizedDomain(current, "No plan has been saved for this group.", "这个分组还没有保存主线计划。")
	}
	lines := []string{domainDisplay(plan.Title, 240) + " · " + localizedDomain(current, "Goal: ", "目标：") + domainDisplay(plan.Goal, 800)}
	workLink := func(title, id string) string { return receiptLink(title, "#/manager/work/"+id) }
	for _, e := range plan.Evidence {
		details := []string{}
		for _, v := range []string{e.Scope, e.Environment, e.RecordedScope, e.SubjectRevision, e.Verdict} {
			if v != "" {
				details = append(details, domainDisplay(v, 300))
			}
		}
		if e.BaseRevision != "" {
			details = append(details, "base "+domainDisplay(e.BaseRevision, 120))
		}
		source := "#/manager/update/" + e.UpdateID
		if e.VerificationID != "" {
			source = "#/manager/verification/" + e.VerificationID
		}
		details = append(details, receiptLink(e.Summary, source))
		if e.Superseded != 0 {
			details = append(details, localizedDomain(current, "superseded", "已有更新记录"))
		}
		lines = append(lines, localizedDomain(current, "Evidence: ", "已有证据：")+strings.Join(details, " · ")+" · "+workLink(e.WorkTitle, e.WorkID))
	}
	for _, s := range plan.Steps {
		owner := strings.TrimSpace(s.Owner)
		if owner == "" {
			owner = localizedDomain(current, "unassigned", "待明确")
		}
		lines = append(lines, localizedDomain(current, "Next: ", "下一步：")+domainDisplay(s.Action, 800)+" · "+domainDisplay(owner, 120)+" · "+workLink(s.WorkTitle, s.WorkID))
	}
	if plan.Unavailable > 0 {
		lines = append(lines, localizedDomain(current, "Some references are no longer available in this group.", "部分引用已离开本组或失效，需核对计划。"))
	}
	return strings.Join(lines, "\n")
}
