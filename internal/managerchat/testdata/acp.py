#!/usr/bin/env python3
"""Synthetic ACP peer; the log records only this test's requests."""
import json
import os
import sys
import time

for line in sys.stdin:
    call = json.loads(line)
    with open(os.environ["ACP_TEST_LOG"], "a") as log:
        log.write(line)
    method = call["method"]
    params = call["params"]
    result = {}
    if method == "initialize":
        result = {"protocolVersion": 1, "agentCapabilities": {"sessionCapabilities": {"resume": {}, "close": {}}}}
    elif method == "session/new":
        result = {"sessionId": "native-" + os.path.basename(params["cwd"])}
    elif method == "session/prompt":
        payload = json.loads(params["prompt"][0]["text"])
        text = payload["message"]["text"]
        if "interrupt-before-decision" in text:
            time.sleep(60)
        decision = {"kind": "reply", "reply": "fixture answer"}
        facts = payload.get("facts", {})
        if "project_manager_failure" in facts:
            handoff = facts["project_manager_failure"]
            assert handoff["original_assignment"] == "Record the two results on their original cards"
            assert handoff["delegated_instruction"] == "Measure one sample"
            result = handoff["delegation_result"]
            work = next(w for w in facts["work"] if w["id"] == result["work_id"])
            child = next(r for r in facts["runs"] if r["id"] == result["child_run_id"])
            saved = next(u for u in work["recent_updates"] if u["kind"] == "evidence")
            assert saved["id"] in handoff["recent_run_update_ids"]
            assert handoff["external_effects_without_receipt"] == "unknown"
            body = {"target_type": "work", "target_id": work["id"], "kind": "progress",
                    "summary": "Verified " + child["checkpoint_summary"] + " against " + saved["summary"]}
            decision = {"kind": "domain_action", "reply": "Record verified result", "operation_name": "create_update",
                        "operation_args": json.dumps({"body": body})}
        if "record synthetic goal" in text:
            decision = {"kind": "domain_action", "reply": "Record goal", "operation_name": "create_mission",
                        "operation_args": json.dumps({"body": {"kind": "goal", "title": "ACP synthetic goal"}})}
        notice = {"sessionId": params["sessionId"], "update": {"sessionUpdate": "agent_message_chunk",
                  "content": {"type": "text", "text": json.dumps(decision)}}}
        print(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": notice}), flush=True)
        result = {"stopReason": "end_turn"}
    print(json.dumps({"jsonrpc": "2.0", "id": call["id"], "result": result}), flush=True)
