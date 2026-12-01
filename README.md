# Personal Mission Control

Personal Mission Control (PMC) helps a person and their agents keep track of ongoing responsibilities, delivered artifacts, verification evidence and the next action. An agent can record an artifact even when it started the work outside PMC.

PMC v3 includes a self-hosted Go HTTP server, a local SQLite database, a web workspace and a standalone HTTP CLI. The browser and CLI share the server’s durable state. Source-control observation and agent execution are optional.

The implementation follows the v1.3 product design and the v1.3.3 workspace preview.

## Run locally

Build from the v3 branch with the Go version in `go.mod`. The optional browser build uses Node 20.19+ on the 20.x line or Node 22.12+. Use `make build` alone for the Go server and CLI.

```sh
git clone --single-branch --branch v3 https://github.com/zxdvd/agent-mission-control.git
cd agent-mission-control
make build
make web
./bin/pmc-server --db ./data/pmc.db
```

Open `http://127.0.0.1:8080` in a browser. The server detects `web/dist` from its working directory. To serve a build in another location, use `--web-dir DIR` or `PMC_WEB_DIR`, with the flag taking precedence. An explicitly configured directory must contain the built `index.html`. The server and CLI work without a browser build or Node at runtime.

In another terminal, create a responsibility and register its output. The example uses `jq` to pass the returned ID to the next command.

```sh
./bin/pmc doctor --json
work=$(./bin/pmc work add --title 'Track a delivery' --json | jq -er .id)
./bin/pmc artifact add https://example.org/reports/delivery --work "$work"
./bin/pmc work get "$work" --json
./bin/pmc activity --json
```

Run `pmc --help` for command groups and `pmc <group> <command> --help` for flags and examples. Use `--input FILE` or `--input -` for structured input. Batch commands report per-item results and return exit code 3 on partial failure. When a command accepts a request ID, keep that ID and the same payload across retries.

## Read-only trial on macOS

From the checkout, run `make build` with Go 1.26 or later. The trial uses macOS system utilities, a new database and a fresh process environment. It reserves an available loopback port, disables automatic execution and leaves SCM unconfigured. The CLI commands only read from this trial server.

```sh
(
  set -eu
  pmc_repo=$(pwd -P)
  pmc_trial=$(mktemp -d "${TMPDIR:-/tmp}/pmc-trial.XXXXXX")
  mkdir -m 700 "$pmc_trial/home" "$pmc_trial/project"
  env -i HOME="$pmc_trial/home" PATH=/usr/bin:/bin \
    PMC_RUNTIME_DISABLED=1 PMC_AGENT_CWD="$pmc_trial/project" \
    "$pmc_repo/bin/pmc-server" --listen 127.0.0.1:0 --db "$pmc_trial/pmc.db" \
    >"$pmc_trial/server.log" 2>&1 &
  pmc_pid=$!
  trap 'kill "$pmc_pid" 2>/dev/null || :; wait "$pmc_pid" 2>/dev/null || :' EXIT

  pmc_ready=
  for attempt in 1 2 3 4 5; do
    pmc_address=$(sed -nE 's/.*"msg":"server listening","address":"(127[.]0[.]0[.]1:[0-9]+)".*/\1/p' "$pmc_trial/server.log")
    if [ -n "$pmc_address" ] && curl -fsS --max-time 1 "http://$pmc_address/healthz" >/dev/null 2>&1; then
      pmc_ready=1
      break
    fi
    sleep 1
  done
  if [ -z "$pmc_ready" ]; then
    cat "$pmc_trial/server.log" >&2
    exit 1
  fi

  pmc_read() {
    env -i HOME="$pmc_trial/home" PATH=/usr/bin:/bin \
      "$pmc_repo/bin/pmc" --server "http://$pmc_address" "$@" --json
  }
  printf 'Trial files: %s\n' "$pmc_trial"
  pmc_read doctor
  pmc_read overview
  pmc_read work list --status open
  pmc_read delivery --audience mine --view ready
  pmc_read runtime status
)
```

`doctor` should show a healthy database, disabled automatic execution and unconfigured SCM sources. Delivery returns `items: []` and `coverage.confirmed_zero: false` because the trial has no SCM connection to establish whether any changes are ready. The server stops after the commands finish. For optional agent execution, configure the harness and project directory under Automatic execution.

## Connecting clients

The default address is `http://127.0.0.1:8080`. Use `pmc config set server URL` for a persistent address or `pmc --server URL …` for one invocation. `PMC_SERVER` overrides local configuration. A non-loopback listener requires `PMC_API_TOKEN`. Use that token in the browser’s connection setup and as the CLI’s `PMC_API_TOKEN`. When crossing a network, use an SSH tunnel or an HTTPS reverse proxy that preserves the requested Host.

The HTTP API lives under `/api/v1`. For example, `GET /api/v1/overview` provides a bounded summary and `GET /api/v1/work/{id}` returns a work item with its related artifacts. Poll `GET /api/v1/activity` for changes.

