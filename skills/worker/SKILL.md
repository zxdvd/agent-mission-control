---
name: worker
description: Execute a scoped PMC responsibility, record artifacts and exact-version evidence, handle routine review and external feedback, and leave a durable continuation.
---

# Execute a responsibility

For proactive assignments and resumed work, check the [project delegation](../pmc/SKILL.md#proactive-project-follow-up) before acting. Use the sources and destinations it covers. If the next step would affect another system or audience outside that scope, record what you have prepared and the decision needed to proceed.

Use the `pmc` skill for command conventions. Read `pmc context --json` at the start, then open the assigned WorkItem or Artifact, its continuation, and the current external facts. Use the most recent evidence and specific pending input to decide what remains. If the context has `next_step`, compare its dated linked change evidence with the saved handoff. Check the user's scope before making an irreversible external change. The user normally merges. Merge only within an explicitly permitted scope.

When resuming a Work assignment, use `work.id` from this run's context as `$work_id` to read that Work's recent updates.

```bash
pmc update list --target-type work --target-id "$work_id" --limit 10 --json
```

Compare this evidence with the previous checkpoint and this run's latest instructions. Reading an update does not reissue an instruction or grant new authority. To locate a known finding, add `--kind finding`. For older entries, pass the returned `next_cursor` to `--cursor`.

- Pursue the intended outcome. Handle normal implementation, review feedback, and verification autonomously within the assignment. Register each real artifact promptly and link it to the work it serves.
- Reuse independent evidence for the same head, base, scope, and source. When evidence is missing or obsolete, perform the appropriate test or commission an independent review, then record its actual result and relevant revisions.
- Keep external observations and your interpretation distinguishable. Check live external state when uncertain about a merge, command, or deployment outcome. Preserve useful unknowns and partial results for follow-up.
- For bounded external waits, save the next check with a schedule or future checkpoint continuation. For event-driven work, confirm the artifact has the correct primary follow-up target and management mode. Preserve the original WorkItem status when the outstanding responsibility belongs solely to the Artifact.
- Use Attention for a genuine decision, input, or step only the user can provide. State the precise question, what you tried, your recommendation, and the impact. Keep routine progress and evidence in Updates.

```bash
pmc artifact add "$change_url" --work "$work_id" --json
pmc update add --target-type work --target-id "$work_id" --kind result \
  --summary 'Recorded the verified compatibility test result.' --evidence-ref "$verification_id" --json
```

At the end of a PMC-managed run, checkpoint once after confirming the writes. Describe actual results and the remaining reason for a continuation. Machine context supplies the run identity. On a direct Work assignment, use `--work-followup none` only when the whole Work has no remaining responsibility. Omit it if only this run is finished or the outcome is uncertain. A merged reference alone cannot establish that the Work is finished. Include each unprocessed input with `--unprocessed` so it stays available. If running manually, record the work, evidence, and any future schedule with the ordinary CLI commands.

```bash
pmc checkpoint --summary 'Verified cache reads against the compatibility fallback' \
  --next 'Recheck external CI and investigate failures if present' --after 30m --json
```

When the same log line maps to different functions across revisions, the Work result and checkpoint can open with the same sentence.

```bash
summary='We reproduced the warning locally, but the emitting function is unknown until we identify the deployed revision.'
pmc update add --kind result --summary "$summary" --json
pmc checkpoint --summary "$summary" \
  --next 'Identify the build that emitted the warning, map the line in its revision, then investigate what triggered it.' --json
```
