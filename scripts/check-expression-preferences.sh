#!/usr/bin/env bash
# Run as an ordinary user. --admin-store checks legacy publication on a disposable CI host.
# Server and model fixture stay unprivileged. No provider or Feishu connection.
set -euo pipefail
server=$(realpath bin/pmc-server)
scratch=$(mktemp -d)
prefs="$scratch/preferences"
admin=()
legacy_dir=
case "${1:-}" in
    "") mkdir -m 0700 "$prefs" ;;
    --admin-store)
        prefs=$(sudo -n mktemp -d /etc/pmc-preferences-test.XXXXXXXX)
        legacy_dir="$prefs"
        admin=(sudo -n)
        ;;
    *) echo "usage: $0 [--admin-store]" >&2; exit 2 ;;
esac
mkdir -p "$scratch/home"
export HOME="$scratch/home" PMC_API_TOKEN= PMC_FEISHU_APP_ID= PMC_FEISHU_APP_SECRET=
pid=
cleanup() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" || true; fi
    if [[ -n $legacy_dir ]]; then sudo -n rm -rf -- "$legacy_dir"; else chmod u+w "$scratch/preferences"; fi
    rm -rf -- "$scratch"
}
trap cleanup EXIT
if (( ${#admin[@]} )); then
    sudo -n chgrp "$(id -gn)" "$prefs"
    sudo -n chmod 0750 "$prefs"
fi
db="$scratch/work.db"
export PMC_RUNTIME_DISABLED=1 PMC_DSH_BIN="$scratch/dsh"
export PMC_TEST_DSH_CONFIG="$(realpath internal/managerchat/testdata/dsh-conversation.sh)"
cat > "$PMC_DSH_BIN" <<'MODEL'
#!/bin/sh
case "$*" in *--dump-config*) exec "$PMC_TEST_DSH_CONFIG" "$@";; esac
# A fresh process per request. Fail if a previous Work supplies the preference.
jq -er '
 (.user | fromjson) as $u |
 if ($u.message.detail_work_id // "") == "" or ($u.history|length) != 0 then error("expected fresh Work input")
 elif $u.expression_preference == null then "Original."
 elif (.system | contains($u.expression_preference)) then error("preference belongs in user data")
 elif $u.expression_preference == "Lead with the outcome." then "Outcome first."
 elif $u.expression_preference == "Lead with the risk." then "Risk first."
 else error("unexpected fixture input") end |
 {kind:"reply",reply:.} | tojson | @json | "PMC_CONVERSATION "+.
'
MODEL
chmod 0700 "$PMC_DSH_BIN"
publish() { "${admin[@]}" "$server" preferences "$1" --dir "$prefs" --db "$db" "${@:2}"; }
start() {
    : > "$scratch/server.log"
    setpriv --no-new-privs "$server" --listen 127.0.0.1:0 --db "$db" "$@" > "$scratch/server.log" 2>&1 &
    pid=$!
    local addr
    for _ in {1..80}; do
        addr=$(jq -r 'select(.msg=="server listening")|.address' "$scratch/server.log")
        if [[ -n $addr ]]; then base="http://$addr/api/v1"; return; fi
        kill -0 "$pid"; sleep .1
    done
    cat "$scratch/server.log" >&2; return 1
}
stop() { kill "$pid"; wait "$pid"; pid=; }
ask() {
    local work turn result
    work=$(curl -fsS -H 'Content-Type: application/json' -d '{"title":"Synthetic review"}' "$base/work" | jq -er .id)
    turn=$(jq -nc --arg w "$work" '{detail_work_id:$w,request_id:$w,profile:"dsh",text:"Summarize."}' |
        curl -fsS -H 'Content-Type: application/json' -d @- "$base/manager/chat/messages" | jq -er .id)
    for _ in {1..100}; do
        result=$(curl -fsS "$base/manager/chat?detail_work_id=$work&include_display=true")
        if jq -e --arg id "$turn" --arg want "$1" 'any(.items[]; .id==$id and .state=="answered" and .reply==$want and (.display_reply // "")=="")' <<< "$result" >/dev/null; then
            python3 - "$db" "$turn" <<'CHECK'
import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    assert db.execute("select 1 from feishu_digest_chat where source=?", (sys.argv[2],)).fetchone() is None
    assert db.execute("select (select count(*) from runs) + (select count(*) from pending_events)").fetchone() == (0,)
CHECK
            return
        fi
        if jq -e 'any(.items[]; .state=="failed")' <<< "$result" >/dev/null; then break; fi
        sleep .1
    done
    echo "Work reply did not match the expected fixture result" >&2; return 1
}
rev=$(printf '%s' 'Lead with the outcome.' | publish set --expect new | jq -er .revision)
setpriv --no-new-privs "$server" preferences check --dir "$prefs" --db "$db" | jq -e '.text=="Lead with the outcome."' >/dev/null
original="$prefs"
if [[ -z $legacy_dir ]]; then chmod 0500 "$original"; fi
if "$server" preferences clear --dir "$original" --db "$db" --expect "$rev" >/dev/null 2>&1; then exit 1; fi
start --expression-preferences-dir "$original"
ask 'Outcome first.'
stop
prefs="$scratch/migrated"
mkdir -m 0700 "$prefs"
cp "$original"/*.md "$prefs/"
"$server" preferences check --db "$db" --dir "$prefs" | jq -e --arg rev "$rev" '.revision==$rev and .text=="Lead with the outcome."' >/dev/null
admin=()
start --expression-preferences-dir "$prefs"
ask 'Outcome first.'
rev=$(printf '%s' 'Lead with the risk.' | publish set --expect "$rev" | jq -er .revision)
ask 'Risk first.'
stop
start
ask 'Original.'
stop
start --expression-preferences-dir "$prefs"
ask 'Risk first.'
publish clear --expect "$rev" | jq -e '.text==""' >/dev/null
ask 'Original.'
stop
start --expression-preferences-dir "$original"
ask 'Outcome first.'
echo 'Preference publication and fresh Work conversations passed.'
