package cli

var targetFilters = []option{
	filter("target", "Target object ID"),
	filter("target-kind", "work, artifact, mission or manager"),
}

var executionFields = []option{
	field("target", "Target object ID"), field("target-kind", "work, artifact, mission or manager"),
	keyedField("work", "@work", "Work item ID"), keyedField("artifact", "@artifact", "Artifact ID"),
	keyedField("mission", "@mission", "Mission ID"), keyedField("manager", "@manager", "Manager identity"),
	field("role", "worker or manager"), field("profile", "Runtime profile"),
	field("session-id", "Saved session to resume"), field("prompt", "Execution instruction"),
	field("cwd", "Execution working directory"),
}

var scheduleFields = append(append([]option{}, executionFields...),
	field("skill", "Skill to invoke"), field("after", "One-time relative delay, such as 10m"),
	field("at", "One-time RFC3339 timestamp or local date-time"), field("every", "Fixed interval, such as 30m"),
	field("cron", "Five-field cron expression"), field("timezone", "IANA timezone, such as Asia/Shanghai"),
	field("request-id", "Stable identifier for retrying the same request"),
)

var executionCommands = []command{
	{name: "run dispatch", description: "Queue an execution or a batch of executions.", method: "POST", path: "/runs", bulk: "/runs/bulk",
		options: append(append([]option{}, executionFields...),
			toggle("urgent", "Prioritize this dispatch"), toggle("independent", "Request a separate manual Manager run"),
			field("request-id", "Stable identifier for retrying the same request")),
		example: "pmc run dispatch --manager default --independent --prompt 'Review the release plan' --request-id review-plan-1"},
	{name: "run list", description: "List queued and recorded executions.", method: "GET", path: "/runs", options: page("cursor", append(append([]option{}, targetFilters...), filter("status", "Execution status"))...)},
	{name: "run get", description: "Read the execution and its processing state.", method: "GET", path: "/runs/{id}", args: "id"},
	{name: "run cancel", description: "Cancel the selected execution.", method: "POST", path: "/runs/{id}/cancel", args: "id"},
	{name: "run takeover", description: "Take over the selected execution.", method: "POST", path: "/runs/{id}/takeover", args: "id"},
	{name: "run resume", description: "Resume automatic handling for the selected execution.", method: "POST", path: "/runs/{id}/resume", args: "id"},
	{name: "run reconcile", description: "Reconcile an execution with confirmed runtime facts.", method: "POST", path: "/runs/{id}/reconcile", args: "id", input: true,
		options: []option{toggle("confirmed-inactive", "Confirm the runtime is inactive"), toggle("retry", "Request a retry after reconciliation")}},
	{name: "schedule add", description: "Persist a one-time or recurring execution schedule.", method: "POST", path: "/schedules", input: true, options: scheduleFields,
		example: "pmc schedule add --after 10m --work W-123 --prompt 'Recheck the production service'"},
	{name: "schedule list", description: "List saved schedules.", method: "GET", path: "/schedules", options: page("cursor", append(append([]option{}, targetFilters...), filter("state", "Schedule state"))...)},
	{name: "schedule get", description: "Show a schedule and its next due time.", method: "GET", path: "/schedules/{id}", args: "id"},
	{name: "schedule update", description: "Patch an existing schedule.", method: "PATCH", path: "/schedules/{id}", args: "id", input: true,
		options: append(append([]option{}, scheduleFields...), field("state", "active, paused or cancelled"), keyedNumber("expected-revision", "revision", "Only edit this revision"))},
	{name: "schedule pause", description: "Pause future runs of a schedule.", method: "POST", path: "/schedules/{id}/pause", args: "id"},
	{name: "schedule resume", description: "Resume future runs of a schedule.", method: "POST", path: "/schedules/{id}/resume", args: "id"},
	{name: "schedule cancel", description: "Cancel future runs of a schedule.", method: "POST", path: "/schedules/{id}/cancel", args: "id"},
	{name: "session list", description: "List recorded native sessions.", method: "GET", path: "/sessions", options: page("cursor", filter("harness", "Native harness"), filter("host", "Runtime host"), filter("profile", "Runtime profile"))},
	{name: "session get", description: "Show the recorded reference for a native session.", method: "GET", path: "/sessions/{id}", args: "id"},
	{name: "event list", description: "List recorded events.", method: "GET", path: "/events", options: page("cursor", append(append([]option{}, targetFilters...), filter("kind", "Event kind"))...)},
	{name: "pending list", description: "List pending inputs by target.", method: "GET", path: "/pending", options: page("cursor", append(append([]option{}, targetFilters...), filter("state", "Pending state"), filter("scope", "Execution scope"))...)},
	{name: "runtime status", description: "Inspect available runtime profiles and capability.", method: "GET", path: "/runtime"},
	{name: "checkpoint", description: "Record this execution's handoff and optionally schedule a continuation.", method: "POST", path: "/checkpoint", input: true,
		options: []option{field("summary", "This execution's observed results"), field("next", "Continuation instructions. Use --after or --immediate to schedule them"),
			field("after", "Schedule a continuation after this duration"), toggle("immediate", "Request an immediate continuation"),
			toggle("replace", "Replace this execution's earlier checkpoint"), repeated("unprocessed", "unprocessed", "Pending input left unprocessed")},
		example: "pmc checkpoint --summary 'Checked the service' --next 'Recheck availability' --after 10m"},
}