## Develop the web workspace

Run the development server against a separate database to keep test writes separate from day-to-day work.

```sh
make build
PMC_RUNTIME_DISABLED=1 ./bin/pmc-server --listen 127.0.0.1:8081 --db ./data/dev.db
```

In another terminal, install the locked dependencies and start Vite with hot reload.

```sh
npm --prefix web ci
PMC_DEV_API_TARGET=http://127.0.0.1:8081 npm --prefix web run dev
```

Open `http://127.0.0.1:5173`. Vite proxies `/api` and `/healthz` to `PMC_DEV_API_TARGET`, which defaults to `http://127.0.0.1:8080`.

For production, deploy the contents of `web/dist` together. After initial startup with a build present, an atomic switch of the configured release-directory symlink picks up the next build without restarting Go. Keep prior fingerprinted assets available while clients may still be loading the previous build.

## Checks

```sh
make check
```

The Go check runs unit tests, vet, both CGO-free builds and a CLI/server smoke test. The smoke test uses jq, curl and GNU `timeout`. On macOS, `make test vet` runs the Go checks using the standard tools available with Go and Make.

`make web` installs the locked JavaScript dependencies, type-checks the workspace and builds `web/dist`. To run the browser smoke tests against a real server, build both parts and install Playwright’s Chromium.

```sh
make build web
(cd web && npx playwright install chromium && npm run test:e2e)
```

After Chromium is installed, `make check-web` rebuilds both parts and runs the browser tests.

[Native runtime probes and tested versions](docs/runtime-checks.md)

## Observe a source-control instance

Set `PMC_GITLAB_URL` or `PMC_GERRIT_URL` to the instance URL before starting the server. An instance URL enables watching registered review links on that host. Provide `PMC_GITLAB_USER` or `PMC_GERRIT_USER` to enable discovery for the configured account. Limit discovery with the corresponding comma-separated `PMC_GITLAB_PROJECTS` or `PMC_GERRIT_PROJECTS`.

Use a read-only account credential in `PMC_GITLAB_TOKEN` or `PMC_GERRIT_TOKEN` where required. For Gerrit, supply the account name with its HTTP credential. Some public GitLab instances allow anonymous MR reads while restricting discussions. Inspect the returned snapshot's coverage and last successful observation time.

For the v1.3.3 delivery views, list fresh changes the SCM reports as eligible to merge, or switch to the reviewer's queue.

```sh
./bin/pmc delivery --audience mine --view ready --json
./bin/pmc delivery --audience review --merge open --json
```

Delivery returns `items` and `coverage`. Use `coverage.confirmed_zero` for the empty ready-to-merge view. A source that is unconfigured, still syncing, or inaccessible can return an empty list while the actual count is unknown.

## Backup and restore

Stop the server, then run the following command with a new destination path.

```sh
./bin/pmc-server backup --db ./data/pmc.db --output ./pmc-backup.db
```

To check a backup, start the server with `--db` pointing at a copy of the backup. The restored database carries a marker that holds automatic runtime dispatch. Read `pmc doctor`, inspect pending inputs and runs, and reconcile external work. Restart with `--resume-runtime` after reconciliation.

## Automatic execution

Install Herdr Core (`hc`) and configure a Codex CLI worker or a DSH headless manager on the server host. Install `pmc` beside `pmc-server`, add it to the server’s PATH, or set `PMC_CLI_BIN` to its executable path. The launcher gives the agent that absolute path. Confirm the agent shell can reach `PMC_SERVER`. Set `PMC_AGENT_CWD` to the working directory for new sessions. Override binary paths with `PMC_HC_BIN`, `PMC_CODEX_BIN` or `PMC_DSH_BIN`. Run `pmc runtime status` to inspect profiles and concurrency. Use `PMC_RUNTIME_DISABLED=1` to operate in manual mode.

Manager Chat defaults to DSH Headless. On a Codex-only host, select **Codex · Herdr Core** in the delegation composer. The selected runtime uses the Manager execution slot. You can enter an absolute project directory on the server host or leave it blank to use `PMC_AGENT_CWD`.

Codex's standard workspace-write sandbox can block loopback HTTP. For automated runs, configure the worker's network policy to permit its PMC endpoint. For the local integration check, a dedicated test Codex profile used `[sandbox_workspace_write]` with `network_access = true`; this permits network access from that test sandbox. The server preserves the configured sandbox policy.

The Run settings panel can save work slots from 1 to 100 and urgent slots from 0 to 50. Saved limits apply to new execution claims and persist across restarts. Active runs continue when a limit is lowered. The manager limit comes from `PMC_MANAGER_SLOTS`. Manual mode holds these settings until automatic execution is enabled.

An agent reads `pmc context` for its assigned inputs and submits `pmc checkpoint --summary '…'` before its turn ends. The launcher binds those commands to the run attempt and server. Use `pmc run get ID` to inspect the recorded session, runtime outcome and checkpoint.
