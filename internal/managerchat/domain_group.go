package managerchat

import (
	"context"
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
