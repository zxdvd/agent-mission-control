#!/bin/sh
# Run after make build. PMC_TEST_HC must point to a real Herdr Core executable.
set -eu
hc=${PMC_TEST_HC:?set PMC_TEST_HC to an absolute hc executable}
repo=$(cd "$(dirname "$0")/.." && pwd)
root=$(mktemp -d /tmp/pmc-restart-XXXXXX)
trap 'rm -rf -- "$root"' EXIT
env -i HOME="$root" PATH="$repo/bin:/usr/bin:/bin" PMC_HC_BIN="$hc" \
  PMC_AGENT_CWD="$root" PMC_RUNTIME_DIR="$root/runtime" PMC_DSH_BIN="$root/dsh" \
  PMC_API_TOKEN=fixture PMC_FEISHU_ENABLED=0 HC_SESSION=restart-test \
  XDG_RUNTIME_DIR="$root/sockets" XDG_CONFIG_HOME="$root/config" XDG_STATE_HOME="$root/state" \
  sh -eu <<'PROBE'
cd "$HOME"
mkdir -m 700 "$XDG_RUNTIME_DIR" "$XDG_CONFIG_HOME" "$XDG_STATE_HOME"
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
export PMC_SERVER="http://127.0.0.1:$port"
pid=
stop() { kill "$pid"; wait "$pid"; pid=; }
cleanup() {
    if [ -n "$pid" ]; then stop; fi
    "$PMC_HC_BIN" server stop >/dev/null 2>&1 || true
}
trap cleanup EXIT
wait_for() {
    for i in $(seq 1 240); do
        if "$@"; then return 0; fi
        sleep 0.1
    done
    echo "Timed out: $*" >&2; return 1
}
healthy() { pmc health --json >/dev/null 2>&1; }
start() {
    pmc-server --db "$HOME/app.db" --listen "127.0.0.1:$port" >>server.log 2>&1 &
    pid=$!
    wait_for healthy
}
# Script only the agent decisions. Each process runs in an actual HC terminal
# and uses the installed CLI with its own issued execution context.
cat >dsh <<'HARNESS'
#!/bin/sh
set -eu
ctx=$(pmc context --json)
run=$(printf '%s\n' "$ctx" | jq -er .run.id)
role=$(printf '%s\n' "$ctx" | jq -er .run.role)
native="native-$run"
resume=
while [ "$#" -gt 0 ]; do
    if [ "$1" = --session-id ]; then native=$2; resume=yes; shift; fi
    shift
done
printf '{"type":"session","sessionId":"%s"}\n' "$native"
work=$(cat work-id)
update() { pmc update add --kind progress --target-type work --target-id "$work" --summary "$1" --json; }
if [ "$role" = worker ]; then
    update "Before restart" >before.json
    while [ ! -f offline ]; do sleep 0.05; done
    # Exercise both writes inside the same outage, including the final handoff.
    update "Measured sample" >during.json & progress=$!
    pmc checkpoint --summary 'Sample verified' --json >checkpoint.json & handoff=$!
    touch writing
    wait "$progress" && wait "$handoff" || exit 1
elif [ -z "$resume" ]; then
    echo "$native" >parent-native
    pmc run dispatch --work "$work" --profile dsh --return-to-manager --prompt 'Measure the sample' --json >child.json
    pmc checkpoint --summary Delegated --json >/dev/null
else
    test "$native" = "$(cat parent-native)"
    printf '%s\n' "$ctx" | jq -e --arg w "$work" --arg c "$(jq -er .id child.json)" \
        '.inputs | length==1 and .[0].payload.work_id==$w and .[0].payload.child_run_id==$c' >/dev/null
    result=$(pmc run get "$(jq -er .id child.json)" --json | jq -er .checkpoint.summary)
    update "Reviewed: $result" >returned.json
    pmc checkpoint --summary "Reviewed: $result" --json >/dev/null
fi
printf '{"type":"final","sessionId":"%s","reason":{"kind":"completed"}}\n' "$native"
HARNESS
chmod 700 dsh
start
project=$(pmc project create --title 'Restart probe' --json | jq -er .id)
work=$(pmc work add --mission "$project" --title 'Measure sample' --json | jq -er .id)
echo "$work" >work-id
parent=$(pmc run dispatch --manager probe --project "$project" --profile dsh --prompt 'Delegate the sample' --json | jq -er .id)
finished() { pmc run get "$1" --json | jq -e '.status=="finished"' >/dev/null; }
wait_for finished "$parent"
wait_for test -s before.json
child=$(jq -er .id child.json)
pmc run get "$child" --json >original.json
jq -e '.status=="running" and .attempt==1 and (.execution_ref | length>0)' original.json >/dev/null
stop
touch offline
wait_for test -f writing
sleep 1
start
# A failed CLI returns a JSON error even if a native process survives.
wait_for test -s checkpoint.json
jq -e --arg c "$child" '.id==$c and .checkpoint.summary=="Sample verified"' checkpoint.json >/dev/null || {
    jq -r '.error.code' checkpoint.json >&2; exit 1;
}
wait_for finished "$child"
pmc run get "$child" --json | jq -e --slurpfile old original.json \
    '.attempt==$old[0].attempt and .execution_ref==$old[0].execution_ref and .target==$old[0].target' >/dev/null
wait_for test -s returned.json
next=$(jq -er .run_id returned.json)
wait_for finished "$next"
pmc run list --json | jq -e --arg child "$child" --arg parent "$parent" --arg next "$next" \
    '[.items[].id]|sort==([$child,$parent,$next]|sort)' >/dev/null
pmc update list --target-type work --target-id "$work" --json | jq -e --arg c "$child" --arg n "$next" \
    '[.items[]|[.run_id,.summary]]|sort==([[$c,"Before restart"],[$c,"Measured sample"],[$n,"Reviewed: Sample verified"]]|sort)' >/dev/null
echo 'Passed: same Work, Worker Run, attempt and HC terminal; both outage writes saved; one return to the original native Manager.'
PROBE
