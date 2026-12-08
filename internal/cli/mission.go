package cli

import (
	"context"
	"encoding/json"
)

var projectFields = []option{
	field("title", "Mission title"),
	keyedField("parent", "parent_id", "Parent mission ID"), field("objective", "Mission objective"),
	field("success-criteria", "What successful completion means"), field("context-md", "Mission context"),
	field("status", "open, active, paused, done or cancelled"), number("priority", "Priority"),
	field("target-date", "Target date"), field("health", "Health assessment"), field("value", "Expected value"),
	field("followup-mode", "Project background drafting with the configured Manager model: off or draft"),
	field("default-cwd", "Absolute default working directory for a project on the runtime host"),
}

var missionFields = append(append([]option{}, projectFields...), field("kind", "goal, project or service"))
var clearDefaultDirectory = clearField("clear-default-cwd", "default_cwd", "Remove the saved default working directory")

var planFields = []option{
	field("title", "Plan title"), field("scope", "Scope of this plan"),
	field("period-start", "Start of the plan period (YYYY-MM-DD)"), field("period-end", "End of the plan period (YYYY-MM-DD)"),
	field("summary-md", "Plan summary"), field("expected-outcomes", "Planned outcomes"),
	field("status", "draft, active, closed or archived"), field("reason", "Reason for creating or replacing this plan"),
}

var planEntryFields = []option{
	field("target-type", "Type of the planned object"), field("target-id", "ID of the planned object"), field("title", "Entry title"),
	field("expected-outcome", "Expected outcome for this entry"),
	field("status", "candidate, committed, deferred, carried_over or done"),
	number("focus-order", "Order in the current focus list"),
	field("carryover-from", "Previous plan entry ID"), field("reason", "Reason for this decision"),
}

var attentionTargetFilters = []option{
	filter("target-type", "Target object type"), filter("target-id", "Target object ID"),
}

var attentionFields = []option{
	field("target-type", "Target object type"), field("target-id", "Target object ID"),
	field("question", "Question or decision needed"), field("context", "Background for the question"),
	field("recommendation", "Recommended answer"), field("impact", "Potential impact"),
	field("state", "open, resolved or withdrawn"), field("answer", "Explicit answer to the question"),
	field("reason", "Reason for withdrawing the question"), field("actor", "Source of this decision"),
	repeated("evidence-ref", "evidence_refs", "ID of an evidence record"),
}

