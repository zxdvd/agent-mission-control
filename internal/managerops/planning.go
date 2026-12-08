package managerops

func overviewOperations() []Operation {
	return []Operation{
		{Name: "get_health", Description: "Check PMC database availability", Method: get, Route: "/healthz"},
		{Name: "get_diagnostics", Description: "Read PMC server, SCM and runtime diagnostics", Method: get, Route: "/doctor"},
		{Name: "get_overview", Description: "Read the current workspace overview", Method: get, Route: "/overview", Query: map[string]Field{"limit": page["limit"]}},
		{Name: "get_proactive_review", Description: "Read current evidence-backed suggestions for explicitly awaited GitLab merges", Method: get, Route: "/overview/proactive-review"},
		{Name: "get_work_desk", Description: "Read operational work queues and attention counts", Method: get, Route: "/overview/desk", Query: map[string]Field{
			"state": option("all", "current", "running", "waiting", "queued", "reconcile", "other"), "limit": page["limit"], "offset": intField,
			"focus_offset": described(intField, "Offset into committed entries in active weekly plans"),
		}},
		{Name: "get_navigation_counts", Description: "Read open items and other workspace navigation counts", Method: get, Route: "/navigation/counts"},
		{Name: "search", Description: "Search PMC records by name, title, ID, or summary", Method: get, Route: "/search", Query: merge(page, "q", map[string]Field{
			"kind": option("mission", "plan", "work", "artifact", "verification", "run", "schedule", "attention", "update"),
		})},
		{Name: "list_activity", Description: "Read workspace activity or the timeline of a record", Method: get, Route: "/activity", Query: merge(page, "kind actor since object_id target after_id", map[string]Field{
			"category": option("all", "feed", "results", "external", "operations", "planning"), "order": option("desc"),
		})},
	}
}

var operationalState = option("all", "running", "waiting", "queued", "reconcile", "other")

