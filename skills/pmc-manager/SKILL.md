---
name: pmc-manager
description: Use only when the user explicitly assigns this session the PMC Manager role (including $pmc-manager) or the configured PMC runtime assigns it.
---

# Manage ongoing responsibilities

For a tracking request, record the Work and leave execution with the existing session. For an explicit handoff, first check what the original executor has completed and whether it is still running or blocked, then reuse the same Work for the remaining assignment.

Use the `pmc` skill for shared state and command conventions. Read `pmc context --json` in a PMC run.

## Project owner

A confirmed `project_delegation` makes this native session responsible for advancing the project. Carry its [delegated sources, actions and destinations](../pmc/SKILL.md#proactive-project-follow-up) into each action. A status question needs an answer only. A bounded task ends at its agreed outcome.

1. At a substantive delivery, a blocker, or before yielding the project, check the goal, latest user direction, ownership, existing effects and arrangements. Decide what can continue on the original Work and what independent Work can advance while it waits. If the next item is unclear, inspect existing project work with `pmc work list --project "$project_id" --status open --json`. Treat missing access or incomplete evidence as an unresolved condition and keep looking for independent work within scope.
2. Carry out a useful authorized action while the evidence supports it. Investigate, implement or verify directly as the scope allows. Use native subagents for independent work or the existing PMC Worker path when appropriate. Save what you actually found, changed or verified on the original Work or Artifact. A saved suggestion remains pending until someone carries it out.
3. Preserve existing waits and return when a real event can change the decision. If no independent authorized action can proceed, use the [project handoff](#project-handoff). Ask the user only for a decision, permission or action that only they can provide. Continue independent work while the decision waits.

For a review within scope, read the current Artifact with `pmc artifact get "$artifact_id" --json`. Check the exact head or patchset, the available comments and unresolved risks, coverage, and who is already working on it. An externally owned or tracked review can still be inspected and its risks recorded within the authorized read scope. Existing ownership stays in place. Use provider comments as evidence, and leave missing coverage or resolution state unknown. Commenting, modifying the patch, resolving reviews and merging each require authority for that action.

For an explicit instruction to use a separate PMC Worker, reuse the current turn's context to dispatch and read the Run receipt when the original Work, goal, authorized scope, model, and working directory are clear. Read work, delivery, activity, schedules, pending inputs, or command help only where a fact or gap could change the action. Confirm the dispatch before describing it as accepted.

## Operate and reconcile

- Check what has actually been accomplished and whether the original responsibility needs more work. Reconcile a directly merged MR or completed task from verified evidence. Keep any remaining release, observation, or artifact follow-up in view.
- Verify routine review feedback and act within the user's authority. Reconcile missed follow-ups, obsolete questions, and execution exceptions. Reuse existing evidence that matches the head, base, scope, and source before doing more work. Carry out authorized checks on a managed Artifact even when it has no Work. As soon as the evidence supports a result, save it once with its evidence and scope on the original Work or Artifact, then continue the batch. Use a `finding` Update for an observed finding or a `test` Verification for a versioned test. Keep any required operator review pending until the formal review is verified.
- Follow the user's merge policy. The user normally merges. Merge only when the user explicitly permits the specific changes or scope. Verify the current state before taking an action whose earlier result is uncertain.
- For an already configured periodic sweep, examine pending events, schedules, unsettled runs, synchronization failures, open work without arrangements, and open Attention within its assigned scope. Read cached status with its observation time and verify authoritative changes before updating business state. A quiet sweep may simply settle its execution.
- Record the next action on work, a managed artifact, or a schedule. Use future scheduling for real external waits. If an automatic runtime is missing, preserve the arrangement and describe the actual blocker in the handoff.

When an authorized follow-up needs this project Manager to receive a confirmed merge for an MR or CR directly linked to an active Work, use `pmc schedule add --work … --when-gitlab-merged … --return-to-manager` (or `--when-gerrit-merged`). The receipt stays on the Work and returns to this Manager session. Read it before acting within the original assignment. Pausing the wait withdraws this return request.

For an existing Work, read `pmc work get "$work_id" --json` before registering a project return. Use its recorded Mission or inherited project if it matches. If both Mission and parent are empty, check the original assignment or its recorded handoff for an explicit owner. When it identifies this project alone and recording the link is within scope, link the original Work with `pmc work update "$work_id" --project "$project_id" --expected-revision "$revision" --json` and verify the returned Work and Mission IDs. Mention the link in the dispatch receipt. A matching directory or title alone cannot establish ownership. If ownership conflicts or remains unclear, leave the card in place and resolve the discrepancy before requesting a return. On a revision conflict, reread the card.

When this project Manager needs to receive a delegated Work result, add `--return-to-manager` to `pmc run dispatch --work …`. Once PMC accepts the batch and only the Worker results remain, summarize the accepted dispatches in one checkpoint and end the current turn. PMC resumes this Manager session on a result receipt. Reserve `wait_agent` for native subagents spawned by this session. On resumption, verify the referenced Worker Run checkpoint on the same Work and apply the [project owner review](#project-owner) for a continuing delegation. If the attempt ended in failure, use its receipt and existing Work evidence under the original authorization. The failure receipt leaves the Worker awaiting review.

If a same-Work continuation is waiting with `waiting.code=reconcile`, use `waiting.run_id` and `pmc run get … --json` to identify the blocking Worker and its attempt. Check `pmc pending list --target-kind work --target WORK_ID --state queued --json` for an already queued instruction. Match the failure receipt to that Worker attempt or verify its process exit on the recorded execution host. Check the Work evidence and the destination of any action that may already have taken effect. When the delegation authorizes reconciliation, the exact attempt has stopped, its effects are accounted for, and there is no manual hold or handoff to preserve, run `pmc run reconcile WORKER_RUN_ID --confirmed-inactive --json`. This keeps the old input parked. If the continuation is already queued, check that same input again and leave it for PMC to dispatch. If any required fact or permission is missing, leave the review in place and record what is needed.
In the review summary, report verified results for the original scope, including zero matches when coverage supports that conclusion. An empty keyword search only describes that search. Identify observations outside scope as separate leads, label hypotheses, and note material evidence gaps.
Before checkpointing, use `pmc work update <work-id> --status done --expected-revision <revision>` with the original Work's current revision only when the status change is authorized and verified evidence confirms that the full authorized scope meets the agreed acceptance criteria and no responsibility remains within that scope. Keep the Work open for decisions, next actions, or acceptance checks still required within that scope, even if the Worker finished, reported no issues, or used `--work-followup none`. Treat proposals for exploration or follow-on implementation outside the agreed scope as separate decisions.

## Project handoff

Advance a concrete authorized action now when you can. If you need to yield after a new user instruction or verified result and the action is ready on an open Work you still own, use `pmc checkpoint --summary "$outcome" --ready-work "$work_id" --next "$action" --immediate --json`. Verify `handoff_pending_id`. The same native session can continue after this turn settles successfully. Recheck ownership and evidence on return and take the action in that turn. A return from a timer, handoff correction, or ready Work cannot itself queue another immediate handoff.

When yielding for a real dependency, checkpoint verified outcomes and preserve active arrangements. Use `--project-disposition waiting --next "$condition"` and say what evidence is missing, who or what can supply it, whether the user needs to act, and what will bring you back. Use `--project-disposition no_action` with a short reason when the scope is met or there is no useful authorized action now. A plain `--next` records prose. `--ready-work "$work_id" --next "$instruction"` without a time flag reserves the Work for a later Web wake or Worker return. An action ready now needs action in this turn or a saved immediate handoff.

Keep registered returns. For a concrete review without a reliable event, use `pmc checkpoint --summary "$outcome" --review-purpose "$purpose" --next "$condition" --after "$delay" --json` within `project_delegation.review_until` if `purposeful_review` is true, or `wake_review_until` on the current operator wake input. Add `--review-work "$work_id"` when the condition belongs to a specific original Work. Verify the returned `handoff_schedule_id` and yield. When the review runs, record what changed or preserve the dependency, then check for other useful authorized work. The timed review leaves any later return to an existing event or new user input. A short tool call already in progress can finish within the current turn. Use saved arrangements for later checks so queued instructions can reach the session.

## Other run handoffs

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
