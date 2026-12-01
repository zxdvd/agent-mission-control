# Personal Mission Control

Personal Mission Control (PMC) helps a person and their agents keep track of ongoing responsibilities, delivered artifacts, verification evidence and the next action. An agent can record an artifact even when it started the work outside PMC.

The v3 implementation starts with a self-hosted Go HTTP server, a local SQLite database and a standalone HTTP CLI. The server owns durable state. A workstation or an external agent can use the CLI against the same server. Source-control observation and agent execution are optional capabilities.

Development follows the v1.3 product design. The HTTP API supplies the delivery, attention, schedule and execution facts used by the v1.3.3 UI preview. The web interface is being developed separately.

## Run locally

Build from the v3 branch with the Go version in `go.mod`. The CLI and server are separate binaries.

```sh
git clone --single-branch --branch v3 https://github.com/zxdvd/agent-mission-control.git
cd agent-mission-control
mkdir -p bin data
CGO_ENABLED=0 go build -o bin/pmc-server ./cmd/pmc-server
CGO_ENABLED=0 go build -o bin/pmc ./cmd/pmc
./bin/pmc-server --db ./data/pmc.db
```

In another terminal, create a responsibility and register its output. The example uses `jq` to pass the returned ID to the next command.

```sh
./bin/pmc doctor --json
work=$(./bin/pmc work add --title 'Track a delivery' --json | jq -er .id)
./bin/pmc artifact add https://example.org/reports/delivery --work "$work"
./bin/pmc work get "$work" --json
./bin/pmc activity --json
```

Run `pmc --help` for command groups and `pmc <group> <command> --help` for flags and examples. Use `--input FILE` or `--input -` for structured input. Batch commands report per-item results and return exit code 3 on partial failure. When a command accepts a request ID, keep that ID and the same payload across retries.

## Connecting clients

The default address is `http://127.0.0.1:8080`. Use `pmc config set server URL` for a persistent address or `pmc --server URL …` for one invocation. `PMC_SERVER` overrides local configuration. A non-loopback listener requires `PMC_API_TOKEN`; set the same bearer token for the CLI and use HTTPS through a reverse proxy or an SSH tunnel when crossing a network.

The HTTP API lives under `/api/v1`. For example, `GET /api/v1/overview` provides a bounded summary and `GET /api/v1/work/{id}` returns a work item with its related artifacts. Poll `GET /api/v1/activity` for changes. A UI can use these same endpoints.

## Checks

```sh
make check
```

The full check runs unit tests, vet, both CGO-free builds and a CLI/server smoke test. The smoke test uses jq, curl and GNU timeout.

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

Install Herdr Core (`hc`) and configure a Codex CLI worker or a DSH headless manager on the server host. Put `pmc` on the agent shell’s PATH and confirm the shell can reach `PMC_SERVER`. Set `PMC_AGENT_CWD` to the working directory for new sessions. Override binary paths with `PMC_HC_BIN`, `PMC_CODEX_BIN` or `PMC_DSH_BIN`. Run `pmc runtime status` to inspect profiles and concurrency. Use `PMC_RUNTIME_DISABLED=1` to operate in manual mode.

Codex's standard workspace-write sandbox can block loopback HTTP. For automated runs, configure the worker's network policy to permit its PMC endpoint. For the local integration check, a dedicated test Codex profile used `[sandbox_workspace_write]` with `network_access = true`; this permits network access from that test sandbox. The server preserves the configured sandbox policy.

An agent reads `pmc context` for its assigned inputs and submits `pmc checkpoint --summary '…'` before its turn ends. The launcher binds those commands to the run attempt and server. Use `pmc run get ID` to inspect the recorded session, runtime outcome and checkpoint.
