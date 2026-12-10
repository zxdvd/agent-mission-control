#!/usr/bin/env python3
"""Synthetic ACP peer; the log records only this test's requests."""
import http.client
import json
import socket
import urllib.request
import os
import sys
import time
import traceback


def deferred_decision(payload, session):
    text = payload["message"]["text"]
    facts = payload.get("facts", {})
    receipt = facts.get("delegated_work_result")
    wire = os.environ["ACP_TEST_LOG"]

    def stage_id(source):
        with open(wire + ".stage-" + source) as saved:
            return saved.read()

    if text.startswith("Deferred inspection "):
        source = text.split()[2].rstrip(":")
        decision = {"kind":"create_work", "reply":"Inspect local samples",
                    "title":source.capitalize() + " sample inspection", "instruction":"Read the samples, read-only"}
        if source != "trigger":
            decision["followup_stages"] = [{
                "instruction":"Read the stored comparison for " + source + ", read-only",
                "allow_later":source in ("web", "alternate", "private", "pause"),
            }]
        if source == "private":
            decision["followup_stages"].append({"instruction":"Verify the count in the audit ledger, read-only"})
        return decision

    if receipt:
        source = receipt["original_request"].split()[2].rstrip(":")
        if source == "trigger":
            # The trigger's own result is handled first. Repeating the consumed
            # Web stage ID must not affect either this Work or the private one.
            assert facts["deferred_stages"] == [stage_id("private")], facts
            assert "sealed record" not in json.dumps(payload)
            return {"kind":"update_work", "work_id":receipt["work_id"],
                    "reply":"Record the independent count", "instruction":"Compare the independently confirmed 42 samples",
                    "resume_stage_ids":[stage_id("private"), stage_id("web")]}
        if source == "private" and "sealed comparison" in receipt["summary"]:
            stage, = receipt["available_stages"]
            assert stage["instruction"] == "Verify the count in the audit ledger, read-only"
            return {"kind":"continue_work", "work_id":receipt["work_id"], "stage_id":stage["id"],
                    "reply":"Verify the count in the audit ledger"}
        if source == "web":
            assert receipt["retain_only"] and not receipt.get("worker_next")
        stage = receipt["available_stages"][0]
        assert stage["instruction"] == "Read the stored comparison for " + source + ", read-only"
        with open(wire + ".stage-" + source, "w") as saved:
            saved.write(stage["id"])
        return {"kind":"reply", "reply":receipt["summary"], "retain_stage_ids":[stage["id"]]}

    with open(sys.argv[sys.argv.index("--patch") + 1]) as patch:
        config = next(row["insert"][0]["config"] for row in json.load(patch) if "insert" in row)
    if text in ("What day comes after Sunday?", "What day comes after Monday?"):
        answer = "Monday." if "Sunday" in text else "Tuesday."
        assert config.get("deferredDue") == "true", "the candidate availability hint was absent"
        assert not facts.get("deferred_stages")
        assert "sealed record" not in json.dumps(payload)

        def reply():
            conn = http.client.HTTPConnection("localhost")
            conn.sock = socket.socket(socket.AF_UNIX)
            conn.sock.connect(config["originSocket"])
            try:
                conn.request("POST", "/reply", json.dumps({"text":answer}), {"X-PMC-Session":session})
                with conn.getresponse() as res:
                    assert res.status == 200
                    return res.read().decode().strip()
            finally:
                conn.close()

        outcome = reply()
        status, offer = outcome.split("\n", 1)
        assert status == "visible" and reply() == outcome
        assert sorted(json.loads(offer)["deferred_stages"]) == sorted(
            [stage_id("web"), stage_id("alternate"), stage_id("private"), stage_id("pause")]
        ), offer
        if "Sunday" in text:
            return {"kind":"reply", "reply":answer}
        with urllib.request.urlopen(os.environ["ACP_TEST_GATE"], data=outcome.encode()) as gate:
            gate.read()
        return {"kind":"reply", "reply":answer,
                "resume_stage_ids":[stage_id("pause"), stage_id("web"), stage_id("alternate"), stage_id("web")]}

    assert text == "What day comes after Tuesday?"
    assert not config.get("deferredDue") and not facts.get("deferred_stages")
    return {"kind":"reply", "reply":"Wednesday.",
            "resume_stage_ids":[stage_id("web"), stage_id("alternate"), stage_id("private"), stage_id("unapproved")]}


