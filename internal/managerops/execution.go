package managerops

func executionOperations() []Operation {
	executionTarget := option("", "work", "artifact", "mission", "manager")
	targetFilters := map[string]Field{"target_kind": executionTarget, "target": reference("$target_kind")}
	dispatch := merge(nil, "prompt model model_preset model_effort model_reason request_id", map[string]Field{
		"target_kind": executionTarget, "target": reference("$target_kind"),
		"project_id": described(reference("project"), "For a project Manager, use role=manager, target_kind=manager and the project ID here. Omit target for the default Manager. A mission-scoped execution uses target_kind=mission and target without project_id."),
		"role":       option("", "worker", "manager"), "profile": option("", "codex", "dsh"), "session_id": reference("session"),
		"cwd":        described(stringField, "Absolute execution-host working directory"),
		"model_role": described(stringField, "A model purpose from the current model settings"), "model_locked": boolField,
	})
	run := merge(dispatch, "", map[string]Field{"prompt": required(stringField), "urgent": boolField, "independent": boolField})
	schedule := merge(dispatch, "skill at after every cron timezone", map[string]Field{"state": option("active", "paused", "cancelled")})
	scheduleControl := object(map[string]Field{"revision": described(intField, "Only change this saved revision. Required for Gerrit merge waits")})
	modelPreset := object(map[string]Field{
		"id": required(stringField), "profile": required(option("codex", "dsh")), "model": required(stringField), "effort": stringField,
		"launcher": described(stringField, "Host-approved Codex Worker launcher alias"),
	})
	return []Operation{
		{Name: "list_runs", Description: "List queued, active, past or reconciliation-needed runs", Method: get, Route: "/runs",
			Query: merge(merge(page, "status", targetFilters), "", map[string]Field{"active": boolField, "reconcile": boolField,
				"in_progress": described(boolField, "Limit runs to starting and running")})},
		{Name: "get_run", Description: "Read execution status, checkpoint and queue diagnostics", Method: get, Route: "/runs/{id}", Path: recordPath("run")},
		{Name: "create_run", Description: "Queue a PMC run for a user-requested task using the prompt as work instructions", Method: post, Route: "/runs", Body: payload(merge(run, "", map[string]Field{"review_until": described(stringField, "Optional on a continuing Web delegation only. Use the operator's explicit offline review deadline in RFC3339 with timezone; omit if unspecified."), "ongoing_project": described(boolField, "Web only. Propose only when this user explicitly delegates continuing project responsibility across turns, with a clear project, goal, allowed actions and destination. A one-time confirmation binds their original text.")}))},
		{Name: "batch_create_runs", Description: "Queue multiple PMC runs", Method: post, Route: "/runs/bulk",
			Body: &Field{Type: "nonempty_array", Required: true, Items: payload(run)}},
		{Name: "cancel_run", Description: "Cancel a queued run or stop an active attempt through the configured runtime", Method: post, Route: "/runs/{id}/cancel", Path: recordPath("run"), Confirm: true},
		{Name: "takeover_run", Description: "Pause automatic handling of a run for manual takeover", Method: post, Route: "/runs/{id}/takeover", Path: recordPath("run")},
		{Name: "resume_run", Description: "Resume automatic handling of a manually held run", Method: post, Route: "/runs/{id}/resume", Path: recordPath("run")},
		{Name: "reconcile_run", Description: "Record confirmation that an old attempt has stopped and optionally retry unprocessed input", Method: post, Route: "/runs/{id}/reconcile",
			Path: recordPath("run"), Confirm: true, Body: payload(map[string]Field{"confirmed_inactive": required(boolField), "retry": boolField,
				"keep_schedule_id": described(reference("schedule"), "Failed Manager's checkpoint schedule to preserve instead of retrying"), "keep_schedule_revision": described(intField, "Reviewed revision of the schedule to preserve")})},
		{Name: "list_schedules", Description: "List saved schedules, including merge waits", Method: get, Route: "/schedules",
			Query: merge(merge(page, "state status timing_kind", nil), "", targetFilters)},
		{Name: "get_schedule", Description: "Read schedule settings, merge wait outcome and latest run receipt", Method: get, Route: "/schedules/{id}", Path: recordPath("schedule")},
		{Name: "create_schedule", Description: "Schedule a prompt or Skill with at, after, every or cron, or wait once for a linked GitLab MR or Gerrit CR to record a read-only merge receipt on its Work. Only when the current user explicitly names this Manager as reviewer, a Work, a time, and the allowed follow-up, set review_by=origin_manager with that Work and one at/after time. Omit prompt and execution options. Clarify any missing part.", Method: post, Route: "/schedules",
			Body: payload(merge(schedule, "", map[string]Field{
				"review_by":          described(option("origin_manager"), "Only when the current user explicitly asks this global Manager to review a particular Work at one agreed time and specifies the permitted follow-up. Use target_kind work, target, at or after and optional timezone. Do not supply a prompt, execution options or sender identity."),
				"when_gitlab_merged": described(reference("artifact"), "Exact linked GitLab MR Artifact ID; use only with a Work target and optional request_id"),
				"when_gerrit_merged": described(reference("artifact"), "Exact linked Gerrit CR Artifact ID; use only with a Work target and optional request_id"),
			}))},
		{Name: "update_schedule", Description: "Edit a schedule or change its state with the saved revision", Method: patch, Route: "/schedules/{id}", Path: recordPath("schedule"),
			Body: payload(merge(schedule, "", map[string]Field{"revision": revision}))},
		{Name: "pause_schedule", Description: "Pause a schedule", Method: post, Route: "/schedules/{id}/pause", Path: recordPath("schedule"), Body: &scheduleControl},
		{Name: "resume_schedule", Description: "Resume a schedule", Method: post, Route: "/schedules/{id}/resume", Path: recordPath("schedule"), Body: &scheduleControl},
		{Name: "cancel_schedule", Description: "Cancel a schedule or withdraw a queued merge check", Method: post, Route: "/schedules/{id}/cancel", Path: recordPath("schedule"), Body: &scheduleControl, Confirm: true},
		{Name: "list_sessions", Description: "List registered execution sessions by runtime and host", Method: get, Route: "/sessions", Query: merge(page, "host harness profile", nil)},
		{Name: "get_session", Description: "Read the PMC details of a registered session", Method: get, Route: "/sessions/{id}", Path: recordPath("session")},
		{Name: "list_events", Description: "List events observed by PMC", Method: get, Route: "/events", Query: merge(page, "kind", targetFilters)},
		{Name: "list_pending", Description: "List pending execution inputs and why they are waiting", Method: get, Route: "/pending", Query: merge(page, "state scope", targetFilters)},
		{Name: "get_continuation_context", Description: "Read continuation context for a work item or mission", Method: get, Route: "/context",
			Query: map[string]Field{"work_id": reference("work"), "mission_id": reference("mission"), "limit": page["limit"]}},
		{Name: "get_runtime", Description: "Read runtime readiness and queue configuration", Method: get, Route: "/runtime"},
		{Name: "get_runtime_concurrency", Description: "Read execution concurrency limits and revision", Method: get, Route: "/runtime/concurrency"},
		{Name: "update_runtime_concurrency", Description: "Change ordinary or urgent worker slot limits", Method: patch, Route: "/runtime/concurrency",
			Body: payload(map[string]Field{"work": intField, "urgent": intField, "revision": required(revision)})},
		{Name: "get_model_settings", Description: "Read model guidance, presets and role defaults", Method: get, Route: "/settings/models"},
		{Name: "update_model_settings", Description: "Save model guidance, replace presets or edit role defaults", Method: patch, Route: "/settings/models",
			Body: payload(map[string]Field{
				"revision": required(revision), "guidance": stringField, "presets": array(modelPreset),
				"defaults": object(fields("manager worker reviewer")),
				"roles": described(array(object(map[string]Field{
					"id": required(stringField), "preset_id": required(stringField), "description": stringField,
				})), "Replace custom model purposes. Include the revision of the list read and preserve other entries when editing one"),
			})},
	}
}