var missionCommands = []command{
	{name: "project group-plan", description: "Read the saved plan of a project group.", method: "GET", path: "/missions/{id}/work-groups/{groupID}/plan", args: "id groupID"},
	{name: "project save-group-plan", description: "Save a complete project group plan with --input and its expected revision.", method: "PUT", path: "/missions/{id}/work-groups/{groupID}/plan", args: "id groupID", inputRequired: true},
	{name: "project groups", description: "List project categories and their Work.", method: "GET", path: "/missions/{id}/work-groups", args: "id"},
	{name: "project add-group", description: "Create a project category.", method: "POST", path: "/missions/{id}/work-groups", args: "id", input: true,
		options: []option{field("title", "Category name"), field("parent-id", "Top-level category ID for a subcategory")}},
	{name: "work group", description: "Move an existing Work into a category, or use an empty path to move it back to the project.", method: "PATCH", path: "/work/{id}/group", args: "id", input: true,
		options: []option{field("group-id", "Destination category ID"), repeated("path", "path", "Category path segment, in order"), field("project-id", "Expected project"), field("expected-group-id", "Previously observed category ID")}},

	{name: "project create", description: "Record a project and its default working directory.", method: "POST", path: "/missions", project: true,
		input: true, options: projectFields, example: "pmc project create --title 'Mobile build' --default-cwd /Users/me/mobile"},
	{name: "project list", description: "List project records and their default working directories.", method: "GET", path: "/missions", project: true,
		options: page("after", filter("q", "Search title and text"), filter("status", "Project status"), keyedFilter("parent", "parent_id", "Parent mission ID"),
			filter("plan-id", "Limit to projects related to this plan"), toggleFilter("include-work-counts", "Include linked work counts"))},
	{name: "project get", description: "Read a project and its saved working directory.", method: "GET", path: "/missions/{id}", args: "id", project: true},
	{name: "project update", description: "Update a project, including setting or clearing its default working directory.",
		method: "PATCH", path: "/missions/{id}", args: "id", input: true, project: true,
		options: append(append([]option{}, projectFields...), clearDefaultDirectory, number("expected-revision", "Only edit this revision")),
		example: "pmc project update PROJECT_ID --clear-default-cwd"},
	{name: "mission list", description: "List missions by status, kind, parent or related plan.", method: "GET", path: "/missions",
		options: page("after", filter("q", "Search title and text"), filter("status", "Mission status"), filter("kind", "Mission kind"),
			keyedFilter("parent", "parent_id", "Parent mission ID"), filter("plan-id", "Limit to missions related to this plan"),
			toggleFilter("include-work-counts", "Include linked work counts"))},
	{name: "mission get", description: "Read a mission's objective and context.", method: "GET", path: "/missions/{id}", args: "id"},
	{name: "mission add", description: "Record a goal, project or service.", method: "POST", path: "/missions", input: true, options: missionFields,
		example: "pmc mission add --title 'Improve delivery' --kind project"},
	{name: "mission update", description: "Patch an existing mission.", method: "PATCH", path: "/missions/{id}", args: "id", input: true,
		options: append(append([]option{}, missionFields...), clearDefaultDirectory, number("expected-revision", "Only edit this revision"))},
	{name: "plan list", description: "List plans.", method: "GET", path: "/plans",
		options: page("after", filter("q", "Search title and summary"), filter("status", "Plan status"), filter("scope", "Plan scope"),
			filter("window", "week, month or half"), toggleFilter("current", "Show current plans"))},
	{name: "plan get", description: "Read a plan and its entries.", method: "GET", path: "/plans/{id}", args: "id",
		options: []option{toggleFilter("include-related-missions", "Include a preview of related missions. Use mission list --plan-id for all pages")}},
	{name: "plan add", description: "Record a rolling plan.", method: "POST", path: "/plans", input: true, options: planFields,
		example: "pmc plan add --title 'This week' --period-start 2026-12-01 --period-end 2026-12-07"},
	{name: "plan update", description: "Patch an existing plan.", method: "PATCH", path: "/plans/{id}", args: "id", input: true,
		options: append(append([]option{}, planFields...), number("expected-revision", "Only edit this revision"))},
	{name: "plan entry list", description: "List entries for a plan.", method: "GET", path: "/plans/{plan}/entries", args: "plan", options: page("cursor")},
	{name: "plan entry get", description: "Read a specific plan entry.", method: "GET", path: "/plans/{plan}/entries/{entry}", args: "plan entry"},
	{name: "plan entry add", description: "Add a target or decision to a plan.", method: "POST", path: "/plans/{plan}/entries", args: "plan", input: true,
		options: planEntryFields, example: "pmc plan entry add P-123 --target-type mission --target-id M-321 --title 'Improve delivery'"},
	{name: "plan entry update", description: "Patch a plan entry.", method: "PATCH", path: "/plans/{plan}/entries/{entry}", args: "plan entry", input: true,
		options: append(append([]option{}, planEntryFields...), number("expected-revision", "Only edit this revision"))},
	{name: "attention list", description: "List questions requiring attention.", method: "GET", path: "/attentions",
		options: page("after", append(append([]option{}, attentionTargetFilters...), filter("state", "Attention state"), filter("q", "Search question and context"))...),
		example: "pmc attention list --state open --json"},
	{name: "attention get", description: "Read an attention item and its decision.", method: "GET", path: "/attentions/{id}", args: "id"},
	{name: "attention add", description: "Record a question or consequential decision.", method: "POST", path: "/attentions", input: true, options: attentionFields,
		example: "pmc attention add --target-type work --target-id W-123 --question 'Which migration window works?'"},
	{name: "attention update", description: "Update, resolve or withdraw an attention item.", method: "PATCH", path: "/attentions/{id}", args: "id", input: true,
		options: append(append([]option{}, attentionFields...), number("expected-revision", "Only edit this revision")),
		example: "pmc attention update N-123 --state resolved --answer 'Use the evening window' --expected-revision 2"},
	{name: "attention resolve", description: "Apply explicit answers and withdrawals in one transaction.", method: "POST", path: "/decisions/batch", wrapArray: "decisions",
		options: []option{field("request-id", "Stable identifier for retrying the same decision batch"), field("actor", "Source of the decisions")},
		example: "pmc attention resolve --input decisions.json --json"},
	{name: "update list", description: "List progress and evidence updates.", method: "GET", path: "/updates",
		options: page("after", append(append([]option{}, attentionTargetFilters...), filter("kind", "Update kind"), filter("q", "Search summary"))...)},
	{name: "update get", description: "Read a single update.", method: "GET", path: "/updates/{id}", args: "id"},
	{name: "update add", description: "Record progress, evidence, a result, or a silent execution milestone.", method: "POST", path: "/updates", input: true,
		options: []option{field("target-type", "Target object type"), field("target-id", "Target object ID"),
			field("kind", "progress, fact, finding, evidence, result, decision, highlight, or execution_started, execution_progress, execution_waiting, execution_blocked, execution_delivered"), field("summary", "Update summary"),
			field("actor", "Reporting executor for an external milestone; a PMC Worker uses its own Run identity"), repeated("evidence-ref", "evidence_refs", "ID of an evidence record")},
		example: "pmc update add --target-type work --target-id W-123 --kind progress --summary 'Review complete'"},
	{name: "highlights", description: "Read highlights and important results.", method: "GET", path: "/highlights",
		options: page("after", append(append([]option{}, attentionTargetFilters...), filter("q", "Search summary"))...)},
	{name: "update highlights", description: "Read highlights and important results.", method: "GET", path: "/highlights",
		options: page("after", append(append([]option{}, attentionTargetFilters...), filter("q", "Search summary"))...)},
}

