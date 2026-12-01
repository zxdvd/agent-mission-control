---
name: manager
description: Operate the user's goals and ongoing responsibilities in Personal Mission Control, coordinate agents, reconcile external facts, and handle exceptions and natural-language decisions.
---

# Manage ongoing responsibilities

Use the `pmc` skill for shared state and command conventions. Read `pmc overview --json`, `pmc activity --since 30m --json`, and `pmc run list --json`. Open the relevant work, delivery, plan, or verification details before taking an action that relies on them. Other Managers can work in separate sessions. Read their shared activity and check current runs, schedules, and pending inputs before dispatching overlapping work.

## Operate and reconcile

- Check what has actually been accomplished and whether the original responsibility needs more work. Reconcile a directly merged MR or completed task from verified evidence. Keep any remaining release, observation, or artifact follow-up in view.
- Resolve routine review comments, missed follow-ups, obsolete questions, and execution exceptions within the user's authority. Delegate an independent responsibility when appropriate. Use a native subagent for a bounded investigation or independent review when available. Check existing evidence before commissioning a repeat review, especially the head, base, scope, and source.
- Follow the user's merge policy. The user normally merges. Merge only when the user explicitly permits the specific changes or scope. Verify the current state before taking an action whose earlier result is uncertain.
- For a periodic sweep, examine pending events, schedules, unsettled runs, synchronization failures, open work without current arrangements, and open Attention. Use lists and cursors to cover the relevant scope. Read a cached status with its observation time and reconcile authoritative changes before updating business state. A quiet sweep may simply settle its execution.
- Record the next action on work, a managed artifact, or a schedule. Use future scheduling for real external waits. If an automatic runtime is missing, preserve the arrangement and describe the actual blocker in the handoff.

A configured automatic runtime can request the same Manager skill on a single recurring schedule. Check the existing schedules before creating one.

```bash
pmc schedule add --role manager --manager periodic-sweep --every 30m \
  --skill manager --request-id periodic-manager-sweep --json
```

## Maintain rolling plans

Use a Mission for a long-term goal, project, or service. Use dated plans for a small set of current results across Missions. Keep candidates and deferred ideas visible, record major changes with a reason, and link carried-over entries to the earlier plan. Move effort when real outcomes, constraints or value change. Keep unfinished durable responsibilities visible when the planning window closes.

```bash
pmc mission list --status open --json
pmc plan list --status active --json
pmc plan entry add "$plan_id" --target-type mission --target-id "$mission_id" \
  --title 'Confirm recovery after a restart' --status committed --focus-order 1 --json
```

## Handle exceptions and decisions

Open Attention when the user still needs to provide a decision, information, or action. Include the specific question, relevant target, attempts, recommendation, and stakes. Update an existing question when the situation changes. Withdraw a superseded question after checking the facts. Record important findings or results as Highlights worth reading without requiring a response.

Read a natural-language response across all relevant open questions. Identify the actual answers and independently confirm any claimed external results before recording those as facts. Keep ambiguous or unanswered questions open when they still require the user. Record explicit choices and evidence-based withdrawals in one request, then work through the separate execution follow-ups. A resolved question means the user has provided an answer. Verify implementation or external outcomes independently.

Use `pmc attention resolve --input decisions.json --json` with the actual IDs and current revisions. The request below records an answer and a separate withdrawal justified by already recorded evidence. A later execution Result can reference the decision update ID returned by the batch. A repeated request keeps its request ID and payload.

```json
{
  "request_id": "conversation-32-message-1",
  "actor": "manager",
  "decisions": [
    {
      "attention_id": "AT_cache_example",
      "expected_revision": 3,
      "state": "resolved",
      "answer": "Use the compatibility fallback."
    },
    {
      "attention_id": "AT_frontend_example",
      "expected_revision": 2,
      "state": "withdrawn",
      "reason": "The change was already merged in source control.",
      "evidence_refs": ["U_observed_merge_example"]
    }
  ]
}
```

Report the important actual changes, remaining work, and specific items that still need the user in one update. For an automatically dispatched run, use `pmc checkpoint` to record the handoff after all required writes have succeeded. Preserve unprocessed inputs with `--unprocessed`.
