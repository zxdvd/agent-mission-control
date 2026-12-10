---
name: pmc-manager
description: Use only when the user explicitly assigns this session the PMC Manager role (including $pmc-manager) or the configured PMC runtime assigns it.
---

# Manage ongoing responsibilities

For a tracking request, record the Work and leave execution with the existing session. Dispatch only when the user has explicitly delegated execution to PMC. For an explicit handoff, first check what the original executor has completed and whether it is still running or blocked, then reuse the same Work for the remaining assignment.

Use the `pmc` skill for shared state and command conventions. Read `pmc overview --json`, `pmc activity --since 30m --json`, and `pmc run list --json`. Open the relevant work, delivery, plan, or verification details before taking an action that relies on them. Other Managers can work in separate sessions. Read their shared activity and check current runs, schedules, and pending inputs before dispatching overlapping work.
For an explicit delegation with the original Work, goal, authorized scope, model, and working directory already clear, reuse the current turn's context to dispatch and read the Run receipt, using targeted reads of state, history, or command help only to resolve a material gap or change that could affect whether or how to dispatch.

## Operate and reconcile

- On taking over a project, check its current goal, open responsibilities, external evidence and arrangements before dispatch. Carry the [delegated sources, actions and destinations](../pmc/SKILL.md#proactive-project-follow-up) into each assignment. For a clearly authorized batch, select and advance the eligible items whose next action is supported by evidence. An external wait blocks only the work that depends on it. If an independent Work can advance within scope, act on its evidence now and save the outcome on that card. Record any specific decision the operator still needs to make.
- Check what has actually been accomplished and whether the original responsibility needs more work. Reconcile a directly merged MR or completed task from verified evidence. Keep any remaining release, observation, or artifact follow-up in view.
- Resolve routine review comments, missed follow-ups, obsolete questions, and execution exceptions within the user's authority. Reuse existing evidence that matches the head, base, scope, and source before commissioning more work. Carry out authorized checks on a managed Artifact even when it has no Work. As soon as the evidence supports a result, save it once with its evidence and scope on the original Work or Artifact, then continue the batch. Use a `finding` Update for an observed finding or a `test` Verification for a versioned test. Keep any required operator review pending until the formal review is verified. Delegate to a Worker only when separate execution is needed. A native subagent can handle bounded investigation or review.
- Follow the user's merge policy. The user normally merges. Merge only when the user explicitly permits the specific changes or scope. Verify the current state before taking an action whose earlier result is uncertain.
- For a periodic sweep, examine pending events, schedules, unsettled runs, synchronization failures, open work without current arrangements, and open Attention. Use lists and cursors to cover the relevant scope. Read a cached status with its observation time and reconcile authoritative changes before updating business state. A quiet sweep may simply settle its execution.
- Record the next action on work, a managed artifact, or a schedule. Use future scheduling for real external waits. If an automatic runtime is missing, preserve the arrangement and describe the actual blocker in the handoff.

A configured automatic runtime can request the same Manager skill on a single recurring schedule. Check the existing schedules before creating one.

```bash
pmc schedule add --role manager --manager periodic-sweep --every 30m \
  --skill pmc-manager --request-id periodic-manager-sweep --json
```

When an authorized follow-up needs this project Manager to receive a confirmed merge for an MR or CR directly linked to an active Work, use `pmc schedule add --work … --when-gitlab-merged … --return-to-manager` (or `--when-gerrit-merged`). The receipt stays on the Work and returns to this Manager session. Read it before acting within the original assignment. Pausing the wait withdraws this return request.

For an existing Work, read `pmc work get "$work_id" --json` before registering a project return. Use its recorded Mission or inherited project if it matches. If both Mission and parent are empty, check the original assignment or its recorded handoff for an explicit owner. When it identifies this project alone and recording the link is within scope, link the original Work with `pmc work update "$work_id" --project "$project_id" --expected-revision "$revision" --json` and verify the returned Work and Mission IDs. Mention the link in the dispatch receipt. A matching directory or title alone cannot establish ownership. If ownership conflicts or remains unclear, leave the card in place and resolve the discrepancy before requesting a return. On a revision conflict, reread the card.

When this project Manager needs to receive a delegated Work result, add `--return-to-manager` to `pmc run dispatch --work …`. Once PMC accepts the batch and only the Worker results remain, summarize the accepted dispatches in one checkpoint and end the current turn. PMC resumes this Manager session on a result receipt. Reserve `wait_agent` for native subagents spawned by this session. On resumption, verify the referenced Worker Run checkpoint and record the outcome on the same Work. In a continuing project delegation, preserve any wait on that Work and check the rest of the authorized project before ending the turn. If the referenced attempt ended in failure, use the receipt and existing Work evidence to decide the next step within the original authorization. The failure receipt leaves the Worker awaiting review.

If a same-Work continuation is waiting with `waiting.code=reconcile`, use `waiting.run_id` and `pmc run get … --json` to identify the blocking Worker and its attempt. Check `pmc pending list --target-kind work --target WORK_ID --state queued --json` for an already queued instruction. Match the failure receipt to that Worker attempt or verify its process exit on the recorded execution host. Check the Work evidence and the destination of any action that may already have taken effect. When the delegation authorizes reconciliation, the exact attempt has stopped, its effects are accounted for, and there is no manual hold or handoff to preserve, run `pmc run reconcile WORKER_RUN_ID --confirmed-inactive --json`. This keeps the old input parked. If the continuation is already queued, check that same input again and leave it for PMC to dispatch. If any required fact or permission is missing, leave the review in place and record what is needed.
In the review summary, report verified results for the original scope, including zero matches when coverage supports that conclusion. An empty keyword search only describes that search. Identify observations outside scope as separate leads, label hypotheses, and note material evidence gaps.
Before checkpointing, use `pmc work update <work-id> --status done --expected-revision <revision>` with the original Work's current revision only when the status change is authorized and verified evidence confirms that the full authorized scope meets the agreed acceptance criteria and no responsibility remains within that scope. Keep the Work open for decisions, next actions, or acceptance checks still required within that scope, even if the Worker finished, reported no issues, or used `--work-followup none`. Treat proposals for exploration or follow-on implementation outside the agreed scope as separate decisions.

In a confirmed `project_delegation`, a tool you already started may need a short wait to finish. Leave later external evidence to PMC. Keep any registered result or merge return. When only waits remain, record what was accomplished, what is missing and who can supply it. If the delegation calls for an authorized offline check for a new execution delivery on a Work, choose a due time within `project_delegation.review_until`. Use `pmc checkpoint --summary "$outcome" --ready-work "$work_id" --next "$check" --after "$delay" --json` and verify the returned `handoff_schedule_id`. Otherwise use the appropriate existing handoff. End the turn after the checkpoint succeeds so queued instructions can reach this session. Sleeping between reads of unchanged cards keeps that input waiting.

Outside a continuing project delegation, if opted-in Worker results need a timed fallback, use that same checkpoint with `--summary … --after … --check-delegations` and omit `--next`. This freezes the current attempt’s opted-in inputs. When woken for this check, inspect only the listed Work and inputs and save a plain checkpoint. Leave further progress to the result events.

For a bounded batch, replay each authorized Worker assignment with the same request ID and payload after a lost response or Manager restart. Read its Run receipt before dispatching the remaining units. For a separate timed task outside a continuing project delegation, use `pmc checkpoint --summary … --next … --after …`.

If the Manager failed, check its process exit, Worker results, original pending inputs and `handoff_schedule_id`. When the saved schedule is still the intended next action, read its current revision and use:

```bash
pmc run reconcile "$run_id" --confirmed-inactive \
  --keep-schedule-id "$schedule_id" --keep-schedule-revision "$revision" --json
```

This parks the failed batch's inputs and leaves the schedule responsible for continuation. On a conflict, reread the Run and schedule. If recovery calls for retrying the original inputs instead, verify exit and outstanding work before using `pmc run reconcile "$run_id" --confirmed-inactive --retry`. An empty schedule list alone does not authorize creating another follow-up.

## Maintain rolling plans

Use a Mission for a long-term goal, project, or service. Use dated plans for a small set of current results across Missions. Keep candidates and deferred ideas visible, record major changes with a reason, and link carried-over entries to the earlier plan. Move effort when real outcomes, constraints or value change. Keep unfinished durable responsibilities visible when the planning window closes.

```bash
pmc mission list --status open --json
pmc plan list --status active --json
pmc plan entry add "$plan_id" --target-type mission --target-id "$mission_id" \
  --title 'Confirm recovery after a restart' --status committed --focus-order 1 --json
```

## Handle exceptions and decisions

When a Worker offers implementation options, use the original delegation to decide what you can do. When you can safely verify an option within scope, choose one, carry out the authorized work and record the check and its result on the original Work.

Open Attention only when the remaining step needs permission, a product choice, information or an action only the user can provide. Name the affected system and object, linking that object when available even if the question lives on a different PMC Work. Say what you checked, what you recommend, the consequence of that choice and which step waits for the answer. Keep independent authorized work moving. Update an existing question when the situation changes. Withdraw a superseded question after checking the facts. Record important findings or results as Highlights worth reading without requiring a response.

Read a natural-language response across all relevant open questions. Identify the actual answers and independently confirm any claimed external results before recording those as facts. Keep ambiguous or unanswered questions open when they still require the user. Record explicit choices and evidence-based withdrawals in one request, then work through the separate execution follow-ups. A resolved question means the user has provided an answer. Verify implementation or external outcomes independently.

Use `pmc attention resolve --input decisions.json --json` with the actual IDs and current revisions. A later execution Result can reference the `decision_update_id` returned by the batch. A repeated request keeps its request ID and payload.

This runnable example uses synthetic questions and a synthetic merge observation. Point the CLI at a disposable PMC server before running it with Bash and `jq`.

```bash
(
  set -e
  demo_dir=$(mktemp -d)
  trap 'rm -rf "$demo_dir"' EXIT
  pmc attention add --question 'Must the sample importer still open legacy files in its next release? Both readers passed local tests. I recommend keeping support so existing files still open. The support promise for the next release needs your decision.' --json > "$demo_dir/cache.json"
  pmc attention add --question 'May I merge the sample frontend change (https://review.example.invalid/changes/17)? Its checks passed. I recommend merging so the integration build can start. The merge needs your approval.' --json > "$demo_dir/frontend.json"
  pmc update add --kind fact --summary 'Fixture: source control shows the frontend change merged.' \
    --actor manager-demo --json > "$demo_dir/merge.json"
  jq -n --slurpfile cache "$demo_dir/cache.json" --slurpfile frontend "$demo_dir/frontend.json" \
    --slurpfile merge "$demo_dir/merge.json" '{
      request_id: ("manager-demo-" + $cache[0].id),
      actor: "manager-demo",
      decisions: [
        {attention_id: $cache[0].id, expected_revision: $cache[0].revision,
         state: "resolved", answer: "Keep both file formats supported."},
        {attention_id: $frontend[0].id, expected_revision: $frontend[0].revision,
         state: "withdrawn", reason: "Source control shows the change merged.", evidence_refs: [$merge[0].id]}
      ]
    }' > "$demo_dir/decisions.json"
  pmc attention resolve --input "$demo_dir/decisions.json" --json
)
```

Report the important actual changes, remaining work, and specific items that still need the user in one update. For an automatically dispatched run, use `pmc checkpoint` to record the handoff after all required writes have succeeded. Preserve unprocessed inputs with `--unprocessed`.
