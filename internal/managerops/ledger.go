package managerops

func ledgerOperations() []Operation {
	workStatus := option("backlog", "open", "paused", "done", "cancelled")
	workEdit := merge(nil, "title outcome acceptance_md phase priority context_md continuation_md runtime_binding health health_reason cancel_reason", map[string]Field{
		"mission_id": reference("mission"), "parent_id": reference("work"), "status": workStatus,
	})
	artifactLink := map[string]Field{"id": required(reference("work")), "artifactID": required(reference("artifact"))}
	relation := option("produces", "related", "reference", "covers")
	artifactFilters := merge(page, "q kind project account sync_status management_mode freshness review merge mergeability verification deployment label external_label", map[string]Field{
		"personal_review": option("awaiting_review", "re_review", "reviewed", "review_satisfied", "unknown"),
		"environment":     environment, "audience": option("mine", "review", "all"), "hidden": option("true", "false", "any"),
		"platform": option("gitlab", "gerrit", "other", "all"),
		"view":     option("all", "open", "ready", "unrequested", "feedback", "pending", "unconfirmed", "merged", "unknown", "sync", "rollback"),
		"sort":     option("newest", "oldest", "updated", "observed", "title", "repo", "attention"),
		"work_id":  reference("work"), "primary_followup_work_id": reference("work"),
	})
	artifactEdit := merge(nil, "title project account runtime_binding", map[string]Field{
		"management_mode":       option("tracked", "managed"),
		"primary_followup_kind": option("", "work", "artifact"),
		"primary_followup_ref":  described(stringField, "Work ID or self for this artifact. An empty value clears the follow-up."),
		"hidden":                boolField, "labels_add": array(stringField), "labels_remove": array(stringField),
	})
	artifactCreate := merge(artifactEdit, "kind external_id", map[string]Field{
		"uri": required(described(stringField, "External artifact URI to register in PMC")), "work_id": reference("work"), "relation": option("", "produces", "related", "reference", "covers"),
	})
	verification := merge(nil, "environment observed_at request_id", map[string]Field{
		"target": reference("$target_kind"), "target_kind": option("", "artifact", "work"), "target_refs": array(reference("artifact|work")),
		"kind":        required(option("self_check", "test", "independent_review", "external_review", "acceptance", "deployment", "production_check")),
		"source_work": reference("work"), "supersedes": reference("verification"),
		"subject": object(fields("uri revision base_revision scope")), "reviewer": described(jsonObject, "Reviewer identity, e.g. {name: Reviewer}"),
		"independence": option("", "verified", "reported", "not_independent", "unknown"),
		"verdict":      required(stringField), "summary": required(stringField),
		"findings": jsonArray, "evidence": jsonArray,
		"details": jsonObject, "evidence_refs": array(stringField),
	})
	return []Operation{
		{Name: "list_work", Description: "List work by status, project, parent, operational state, or title", Method: get, Route: "/work",
			Query: merge(page, "q phase priority health", map[string]Field{"status": workStatus, "environment": environment,
				"mission_id": reference("mission"), "parent_id": reference("work"), "operational": operationalState, "unarranged": boolField})},
		{Name: "get_work", Description: "Read work instructions, status, dependencies and links", Method: get, Route: "/work/{id}", Path: recordPath("work"), Query: map[string]Field{"environment": environment}},
		{Name: "create_work", Description: "Record a work item with its desired outcome and instructions", Method: post, Route: "/work",
			Body: payload(merge(workEdit, "", map[string]Field{"title": required(stringField)}))},
		{Name: "update_work", Description: "Edit work, move it to another project, update instructions or change status", Method: patch, Route: "/work/{id}", Path: recordPath("work"),
			Body: payload(merge(workEdit, "", map[string]Field{"start_work": {Type: "boolean", Description: "Record a personal start only when the operator explicitly asks to start this Work."}, "expected_revision": revision}))},
		{Name: "batch_update_work", Description: "Apply a separate edit to each identified work item", Method: post, Route: "/work/bulk",
			Body: batch(merge(workEdit, "", map[string]Field{"id": required(reference("work")), "expected_revision": revision}))},
		{Name: "link_work_artifact", Description: "Link an artifact to work with a relationship and note", Method: post, Route: "/work/{id}/artifacts/{artifactID}", Path: artifactLink,
			Body: payload(map[string]Field{"relation": option("", "produces", "related", "reference", "covers"), "note": stringField})},
		{Name: "unlink_work_artifact", Description: "Remove the selected work–artifact relationship", Method: del, Route: "/work/{id}/artifacts/{artifactID}", Path: artifactLink,
			Query: map[string]Field{"relation": relation}},
		{Name: "add_work_dependency", Description: "Add a work dependency on another work item or an external reference", Method: post, Route: "/work/{id}/dependencies", Path: recordPath("work"),
			Body: payload(map[string]Field{"target": required(stringField), "note": stringField})},
		{Name: "remove_work_dependency", Description: "Remove a work dependency", Method: del, Route: "/work/{id}/dependencies", Path: recordPath("work"),
			Query: map[string]Field{"target": required(stringField)}},
		{Name: "list_artifacts", Description: "Search all imported artifacts, including history outside the active delivery window. For older authored MR/CR use audience=authored, merge=open and inactive_days. Use merge rather than view=open for historical records.", Method: get, Route: "/artifacts",
			Query: merge(artifactFilters, "", map[string]Field{
				"audience":      option("mine", "authored", "review", "all"),
				"inactive_days": described(intField, "Minimum elapsed days since the latest known SCM activity, including discovery. Excludes unknown dates."),
			})},
		{Name: "list_delivery", Description: "Read delivery or assigned review queues, including hidden and stale items when requested", Method: get, Route: "/delivery", Query: artifactFilters},
		{Name: "get_delivery_summary", Description: "Summarize outgoing delivery and assigned review queues", Method: get, Route: "/delivery/summary",
			Query: map[string]Field{"environment": environment}},
		{Name: "get_artifact", Description: "Read an artifact with delivery, review, verification and linked work details", Method: get, Route: "/artifacts/{id}", Path: recordPath("artifact"),
			Query: map[string]Field{"environment": environment}},
		{Name: "create_artifact", Description: "Register an external artifact, optionally linking it to work or enabling managed follow-up", Method: post, Route: "/artifacts", Body: payload(artifactCreate)},
		{Name: "update_artifact", Description: "Edit artifact labels, visibility, management, and its primary follow-up", Method: patch, Route: "/artifacts/{id}", Path: recordPath("artifact"),
			Body: payload(merge(artifactEdit, "", map[string]Field{"work_id": reference("work"), "relation": relation, "expected_revision": revision}))},
		{Name: "batch_update_artifacts", Description: "Set visibility, management, labels and follow-up for selected artifacts", Method: post, Route: "/artifacts/bulk",
			Body: batch(merge(artifactEdit, "", map[string]Field{"id": required(reference("artifact")), "expected_revision": revision}))},
		{Name: "refresh_artifact", Description: "Queue a fresh observation of a configured SCM artifact", Method: post, Route: "/artifacts/{id}/refresh", Path: recordPath("artifact")},
		{Name: "list_verifications", Description: "List evidence by target, kind, verdict, revision or environment", Method: get, Route: "/verifications",
			Query: merge(page, "q kind scope verdict revision base_revision independence", map[string]Field{
				"target": reference("$target_kind"), "target_kind": option("artifact", "work"), "environment": environment, "source_work": reference("work"),
			})},
		{Name: "get_verification", Description: "Read evidence and associated targets", Method: get, Route: "/verifications/{id}", Path: recordPath("verification")},
		{Name: "create_verification", Description: "Record verification or deployment evidence with a target or subject URI", Method: post, Route: "/verifications", Body: payload(verification)},
		{Name: "batch_create_verifications", Description: "Record multiple independent verification evidence entries", Method: post, Route: "/verifications/bulk", Body: batch(verification)},
		{Name: "link_verification_target", Description: "Link existing verification evidence to another artifact or work item", Method: post, Route: "/verifications/{id}/targets/{targetID}",
			Path: map[string]Field{"id": required(reference("verification")), "targetID": required(reference("artifact|work"))}},
	}
}
