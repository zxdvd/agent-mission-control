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
        text = json.loads(params["prompt"][0]["text"])["message"]["text"]
        if "interrupt-before-decision" in text:
            time.sleep(60)
        decision = {"kind": "reply", "reply": "fixture answer"}
        if "record synthetic goal" in text:
            decision = {"kind": "domain_action", "reply": "Record goal", "operation_name": "create_mission",
                        "operation_args": json.dumps({"body": {"kind": "goal", "title": "ACP synthetic goal"}})}
        notice = {"sessionId": params["sessionId"], "update": {"sessionUpdate": "agent_message_chunk",
                  "content": {"type": "text", "text": json.dumps(decision)}}}
        print(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": notice}), flush=True)
        result = {"stopReason": "end_turn"}
    print(json.dumps({"jsonrpc": "2.0", "id": call["id"], "result": result}), flush=True)