func planningOperations() []Operation {
	planned := merge(page, "q after", nil)
	missionEdit := merge(nil, "objective success_criteria context_md value target_date health", map[string]Field{
		"parent_id": reference("mission"), "kind": option("goal", "project", "service"), "title": stringField,
		"status": option("open", "active", "paused", "done", "cancelled"), "priority": intField,
		"followup_mode": described(option("off", "draft"), "Project-only automatic drafting using the configured Manager model. Enable only at the operator’s request."),
		"default_cwd":   described(stringField, "Absolute runtime-host directory for a project; empty clears it"),
	})
	planEdit := merge(nil, "title scope period_start period_end summary_md expected_outcomes reason", map[string]Field{
		"status": option("draft", "active", "closed", "archived"),
	})
	entryEdit := merge(nil, "title expected_outcome reason", map[string]Field{
		"target_type": option("", "mission", "work", "artifact"), "target_id": reference("$target_type"),
		"status":      option("candidate", "committed", "deferred", "carried_over", "done"),
		"focus_order": intField, "carryover_from": reference("plan_entry"),
	})
	groupPath := merge(recordPath("project"), "", map[string]Field{"groupID": required(stringField)})
	entryPath := map[string]Field{"id": required(reference("plan")), "entryID": required(reference("plan_entry"))}
	attentionEdit := merge(nil, "context recommendation impact answer reason", map[string]Field{
		"target_type": stringField, "target_id": reference("$target_type"), "question": stringField,
		"state": option("open", "resolved", "withdrawn"), "evidence_refs": array(stringField),
	})
	updateEdit := merge(nil, "target_type", map[string]Field{
		"target_id": reference("$target_type"), "kind": option("progress", "fact", "finding", "evidence", "result", "decision", "highlight"),
		"summary": required(stringField), "evidence_refs": array(stringField), "run_id": reference("run"),
	})
	updateFilters := merge(planned, "target_type target_id actor run_id", nil)
	return []Operation{
		{Name: "list_missions", Description: "Find projects, goals and services", Method: get, Route: "/missions", Query: merge(planned, "", map[string]Field{
			"view": option("summary"), "include_work_counts": boolField, "status": missionEdit["status"], "kind": missionEdit["kind"], "parent_id": missionEdit["parent_id"],
			"plan_id": described(reference("plan"), "Limit to missions related directly or through work in this plan"),
		})},
		{Name: "get_mission", Description: "Read a project, goal or service", Method: get, Route: "/missions/{id}", Path: recordPath("mission")},
		{Name: "create_mission", Description: "Create a project, goal or service. Use kind project for a project.", Method: post, Route: "/missions",
			Body: payload(merge(missionEdit, "", map[string]Field{"title": required(stringField)}))},
		{Name: "update_mission", Description: "Edit a project, goal or service, including status and project directory", Method: patch, Route: "/missions/{id}", Path: recordPath("mission"),
			Body: payload(merge(missionEdit, "", map[string]Field{"expected_revision": revision}))},
		{Name: "get_group_plan", Description: "Read the saved goal, scoped evidence and next steps for one project category by ID or exact unique name.", Method: get, Route: "/missions/{id}/work-groups/{groupID}/plan", Path: groupPath},
		{Name: "save_group_plan", Description: "Save an explicitly requested project group plan or correction. Preserve other steps and evidence. No execution or delegation.", Method: put, Route: "/missions/{id}/work-groups/{groupID}/plan", Path: groupPath, Body: payload(map[string]Field{
			"expected_revision": required(intField), "goal": required(stringField),
			"steps":    required(array(object(map[string]Field{"work_id": required(reference("work")), "action": required(stringField), "owner": stringField}))),
			"evidence": required(array(object(map[string]Field{"work_id": required(reference("work")), "scope": required(stringField), "update_id": stringField, "verification_id": stringField}))),
		})},
		{Name: "list_project_work_groups", Description: "Read a project's existing categories and the current location of each Work", Method: get,
			Route: "/missions/{id}/work-groups", Path: recordPath("project")},
		{Name: "create_project_work_group", Description: "Create one explicitly requested category in a project; parent_id is an existing top-level category ID", Method: post,
			Route: "/missions/{id}/work-groups", Path: recordPath("project"), Body: payload(map[string]Field{"title": required(stringField), "parent_id": stringField})},
		{Name: "move_work_group", Description: "Move one existing Work within its own project. Supply an existing group_id or a path of one or two names; an empty path moves it directly under the project.", Method: patch,
			Route: "/work/{id}/group", Path: recordPath("work"), Body: payload(map[string]Field{
				"path": array(stringField), "group_id": stringField, "project_id": reference("project"), "expected_group_id": stringField,
			})},
		{Name: "list_plans", Description: "List plans by period, window or current status", Method: get, Route: "/plans", Query: merge(planned, "status scope period_start period_end", map[string]Field{
			"window": option("week", "month", "half"), "current": boolField,
		})},
		{Name: "get_plan", Description: "Read a plan and its first page of entries. Use list_missions with plan_id for all related missions.", Method: get, Route: "/plans/{id}", Path: recordPath("plan"),
			Query: map[string]Field{"include_related_missions": boolField}},
		{Name: "create_plan", Description: "Create a plan for a date range", Method: post, Route: "/plans", Body: payload(merge(planEdit, "", map[string]Field{
			"period_start": required(stringField), "period_end": required(stringField),
		}))},
		{Name: "update_plan", Description: "Edit, close or archive a plan", Method: patch, Route: "/plans/{id}", Path: recordPath("plan"),
			Body: payload(merge(planEdit, "", map[string]Field{"expected_revision": revision}))},
		{Name: "list_plan_entries", Description: "List entries of a specific plan in focus order", Method: get, Route: "/plans/{id}/entries", Path: recordPath("plan"), Query: merge(page, "after", nil)},
		{Name: "get_plan_entry", Description: "Read an entry in a specific plan", Method: get, Route: "/plans/{id}/entries/{entryID}", Path: entryPath},
		{Name: "create_plan_entry", Description: "Add a plan entry with a title or linked project, work or artifact", Method: post, Route: "/plans/{id}/entries", Path: recordPath("plan"),
			Body: payload(entryEdit)},
		{Name: "update_plan_entry", Description: "Edit, commit, defer, carry over or complete a plan entry", Method: patch, Route: "/plans/{id}/entries/{entryID}", Path: entryPath,
			Body: payload(merge(entryEdit, "", map[string]Field{"expected_revision": revision}))},
		{Name: "list_attentions", Description: "List questions, decisions and other attention items", Method: get, Route: "/attentions", Query: merge(planned, "state target_type target_id actor", nil)},
		{Name: "get_attention", Description: "Read a question or decision", Method: get, Route: "/attentions/{id}", Path: recordPath("attention")},
		{Name: "create_attention", Description: "Record an open question for a decision", Method: post, Route: "/attentions",
			Body: payload(merge(attentionEdit, "", map[string]Field{"question": required(stringField)}))},
		{Name: "update_attention", Description: "Edit, reopen, answer or withdraw a question", Method: patch, Route: "/attentions/{id}", Path: recordPath("attention"),
			Body: payload(merge(attentionEdit, "", map[string]Field{"expected_revision": revision}))},
		{Name: "apply_decisions", Description: "Record decisions and related progress as one atomic batch", Method: post, Route: "/decisions/batch", Body: payload(merge(nil, "request_id", map[string]Field{
			"decisions": array(object(merge(nil, "answer reason", map[string]Field{
				"attention_id": required(reference("attention")), "expected_revision": revision,
				"state": required(option("resolved", "withdrawn")), "evidence_refs": array(stringField),
			}))), "updates": array(object(updateEdit)),
		}))},
		{Name: "list_updates", Description: "List progress, findings, evidence, decisions and other updates", Method: get, Route: "/updates", Query: merge(updateFilters, "kind", nil)},
		{Name: "get_update", Description: "Read an update", Method: get, Route: "/updates/{id}", Path: recordPath("update")},
		{Name: "create_update", Description: "Record progress, a finding, evidence, a result or a highlight", Method: post, Route: "/updates", Body: payload(updateEdit)},
		{Name: "list_highlights", Description: "Read important results and highlights", Method: get, Route: "/highlights", Query: updateFilters},
	}
}