func projectRevision(data []byte) (int, *failure) {
	var item struct {
		Kind     string `json:"kind"`
		Revision int    `json:"revision"`
	}
	if json.Unmarshal(data, &item) != nil || item.Kind == "" {
		return 0, failed("invalid_response", "the server did not return a project record")
	}
	if item.Kind != "project" {
		return 0, failed("not_a_project", "the selected mission is not a project")
	}
	return item.Revision, nil
}

func checkProjectUpdate(ctx context.Context, connection client, req *request) *failure {
	current, err := connection.request(ctx, "GET", req.path, nil, nil)
	if err != nil {
		return err
	}
	revision, err := projectRevision(current)
	if err != nil {
		return err
	}
	var payload map[string]json.RawMessage
	if decodeErr := json.Unmarshal(req.body, &payload); decodeErr != nil {
		return invalid("invalid_input", decodeErr.Error())
	}
	if revision < 1 {
		return failed("invalid_response", "the server did not return the project's revision")
	}
	if raw, provided := payload["expected_revision"]; provided {
		var expected int
		if json.Unmarshal(raw, &expected) != nil || expected < 1 {
			return invalid("invalid_arguments", "expected_revision must be a positive integer")
		}
		if revision != expected {
			return failed("revision_conflict", "The project changed. Run pmc project get and review the current revision.")
		}
		return nil
	}
	payload["expected_revision"], _ = json.Marshal(revision)
	req.body, _ = json.Marshal(payload)
	return nil
}
