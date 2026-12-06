#!/usr/bin/env python3
"""Local Worker probe and launch receipt for the chat execution fixture."""
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
selection = {"id": "agent-default-model", "name": "@deepseek-ai/dsh-agent-default-model",
             "config": {"provider": "fixture-local", "model": "other-default"}}
if "--patch" in args:
    selection, = json.loads(Path(args[args.index("--patch") + 1]).read_text())
if "--dump-config" in args:
    models = [{"id": "other-default"}, {"id": "fixture-worker"}]
    print(json.dumps([selection, {"name": "@deepseek-ai/dsh-llm-pi-ai", "id": "fixture",
                                 "config": {"providers": {"fixture-local": {"models": models}}}}]))
    sys.exit()
root = Path(os.environ["CHAT_FIXTURE_DIR"])
run = os.environ["CHAT_FIXTURE_RUN"]
(root / ("model-" + run)).write_text(selection["config"]["model"])
(root / ("token-" + run)).write_text(os.environ["PMC_EXECUTION_CONTEXT"])
print(json.dumps({"type": "session", "sessionId": run}))
print(json.dumps({"type": "final", "sessionId": run, "reason": {"kind": "completed"}}))
