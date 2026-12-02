---
name: pmc
description: Use Personal Mission Control to find shared responsibility, track delivery and evidence, read current execution context, and record durable handoffs.
---

# Personal Mission Control

Use `pmc` for shared business state. Run `pmc doctor --json` when connecting to a server or diagnosing a capability. An external agent can use it with the server URL selected by `--server` or local configuration. PMC can track work and delivery while an automatic runtime or a source-control connection is unavailable.

Start with the most specific relevant read.

```bash
pmc context --json
pmc overview --json
pmc activity --since 30m --json
pmc delivery --merge open --json
```

Read a named object for its source, context and revision before deciding what to write. Follow the returned cursor when checking a complete set. Use `pmc help` or the specific command's `--help` for supported fields.

- Create a WorkItem for a responsibility that deserves its own outcome and follow-through. Register a real MR, CR, document, or other result as an Artifact even when there is no WorkItem. Link produced artifacts to the responsible work. Use a related or covered relationship for shared evidence and release scope where appropriate.
- Use `pmc artifact get "$artifact_id" --json` to check cached facts, source and freshness. Refresh when available and verify the authoritative external system for important actions. Keep incomplete or unknown observations visible as such.
- Record verified evidence against the artifact's exact revision and the scope tested. Keep the original evidence available when a new revision arrives.
- Send only fields that changed. Pass the previously read `expected_revision` where required. On a conflict, read the latest version and reconsider the change. Use the same request ID and payload when retrying the same idempotent request after a lost response.
- Inspect the exit status and response for every batch. Resolve prerequisite writes before submitting dependent work or checkpointing. Batch decision writes are atomic. For batches with per-item receipts, retry only the items requiring retry.

Independent reads can run in parallel. Keep each response in its own file and check every exit status.

```bash
pmc_tmp=$(mktemp -d)
trap 'rm -rf "$pmc_tmp"' EXIT
pmc work list --status open --json > "$pmc_tmp/work.json" & work_pid=$!
pmc artifact list --merge open --json > "$pmc_tmp/delivery.json" & delivery_pid=$!
failed=0
wait "$work_pid" || failed=1
wait "$delivery_pid" || failed=1
test "$failed" -eq 0
```

Use the `manager` skill when coordinating multiple responsibilities and the `worker` skill when executing a scoped assignment.

## Proactive project follow-up

Within a delegated project, check evidence, update PMC, arrange the next check and continue authorized development work. A production investigation can use the project's read-only observability access. Scope log and metric queries to the service and time window at issue. Keep a short finding and an access-controlled evidence link in PMC. Omit credentials, personal data and raw log payloads from summaries that may appear in chat or a digest.

Production changes require a separate instruction for the specific action and target. This includes deploying, rolling back, restarting, changing configuration or data, and triggering a pipeline that applies those changes. Continue diagnosis and prepare the proposed action while awaiting that instruction.

Keep routine follow-up in PMC. A configured Feishu reply goes back to its originating message; an enabled digest goes to the group the operator selected for it. For other outreach, prepare a draft in PMC and obtain authorization covering its recipients and content before sending. A paired chat, a contact mentioned in a log, or an unattended run with messaging tools does not grant that authority. Keep the same limits when delegating, retrying or resuming.
