#!/bin/sh
set -eu

scratch=$(mktemp -d)
pid=
log="$scratch/server.log"
cleanup() {
    if [ -n "$pid" ]; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" 2>/dev/null || true
    fi
    if [ -f "$log" ]; then
        cat "$log" >&2
    fi
    rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

export PMC_API_TOKEN=smoke-token
export PMC_RUNTIME_DISABLED=1 PMC_FEISHU_ENABLED=0
export PMC_GITLAB_URL= PMC_GERRIT_URL=
unset PMC_EXECUTION_CONTEXT PMC_SERVER PMC_WEB_DIR

server() {
    bin/pmc-server --listen 127.0.0.1:0 "$@" >"$log" 2>&1 &
    pid=$!
    for attempt in $(seq 1 50); do
        address=$(jq -r 'select(.msg == "server listening") | .address' "$log" 2>/dev/null || true)
        if [ -n "$address" ] && curl --silent --fail --max-time 1 \
            --header "Authorization: Bearer $PMC_API_TOKEN" "http://$address/healthz" >/dev/null; then
            return 0
        fi
        kill -0 "$pid"
        sleep 0.1
    done
    return 1
}

pmc() {
    PMC_SERVER="http://$address" bin/pmc "$@" --json
}

stop() {
    kill "$pid"
    wait "$pid"
    pid=
}

primary="$scratch/primary.db"
restored="$scratch/restored.db"
server --db "$primary"
pmc doctor | jq -e '.database.status == "ok" and (.restore_pending == false)' >/dev/null

if timeout 3s bin/pmc-server --listen 127.0.0.1:0 --db "$primary" >"$scratch/duplicate.log" 2>&1; then
    printf '%s\n' 'A second server accepted the same database.' >&2
    exit 1
fi
jq -es 'any(.[]; .error // "" | contains("already in use"))' "$scratch/duplicate.log" >/dev/null

if (PMC_API_TOKEN=wrong pmc doctor) >"$scratch/denied.json"; then
    printf '%s\n' 'An unauthorized client reached the server.' >&2
    exit 1
fi
jq -e '.error.code == "unauthorized"' "$scratch/denied.json" >/dev/null

project=$(pmc project create --title 'Smoke-check drafts' | jq -er 'select(.followup_mode == "off") | .id')
pmc project update "$project" --followup-mode draft | jq -e '.followup_mode == "draft"' >/dev/null
work=$(pmc work add --mission "$project" --title 'Publish the smoke-check report' --status open | jq -er .id)
uri=https://example.invalid/reports/smoke-check
artifact=$(pmc artifact add "$uri" --work "$work" | jq -er .id)
duplicate=$(pmc artifact add "$uri" --work "$work" | jq -er .id)
test "$artifact" = "$duplicate"
pmc work list --unarranged | jq -e --arg work "$work" 'any(.items[]; .id == $work)' >/dev/null
pmc work update "$work" --expected-revision 1 --phase review --continuation-md 'Verify the release after review' | jq -e '.phase == "review"' >/dev/null

pmc work get "$work" | jq -e '.operational == "other" and .operational_reason == "unarranged"' >/dev/null
pmc work list --unarranged | jq -e --arg work "$work" 'all(.items[]; .id != $work)' >/dev/null
pmc overview desk | jq -e --arg work "$work" 'any(.resume[]; .id == $work and .continuation == "Verify the release after review")' >/dev/null

pmc overview >"$scratch/overview.json" &
overview_pid=$!
pmc search --kind work --q smoke-check >"$scratch/search.json" &
search_pid=$!
wait "$overview_pid"
wait "$search_pid"
jq -e --arg work "$work" '.work[] | select(.id == $work)' "$scratch/overview.json" >/dev/null
jq -e --arg work "$work" '.items[] | select(.id == $work)' "$scratch/search.json" >/dev/null
stop

server --db "$primary"
pmc work get "$work" | jq -e --arg artifact "$artifact" '.phase == "review" and any(.artifacts[]; .artifact_id == $artifact)' >/dev/null
pmc activity --object-id "$work" | jq -e '.items | length > 0' >/dev/null
stop

bin/pmc-server backup --db "$primary" --output "$restored"
PMC_RUNTIME_DISABLED=0 server --db "$restored"
pmc project get "$project" | jq -e '.followup_mode == "draft" and .followup_runtime_paused and .followup_after == ""' >/dev/null
pmc doctor | jq -e '.restore_pending == true' >/dev/null
pmc artifact get "$artifact" | jq -e --arg uri "$uri" '.uri == $uri' >/dev/null
stop

server --db "$restored" --resume-runtime
pmc project update "$project" --followup-mode off | jq -e '.followup_mode == "off"' >/dev/null
pmc doctor | jq -e '.restore_pending == false' >/dev/null
stop
web="$scratch/web"
mkdir "$web"
printf '%s\n' '<!doctype html><title>PMC smoke web</title>' >"$web/index.html"
server --db "$primary" --web-dir "$web"
curl --silent --fail --max-time 1 "http://$address/work/$work" >"$scratch/web-page.html"
grep -q 'PMC smoke web' "$scratch/web-page.html"
stop

PMC_WEB_DIR="$web" server --db "$primary"
curl --silent --fail --max-time 1 "http://$address/" >"$scratch/web-page.html"
grep -q 'PMC smoke web' "$scratch/web-page.html"
pmc work get "$work" | jq -e --arg work "$work" '.id == $work' >/dev/null
stop

rm -f -- "$log"
printf '%s\n' 'CLI smoke check passed.'
