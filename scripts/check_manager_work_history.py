"""Check an upgrade on synthetic Manager history using two local pmc-server binaries.

From the repository root, build the released binary at ddf8526 and the candidate at HEAD:
    python3 scripts/check_manager_work_history.py /path/to/released/pmc-server ./bin/pmc-server
"""

import argparse
import json
import sqlite3
import subprocess
import tempfile
import time
from contextlib import closing, contextmanager
from pathlib import Path
from urllib.request import ProxyHandler, Request, build_opener


@contextmanager
def server(binary, directory):
    """Boot only the temporary database, without inheriting credentials or runtime settings."""
    with (directory / "server.log").open("w") as log:
        proc = subprocess.Popen(
            [binary, "--db", "pmc.db", "--listen", "127.0.0.1:0"],
            cwd=directory, stdout=log, stderr=log,
            env={"HOME": str(directory), "PATH": "/usr/bin:/bin", "PMC_RUNTIME_DISABLED": "1"},
        )
        try:
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline and proc.poll() is None:
                for line in (directory / "server.log").read_text().splitlines():
                    if line.startswith("{") and '"msg":"server listening"' in line:
                        yield "http://" + json.loads(line)["address"] + "/api/v1"
                        return
                time.sleep(0.05)
            raise RuntimeError((directory / "server.log").read_text() or "Server did not start")
        finally:
            proc.terminate()
            proc.wait(timeout=15)


def api(base, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = Request(base + path, data=data, headers={"Content-Type": "application/json"})
    with build_opener(ProxyHandler({})).open(req, timeout=5) as response:
        return json.load(response)


def seed_history(db, north, south):
    def encode(value):
        return json.dumps(value, ensure_ascii=False, separators=(",", ":"))

    def turn(key, focus, text, reply, decision, receipt=None):
        request = {"request_id": key, "text": text, "focus": focus}
        db.execute(
            """INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,reply,decision,
                   focus_json,created_at,updated_at) VALUES(?,?,?,?,'answered',?,?,?,'before','before')""",
            (key, key, encode(request), text, reply, decision, encode(focus)),
        )
        if receipt:
            db.execute("INSERT INTO manager_chat_domain_receipts(turn_id,state,action_json) VALUES(?,'finished',?)",
                       (key, encode(receipt)))

    partial = {"name": "get_work", "status": "completed"}
    read_south = dict(partial, refs=[south])
    read_north = dict(partial, refs=[north])
    # Completed reads stored input refs, even when the result could not verify the selected card.
    turn("old-incomplete", north, "从我打开的原卡查进度", "现有结果看不出哪一张完成了。", "domain_action", read_south)
    turn("missing-refs", north, "查上次的交接", "只拿到了操作回执。", "domain_action", partial)
    turn("no-receipt", north, "那一张进展如何？", "找不到原回执。", "domain_action")
    turn("later-selection", south, "切回我打开的南库卡", "现在查看南库。", "reply")
    # Neither ID appears in the operator message. One verified operand cannot establish a
    # change of selection, even when the answer names both records by their canonical IDs.
    turn("last-comparison", south, "对比南北两张，继续留在这张。",
         f"北库 {north['id']} 已登记，南库 {south['id']} 正在复核。", "domain_action", read_north)


def snapshot(db):
    return {table: db.execute(f"SELECT * FROM {table} ORDER BY {key}").fetchall() for table, key in
            [("manager_chat_turns", "sequence"), ("manager_chat_domain_receipts", "turn_id"),
             ("updates", "id"), ("work_items", "id"), ("runs", "id")]}


def saved_focus(db):
    return {key: json.loads(raw) for key, raw in db.execute("SELECT id,focus_json FROM manager_chat_turns")}


def check(released, candidate):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        with server(released, root) as base:
            focus = []
            for site in ["北库", "南库"]:
                work = api(base, "/work", {"title": "同名交接", "outcome": site})
                focus.append({"kind": "work", "id": work["id"]})
                api(base, "/updates", {"target_type": "work", "target_id": work["id"],
                                       "kind": "progress", "summary": "样单已登记"})
        north, south = focus
        with closing(sqlite3.connect(root / "pmc.db")) as db:
            seed_history(db, north, south)
            db.commit()
            before = snapshot(db)
            original_focus = saved_focus(db)
        if len(before["updates"]) != 2 or before["runs"]:
            raise AssertionError("Expected one note per Work and zero Runs in the fixture")
        for launch in (1, 2):
            with server(candidate, root) as base:
                current = api(base, "/manager/chat?include_facts=true")["current_focus"]
            with closing(sqlite3.connect(root / "pmc.db")) as db:
                after = snapshot(db)
                wrong = [key for key, ref in saved_focus(db).items() if ref != original_focus.get(key)]
            changed = [table for table in before if after[table] != before[table]]
            if changed or current != south:
                raise AssertionError(f"launch {launch}: changed tables={changed}, changed turn focus={wrong}, "
                                     f"current focus={current}, expected={south}")
        print("PASS: two starts preserved all five turns, receipts, selected south Work and both note owners. Zero Runs.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("released", type=Path)
    parser.add_argument("candidate", type=Path)
    args = parser.parse_args()
    check(args.released.resolve(), args.candidate.resolve())
