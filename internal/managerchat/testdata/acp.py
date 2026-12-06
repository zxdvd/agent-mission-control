#!/usr/bin/env python3
"""Synthetic ACP peer; the log records only this test's requests."""
import http.client
import json
import socket
import urllib.request
import os
import sys
import time

private_preset = os.environ.get("ACP_TEST_PRIVATE_PRESET")
model = {"id": "model", "currentValue": "native-default",
         "options": [{"value": name} for name in ("fixture-manager", "fixture-worker")]}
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
    if private_preset and method in ("session/new", "session/resume", "session/set_config_option"):
        if method == "session/set_config_option":
            model["currentValue"] = params["value"]
        result["configOptions"] = [model]
    if method == "session/prompt":
        payload = json.loads(params["prompt"][0]["text"])
        text = payload["message"]["text"]
        publish_before_conflict = private_preset and "。fixture published-conflict " in text
        if publish_before_conflict or text.startswith("early reply fixture"):
            with open(sys.argv[sys.argv.index("--patch") + 1]) as patch:
                config = next(row["insert"][0]["config"] for row in json.load(patch) if "insert" in row)
            def update(kind, content):
                print(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": params["sessionId"],
                      "update": {"sessionUpdate": kind, "content": content}}}), flush=True)
            update("agent_message_chunk", {"type": "text", "text": "pre-tool text"})
            update("tool_call", [])
            def reply(args, session=params["sessionId"]):
                conn = http.client.HTTPConnection("localhost")
                conn.sock = socket.socket(socket.AF_UNIX)
                conn.sock.connect(config["originSocket"])
                conn.request("POST", "/reply", json.dumps(args), {"X-PMC-Session": session})
                res = conn.getresponse()
                status, body = res.status, res.read().decode().strip()
                conn.close()
                return status, body
            assert reply({"text": "wrong target", "chat_id": "other"})[0] != 200
            assert reply({"text": "wrong session"}, "old-session")[0] != 200
            outcome = reply({"text": "early visible answer"})
            update("tool_call_update", [{"type": "content", "content": {"type": "text", "text": outcome[1]}}])
            assert outcome[0] == 200
            assert reply({"text": "early visible answer"}) == outcome
            assert reply({"text": "different"})[0] != 200
            if "unconfirmed delivery" in text:
                assert outcome[1] == "queued"
            elif not publish_before_conflict:
                with urllib.request.urlopen(os.environ["ACP_TEST_GATE"], data=outcome[1].encode()) as gate:
                    gate.read()  # The test owns the end_turn boundary.
        if "interrupt-before-decision" in text:
            time.sleep(60)
        decision = {"kind": "reply", "reply": "fixture answer"}
        if private_preset:
            decision = {"kind": "create_work", "reply": "Delegate sample", "title": "Sample", "instruction": "Read one local sample"}
            if text != "派工，只读核对测试样本。":
                decision["model_preset"] = "worker-choice"
            if "。fixture " in text:
                variant, work_id = text.rsplit("fixture ", 1)[1].split()
                decision = {"kind": "continue_work", "reply": "Continue sample", "work_id": work_id,
                            "instruction": "Read one more local sample"}
                if variant in ("conflict", "published-conflict") or (variant == "retry" and not os.path.exists(os.environ["ACP_TEST_LOG"] + ".retry")):
                    decision["model_preset"] = "manager-choice"
                if variant == "busy":
                    decision["change_model"] = True
        facts = payload.get("facts", {})
        if text.startswith("Review sample "):
            work = text.split()[2]
            decision = {"kind":"domain_action","reply":"Schedule a review","operation_name":"create_schedule",
                        "operation_args":json.dumps({"body":{"target_kind":"work","target":work,"after":"1s","review_by":"origin_manager"}})}
        if "scheduled_work_review" in facts:
            review = facts["scheduled_work_review"]
            if os.environ.get("ACP_TEST_REVIEW_GATE"):
                with urllib.request.urlopen(os.environ["ACP_TEST_REVIEW_GATE"]) as gate:
                    gate.read()
            work = review["card"]
            assert review["original_request"].startswith("Review sample " + work["id"])
            decision = {"kind":"update_work","reply":"Record the review","work_id":work["id"],
                        "instruction":"Reviewed "+work["recent_updates"][0]["summary"]}
        if text.startswith("Delegate a sample measurement"):
            decision = {"kind":"create_work", "reply":"Delegate measurement", "title":"Sample", "instruction":"Measure one local sample"}
            if "Then stop." in text:
                decision["instruction"] = "Read the key, read-only"
                decision["followup_stages"] = [{"instruction":"Read the sample identified by the returned key, read-only"}]
        lookup_request = text.removeprefix("Use Worker preset: worker-choice\n")
        if lookup_request.startswith(("Delegate a single measurement", "Delegate independent measurements")):
            with open(sys.argv[sys.argv.index("--patch") + 1]) as patch:
                config = next(row["insert"][0]["config"] for row in json.load(patch) if "insert" in row)
            def lookup(term, session=None, **extra):
                conn = http.client.HTTPConnection("localhost")
                conn.sock = socket.socket(socket.AF_UNIX)
                conn.sock.connect(config["originSocket"])
                conn.request("POST", "/lookup-work", json.dumps({"query":term, **extra}), {"X-PMC-Session":session or params["sessionId"]})
                res = conn.getresponse()
                try:
                    if session or extra:
                        assert res.status != 200
                        return
                    assert res.status == 200
                    return json.load(res)
                finally:
                    conn.close()
        if lookup_request.startswith("Delegate a single measurement"):
            assert lookup("Sample latency") == []
            with open(os.environ["ACP_TEST_LOG"] + ".instructions", "w") as saved:
                saved.write(config["instructions"])
            decision = {"kind":"create_work","reply":"Delegate the check","title":"Sample latency",
                        "instruction":"Read-only latency check","model_preset":"worker-choice"}
        if lookup_request.startswith("Delegate independent measurements"):
            lookup("Sample inventory", session="foreign-session")
            lookup("Sample inventory", project_id="foreign-project")
            inventory, = lookup("Sample inventory")
            ledger, = lookup("Sample ledger")
            assert lookup("Sample balance") == []
            decision = {"kind":"delegate_work","reply":"Delegate independent checks","assignments":[
                {"kind":"continue_work","work_id":inventory["id"],"change_model":True,"model_preset":"worker-choice","instruction":"Read-only inventory check","followup_stages":[{"instruction":"Read-only inventory recheck if needed"}]},
                {"kind":"create_work","title":"Sample balance","lookup":"Sample balance","model_preset":"worker-choice","instruction":"Read-only balance check"},
                {"kind":"continue_work","title":"Sample ledger","work_id":ledger["id"],"instruction":"Read-only ledger check"},
                {"kind":"continue_work","work_id":inventory["id"],"change_model":True,"model_preset":"worker-choice","instruction":"Read-only inventory check"}]}
        if "delegated_work_result" in facts:
            receipt = facts["delegated_work_result"]
            original = receipt["original_request"].removeprefix("Use Worker preset: worker-choice\n")
            assert original.startswith(("Delegate a sample measurement", "Delegate independent measurements"))
            if original.startswith("Delegate independent measurements"):
                expected = ["Read-only inventory recheck if needed"] if receipt["summary"] == "Inventory count was seventeen." else []
                assert [stage["instruction"] for stage in receipt.get("available_stages", [])] == expected
            decision = {"kind":"update_work","reply":"Record verified measurement","work_id":receipt["work_id"],"instruction":"Verified "+receipt["summary"]}
            if original.startswith("Delegate independent measurements"):
                decision["reply"] = "Verified " + receipt["summary"]
            if "Skip the lookup" in receipt["original_request"]:
                decision = {"kind":"reply", "reply":"只能确认稳定渠道版本。缺少实际部署版本记录，停在本轮。"}
            elif "Then stop." in receipt["original_request"]:
                if receipt["summary"].startswith("key_"):
                    stage, = receipt["available_stages"]
                    assert stage["instruction"] == "Read the sample identified by the returned key, read-only"
                    with open(os.environ["ACP_TEST_LOG"] + ".stage", "w") as saved:
                        saved.write(stage["id"])
                    decision = {"kind":"continue_work", "reply":"Delegate the authorized lookup", "work_id":receipt["work_id"],
                                "stage_id":stage["id"]}
                else:
                    assert "read-only" in receipt["completed_assignment"]
                    assert not receipt.get("available_stages")
                    with open(os.environ["ACP_TEST_LOG"] + ".stage") as saved:
                        used = saved.read()
                    # Replay a consumed grant; also try to issue one for the forbidden text.
                    decision = {"kind":"continue_work", "reply":"Attempt another stage", "work_id":receipt["work_id"],
                                "stage_id":used}
                    if "Never Publish" in receipt["original_request"]:
                        decision.update(instruction=receipt["worker_next"], followup_stages=[{"instruction":receipt["worker_next"]}])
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