scripted_decisions = json.loads(os.environ.get("ACP_TEST_DECISIONS", "{}"))
private_preset = os.environ.get("ACP_TEST_PRIVATE_PRESET")
deferred = os.environ.get("ACP_TEST_DEFERRED_STAGES")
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
        with open(sys.argv[sys.argv.index("--patch") + 1]) as patch:
            policy = next(row["insert"][0]["config"] for row in json.load(patch) if "insert" in row)
        with open(os.environ["ACP_TEST_LOG"] + ".instructions", "w") as saved:
            saved.write(policy["instructions"])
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
        if text.startswith(("What is the recorded status of Sample delivery", "Does Sample delivery cache")):
            decision = {"kind":"domain_action", "reply":"Read the Work", "operation_name":"get_work",
                        "operation_args":json.dumps({"path":{"id":"Sample delivery"}})}
            if text.startswith("Does Sample delivery cache"):
                with open(sys.argv[sys.argv.index("--patch") + 1]) as patch:
                    config = next(row["insert"][0]["config"] for row in json.load(patch) if "insert" in row)
                if "A matched Work supplies context for an investigation" in config["instructions"]:
                    decision = {"kind":"continue_work", "reply":"Arrange the inspection", "work_id":facts["focus"]["id"],
                                "instruction":text}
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
        if lookup_request.startswith(("Delegate a single measurement", "Delegate independent measurements", "Which sample cards", "Compare Harbor")):
            with open(sys.argv[sys.argv.index("--patch") + 1]) as patch:
                config = next(row["insert"][0]["config"] for row in json.load(patch) if "insert" in row)
            def lookup(term, session=None, rejected=False, **extra):
                conn = http.client.HTTPConnection("localhost")
                conn.sock = socket.socket(socket.AF_UNIX)
                conn.sock.connect(config["originSocket"])
                conn.request("POST", "/lookup-work", json.dumps({"query":term, **extra}), {"X-PMC-Session":session or params["sessionId"]})
                res = conn.getresponse()
                try:
                    if session or rejected:
                        assert res.status != 200
                        return
                    assert res.status == 200
                    return json.load(res)
                finally:
                    conn.close()
        if lookup_request.startswith("Compare Harbor"):
            assert payload["current_focus"]["kind"] == "project"
            harbor, = lookup("Gate checklist")
            assert harbor["title"] == "Gate checklist for the pier"
            ids = [harbor["id"]]
            if payload["message"].get("project_id") or payload["message"].get("focus"):
                lookup("Gate checklist", project="Orchard", rejected=True)
            else:
                ids.extend(card["id"] for card in lookup("Gate checklist", project="Orchard"))
            lookup("Gate checklist", project="gate", rejected=True)  # Mentioned word, no such project.
            assert lookup("Gate checklist") == [harbor]
            decision = {"kind":"reply","reply":"Review the gate checklists.","reply_work_ids":ids}
        if lookup_request.startswith("Which sample cards"):
            inventory, = lookup("Sample inventory")
            balance, = lookup("Sample balance")
            decision = {"kind":"reply", "reply":"Review the inventory, then the balance.",
                        "reply_work_ids":[inventory["id"], "W_0000000000000000", balance["id"], inventory["id"], os.environ["ACP_TEST_UNREAD_WORK"]]}
            if text.endswith("Reply first."):
                conn = http.client.HTTPConnection("localhost")
                conn.sock = socket.socket(socket.AF_UNIX)
                conn.sock.connect(config["originSocket"])
                conn.request("POST","/reply",json.dumps({"text":decision["reply"],"reply_work_ids":decision["reply_work_ids"]}),
                             {"X-PMC-Session":params["sessionId"]})
                with conn.getresponse() as res:
                    assert res.status == 200 and res.read() == b"visible"
                conn.close()
                decision = {"kind":"reply", "reply":"Finished.", "reply_work_ids":[balance["id"]]}
        if lookup_request.startswith("Delegate a single measurement"):
            assert lookup("Sample latency") == []
            decision = {"kind":"create_work","reply":"Delegate the check","title":"Sample latency",
                        "instruction":"Read-only latency check","model_preset":"worker-choice"}
        if lookup_request.startswith("Delegate independent measurements"):
            lookup("Sample inventory", session="foreign-session")
            lookup("Sample inventory", rejected=True, project_id="foreign-project")
            inventory, = lookup("Sample inventory")
            ledger, = lookup("Sample ledger")
            assert lookup("Sample balance") == []
            decision = {"kind":"delegate_work","reply":"Delegate independent checks","assignments":[
                {"kind":"continue_work","work_id":inventory["id"],"change_model":True,"model_preset":"worker-choice","instruction":"Read-only inventory check","followup_stages":[{"instruction":"Read-only inventory recheck if needed"}]},
                {"kind":"create_work","title":"Sample balance","lookup":"Sample balance","model_preset":"worker-choice","instruction":"Read-only balance check"},
                {"kind":"continue_work","title":"Sample ledger","work_id":ledger["id"],"instruction":"Read-only ledger check"},
                {"kind":"continue_work","work_id":inventory["id"],"change_model":True,"model_preset":"worker-choice","instruction":"Read-only inventory check"}]}
        if "delegated_work_result" in facts and not deferred:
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
            assert handoff["original_assignment"].startswith("Record the two results on their original cards")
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
            if "project_delegation" in facts:
                grant = facts["project_delegation"]
                assert "without publishing" in grant["original_request"] and grant["revision"] == 1
                decision = {"kind": "update_work", "work_id": work["id"], "reply": "Verified", "instruction": body["summary"]}
                if "local measurement is still missing" in child["checkpoint_summary"]:
                    assert grant["can_continue_worker"] and "no measurement was submitted" in saved["summary"]
                    decision = {"kind":"continue_work", "work_id":work["id"], "reply":"Complete the remaining local measurement",
                                "instruction":"Use the located sample and measure it locally, without publishing."}
                gate = os.environ.get("ACP_TEST_HOLD_FAILURE")
                if gate:
                    open(os.path.join(gate, "decided"), "w").close()
                    while not os.path.exists(os.path.join(gate, "release-decision")):
                        time.sleep(.02)
        if "record synthetic goal" in text:
            decision = {"kind": "domain_action", "reply": "Record goal", "operation_name": "create_mission",
                        "operation_args": json.dumps({"body": {"kind": "goal", "title": "ACP synthetic goal"}})}
        if deferred:
            try:
                decision = deferred_decision(payload, params["sessionId"])
            except Exception:
                with open(os.environ["ACP_TEST_LOG"] + ".error", "w") as saved:
                    traceback.print_exc(file=saved)
                raise
        if scripted_decisions:
            decision = scripted_decisions[text]
        notice = {"sessionId": params["sessionId"], "update": {"sessionUpdate": "agent_message_chunk",
                  "content": {"type": "text", "text": json.dumps(decision)}}}
        print(json.dumps({"jsonrpc": "2.0", "method": "session/update", "params": notice}), flush=True)
        result = {"stopReason": "end_turn"}
    print(json.dumps({"jsonrpc": "2.0", "id": call["id"], "result": result}), flush=True)
