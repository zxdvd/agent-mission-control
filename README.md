# Personal Mission Control

Personal Mission Control (PMC) helps a person and their agents keep track of ongoing responsibilities, delivered artifacts, verification evidence and the next action. An agent can record an artifact even when it started the work outside PMC.

PMC v3 includes a self-hosted Go HTTP server, a local SQLite database, a web workspace and a standalone HTTP CLI. The browser and CLI share the server’s durable state. Source-control observation and agent execution are optional.

The implementation follows the v1.3 product design and the v1.3.3 workspace preview.

For the design history, current architecture and decision records, see the [PMC v3 design guide / 设计文档](docs/README.md). Contributors can start with the [repository constraints](AGENTS.md).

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

## Install or update agent skills

From a v3 checkout, run the installer as the account that runs the agent. Use the same command on the workstation and on the PMC execution host.

```sh
sh scripts/install-skills.sh "$HOME/.agents/skills"
```

The three skills are [`pmc`](skills/pmc/SKILL.md), [`pmc-manager`](skills/pmc-manager/SKILL.md), and [`pmc-worker`](skills/pmc-worker/SKILL.md). Pass a different destination if your agent scans a different skills directory. The installer uses local Git history to identify exact shipped copies of the old `manager` and `worker` skills and moves those directories to a backup beside the skills directory. It leaves unrecognized directories and symlinks in place. If you recognize a remaining directory as a customized PMC skill, move it outside the agent's skill paths and save your edits before reinstalling or merging them into the renamed skill. Leave unrelated skills in place.

Runtime roles still use `manager` and `worker`. For a saved schedule that you confirm uses an old PMC skill, read its current revision with `pmc schedule get ID --json`, then use `pmc schedule update ID --skill pmc-manager --expected-revision REV --json`, or `pmc-worker` for the old Worker skill. Already queued prompts retain their original text.

Skill files can be updated without restarting PMC or interrupting a running execution. Use a new agent session to verify the renamed skills. If an open Codex or DSH session still shows the old names, reopen that agent session.

## Read-only trial on macOS

From the checkout, run `make build` with Go 1.26 or later. The trial uses macOS system utilities, a new database and a fresh process environment. It reserves an available loopback port, disables automatic execution and leaves SCM unconfigured. The CLI commands only read from this trial server.

```sh
(
  set -eu
  pmc_repo=$(pwd -P)
  pmc_trial=$(mktemp -d "${TMPDIR:-/tmp}/pmc-trial.XXXXXX")
  mkdir -m 700 "$pmc_trial/home"
  env -i HOME="$pmc_trial/home" PATH=/usr/bin:/bin \
    PMC_RUNTIME_DISABLED=1 \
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

After you connect in the browser, new tabs in the same browser profile share the login for that PMC origin (scheme, host and port). To upgrade an existing tab-based login, refresh the signed-in tab once. Choose **设置 → 浏览器登录 → 退出登录** to sign out all tabs for that origin in the current profile. PMC exchanges the API token for a browser session and removes the old per-tab token. The session survives PMC server restarts, expires after 30 days at the latest, and requires a new login after the service token changes.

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

In **设置**, configure a GitLab instance using the local `glab` login, or a Gerrit instance using an existing SSH alias. Test the connection, save, then restart `pmc-server` with the same database. The source status reflects the running service. See the [personal MR and CR setup](docs/local-scm.md).

A saved SCM configuration covers both providers, the recent activity window and the three polling intervals. A blank interval inherits the environment value or the built-in default. A saved Feishu configuration applies separately. Each section falls back to the service environment when it has no saved configuration. Restoring the environment settings also takes effect after a restart. Executable paths and advanced deployment options continue to come from the service environment.

The CLI and Manager can use `pmc settings scm` and `pmc settings feishu` with `get`, `test`, `set` and `clear`. Pass a settings object to `set --input FILE` or pipe it to `set --input -`. A successful connection test leaves the saved configuration unchanged. Use `pmc runtime concurrency get` to read the slot limits and revision, then `pmc runtime concurrency update --work 4 --urgent 1 --revision REV` to apply new limits.

Set `PMC_GITLAB_URL` or `PMC_GERRIT_URL` to the instance URL before starting the server. Automatic observation defaults to the last **60 days of provider activity**. Set the window in Settings or use `PMC_SCM_HISTORY` with a duration such as `1440h`. GitLab and Gerrit filter discovery by the last update on the source. Older items stay in local history and can be refreshed individually. Provide `PMC_GITLAB_USER` or `PMC_GERRIT_USER` to enable discovery for the configured account. Limit discovery with the corresponding comma-separated `PMC_GITLAB_PROJECTS` or `PMC_GERRIT_PROJECTS`.

Use a read-only account credential in `PMC_GITLAB_TOKEN` or `PMC_GERRIT_TOKEN` where required. For Gerrit, supply the account name with its HTTP credential. Some public GitLab instances allow anonymous MR reads while restricting discussions. Inspect the returned snapshot's coverage and last successful observation time.

Delivery opens on **我的交付 → 进行中**. Switch to **全部** or **已合并** to see completed changes. A source list can confirm that an MR or CR is open or merged while its detail is still pending. Review and merge readiness require detail evidence. The creation date comes from the source and appears as a dash when unavailable.

The CLI can list ongoing changes, confirmed merge candidates or the assigned review queue.

```sh
./bin/pmc delivery --audience mine --view open --json
./bin/pmc delivery --audience mine --view ready --json
./bin/pmc delivery --audience review --view open --json
```

Delivery returns `items` and `coverage`. Use `coverage.confirmed_zero` for the empty ready-to-merge view. A source that is unconfigured, still syncing, or inaccessible can return an empty list while the actual count is unknown.

In diagnostics, each provider reports the coverage of its last list check. An individual change can still have an older detail snapshot. Open the affected MR or CR to see the last detail error and request a refresh for that change.

## Backup and restore

Stop the server, then run the following command with a new destination path.

```sh
./bin/pmc-server backup --db ./data/pmc.db --output ./pmc-backup.db
```

Web integration settings are stored next to the database in `<database>.integrations.json`. This owner-only file can contain the saved Feishu app secret. The SQLite backup excludes it. Supply the environment settings or reconfigure the integrations when moving to a fresh installation.

To check a backup, start the server with `--db` pointing at a copy of the backup. The restored database carries a marker that holds automatic runtime dispatch. Read `pmc doctor`, inspect pending inputs and runs, and reconcile external work. Restart with `--resume-runtime` after reconciliation.

## Work reply preferences

The PMC service account can publish one page of Markdown about how to present Work answers. For a read-only **询问 Manager** question on a Work, the Manager receives the current non-sensitive wording preference alongside the question and answers in one model call. The question takes priority. A preference grants no authority to dispatch or approve work. Web answers and clarification requests stay in the original conversation. Chat messages never update the preference file.

本 Memory 仅供 PMC Manager 调整答复风格，Worker 不作执行指令。

Preferences are off by default. To enable them, use the ordinary account that runs PMC. Create a private directory alongside the workspace database. Use the physical absolute directory path, without symlinks. A Worker running as the same OS user can also change this file.

```sh
db=/absolute/path/to/your/workspace.db
prefs="$(dirname "$db")/reply-preferences"
mkdir -m 0700 "$prefs"
printf '%s\n' 'Lead with the conclusion and then give the evidence.' |
  pmc-server preferences set --db "$db" --dir "$prefs" --expect new
pmc-server preferences check --db "$db" --dir "$prefs"
```

Add `--expression-preferences-dir "$prefs"` to the server command and restart once. New questions read the current publication. For an explicit edit, run `preferences show` with the same `--db` and `--dir`, then use the returned revision with `set --expect REV` or `clear --expect REV`. A stale revision fails. The limit is 8 KiB. If the preference cannot be read, the Manager answers normally.

**Move an existing read-only publication.** You can keep the original administrator-owned directory and startup flag as they are. To move an existing workspace to ordinary-account maintenance, upgrade the binary and copy its publication as the service account. Use the same database path, the existing directory dedicated to that workspace, and a fresh destination. Keep the original intact.

```sh
old=/absolute/path/to/existing/reply-preferences
mkdir -m 0700 "$prefs" &&
  cp "$old"/*.md "$prefs/" &&
  pmc-server preferences check --db "$db" --dir "$prefs"
```

Compare the returned text and revision with `pmc-server preferences check --db "$db" --dir "$old"`, then switch the startup flag to the new directory and restart. Copying preserves both the Markdown and its revision. To roll back, point the flag at the original directory and restart. Later edits remain in the new directory. To turn preferences off, remove the flag and restart. Back up the preference directory separately from SQLite. Publications are keyed by the physical database path.

## Project group plans

Open an existing project and use its Manager chat to record or correct a named group's goal, evidence and next steps. A paired private chat can name the same project and group. Identify the original Works and the update or verification supporting each claim. The project drawer shows the saved plan next to its members, with links to the source records. An unspecified owner stays unassigned. Reading or correcting a plan leaves execution to a separately authorized request.

## Continuing a project delegation from Web

For an active project delegation, open its receipt in the original Web Manager conversation and select **回复此委托**. Send the new direction or evidence and say what you want advanced within the existing scope. The saved receipt identifies the delegation to resume. A valid instruction goes to its original native Manager and keeps the grant and independent waits. After settlement, follow the original receipt’s links to results on the original Works. Use the receipt for the specific delegation when a project has more than one.

For a new continuing assignment, give the Web Manager the project, goal, allowed actions and where results belong. Explicitly ask it to keep choosing useful work across turns, then review and confirm the original instruction once. The accepted assignment has its own execution scope. Its native Manager can advance several Works in one session and records meaningful progress on the original cards. It can do the work directly, using native subagents for independent work whose results return to the parent session.

Ask about saved status in Web Manager or paired Feishu private chat. A status question grants no work. Use the original Web receipt for continuing delegation instructions and controls.

For automatic SCM follow-up, use an open watched review in `managed` mode with an open Work as its primary target. A tracked GitLab MR can also use its sole producing Work. For a tracked Gerrit CR, use its observations as read-only evidence and register an explicit merge wait when needed. Review-change wakes for Gerrit require the managed primary Work. After the initial observation, a supported change in revision, final CI, or review evidence can return to the original native owner when PMC still verifies one active delegation for that Work and no other executor. Provider content supplies facts only.

Use `pmc artifact get ARTIFACT_ID --json` for the current source snapshot, revision, review evidence and coverage, and `pmc activity --object-id ARTIFACT_ID --json` for recorded activity. Use `pmc update list --target-type artifact --target-id ARTIFACT_ID --json` for saved findings and results. Partial coverage leaves unobserved comments or resolution unknown. Check the original owner and exact revision before acting and save evidence on the original Work or Artifact.

To wait for a confirmed merge, the active project Manager can run `pmc schedule add --work WORK_ID --when-gitlab-merged ARTIFACT_ID --return-to-manager` or use `--when-gerrit-merged`. Use the open Work and its directly linked review with a fresh observation from the configured SCM Watch. For a managed review, the Work must be its exact primary follow-up target, with a current continuing delegation and no outside executor taking over. The merge receipt returns to this Manager and the original Work.

After a delivery or blocker, the native owner checks the current evidence and existing executors, then advances any useful independent Work within the grant. If using a PMC Worker whose result the owner needs, request `--return-to-manager` at dispatch. Save the actual outcome on the original record. When yielding, preserve registered returns. Use `pmc checkpoint --summary 'verified outcomes' --project-disposition waiting --next 'dependency and who or what can resolve it'` if the remaining scope genuinely waits. Use `--project-disposition no_action` with a reason if the scope is met or no useful authorized action is available. A concrete ready Work can carry over via `--ready-work WORK_ID --next 'concrete next step'` for a later Worker return or ordinary answered Web message. Open Attention when only the operator can supply the needed decision, permission or action. A summary alone can leave the next action unrecorded. PMC can request one corrective return for an eligible missing handoff in the same native session.

Prefer the Worker and SCM events above. When a specific fact needs checking later and no reliable event will report it, the owner can register a one-time review. This needs a confirmed Web grant that explicitly permits reviews without a new delivery and gives a deadline with its timezone, or one-time operator permission as described below. Old grants and old confirmation previews that only cover a new delivery retain that narrower permission after upgrade.

```sh
pmc checkpoint --summary 'what changed and why a review is due' \
  --review-purpose 'stable name for this business check' \
  --next 'the fact to verify and what it would unlock' --after 20m
```

Run this from the active project owner's PMC execution context. Add `--review-work WORK_ID` when the review concerns one open Work. The timer can resume the original native Manager without a new execution delivery or a new Work. If the condition is unchanged, keep that wait and check the rest of the authorized project. The timer alone cannot renew itself. The `--ready-work WORK_ID --next 'what to verify on delivery' --after 2h` form checks once for a new `execution_delivered` report on that Work.

To stop the delegation, open the receipt beneath the original Web request and select **停止持续委托**. The receipt shows its saved status after refresh. To request a stop or a narrower scope in chat, select the project, describe the change and confirm the resulting proposal. If several grants share the project, identify the original Manager Run. A later restriction invalidates earlier arrangements. A Worker already executing can finish and keep its receipt. After withdrawal its receipt cannot restart the assignment. The original Run and Work records remain available for inspection.

### DEV check on an existing delegation

1. Build the server, CLI and web assets from the approved v3 commit and [install its skills](#install-or-update-agent-skills) for the runtime account. Use the existing DEV release procedure and database. The source build reports `dev` by default. For an exact server check, stamp its build with `-ldflags "-X main.version=FULL_SHA"` and compare `pmc doctor --json`'s `version` against the approved commit after switching. Check `status` is `ok` and `restore_pending` is false.
2. Select the original active Web receipt for the specific delegation. If a Run, input or valid wait can still resume the owner, let that path act. Otherwise, use the [configured DEV origin and operator token](#connecting-clients) in `PMC_SERVER` and `PMC_API_TOKEN`. From the original receipt in `GET /api/v1/manager/chat`, set `ORIGINAL_TURN_ID` and its current `GRANT_REVISION`. Choose a stable `REQUEST_ID`. Leave `WAKE_REVIEW_UNTIL` unset for a plain wake. Set it only if the operator explicitly allows this wake to arrange one offline review. Give a future RFC3339 deadline with a timezone, no later than any original finite cutoff. The saved grant is unchanged.

   ```sh
   (
     set +x
     set -eu
     : "${PMC_API_TOKEN:?Load the DEV operator credential}"
     origin=${PMC_SERVER:?Set the DEV PMC origin}
     chat="${origin%/}/api/v1/manager/chat/messages"
     pmc_api() {
       printf 'Authorization: Bearer %s\n' "$PMC_API_TOKEN" |
         curl -q -fsS --proto '=http,https' --header @- "$@"
     }
     grant=$(pmc_api "$chat/${ORIGINAL_TURN_ID:?}" |
       jq -ce --argjson rev "${GRANT_REVISION:?}" '.project_delegation | select(.active and .revision == $rev)')
     body=$(jq -cn --argjson g "$grant" --arg id "${REQUEST_ID:?}" --arg until "${WAKE_REVIEW_UNTIL:-}" '
       {request_id: $id, text: "Wake the original project owner once.", confirm_turn_id: $g.accepted_turn,
        project_id: $g.project_id, wake_delegation_revision: $g.revision}
       + (if $until == "" then {} else {wake_review_until: $until} end)')
     pmc_api --header 'Content-Type: application/json' --data-binary "$body" "$chat" |
       jq '{id, action: .action.status, reply}'
   )
   ```

   `wake_project_manager` with action status `completed` means the wake was queued. A rejected action explains why. Use the same request ID on transport retry. The server checks the active grant, original session and existing execution or waits, and admits at most one manual wake for that revision.
3. Observe the original owner after one wake or a natural event. For natural return, follow the real Worker or SCM fact on Work A and verify it reaches the same native session. For cross-Work progress, look for a concrete result on another existing Work that the owner chose while A waited. For an offline review, use the registering Run's `handoff_schedule_id` with `pmc schedule get SCHEDULE_ID --json` and verify one due occurrence resumes that session without a new execution delivery or user message. Use the original receipt and links for results. Compare `session_id` from `pmc run get RUN_ID --json` and `native_id` from `pmc session get SESSION_ID --json`. A second operator instruction or new test job does not count as independent progress.
4. Check Overview for business results. Read **原负责人交接** in the original receipt for the recorded handoff and any review time. A genuine **需要你决定** opens the original Attention. An unverified handoff or an unrecorded next step stays visible as such. Record each observed outcome and any operator intervention separately. Leave outcomes that did not occur on the real delegation unverified.

## Optional project follow-up drafts

Projects start with follow-up off. Keep it off for ordinary project execution. To opt in to a separate first-draft workflow, open a project, choose **编辑项目 → 主动跟进 → 自动准备工作草稿**, and save. Or run `pmc project update PROJECT_ID --followup-mode draft`. Enabling it covers existing and newly imported open Work in that project. The running server checks without an open browser. It submits at most one Work per project per minute to the configured Manager model, using the project goal and context, the Work text and its latest saved updates. Model usage follows the configured provider.

Open the project's **最近准备的工作** to read the last labelled Manager draft and next step. Drafting runs only through this project setting. Ordinary Web and Feishu private chat do not trigger it. When the material is sparse, the model is asked to identify the specific missing input. Work that already has a next step, is blocked or has an execution or waiting arrangement is skipped. Each Work receives at most one automatic first draft. Model failure is visible on the project and delays its next attempt by ten minutes.

Use `pmc project update PROJECT_ID --followup-mode off` to stop. Pausing the project, manual mode (`PMC_RUNTIME_DISABLED=1`) and backup reconciliation also suspend drafting. An in-flight response is discarded if its source changes or the project is paused or switched off. The drafting path can only save text in PMC. External observation, execution and delivery require their own authorization and configuration. [Project follow-up decision](docs/adr/0006-project-drafts.md)

## Automatic execution

An existing Codex or OpenClaw conversation can stay in its original environment and keep a handoff on an existing Work. If PMC cannot verify and resume that session, continue it from the original tool. Save the next step with `pmc work update WORK_ID --continuation-md '…' --expected-revision REV` and link the actual change or evidence. The next conversation can retrieve it with `pmc context --work WORK_ID --json`. These ledger writes create no Run or Session. Native thread IDs shown by `pmc session get` come from PMC-managed executions.

In Codex shells that expose them, `CODEX_THREAD_ID` identifies the current thread and `CODEX_SESSION_ID` identifies the shared root session. Manual Work writes do not capture these variables. To reopen a saved interactive thread yourself, use `codex resume THREAD_ID` in the original workspace with access to its Codex session store.

Install Herdr Core (`hc`) and configure a Codex CLI worker or a DSH headless manager on the server host. Install `pmc` beside `pmc-server`, add it to the server’s PATH, or set `PMC_CLI_BIN` to its executable path. The launcher gives the agent that absolute path. Confirm the agent shell can reach `PMC_SERVER`. Override binary paths with `PMC_HC_BIN`, `PMC_CODEX_BIN` or `PMC_DSH_BIN`. Run `pmc runtime status` to inspect profiles and concurrency. Use `PMC_RUNTIME_DISABLED=1` to operate in manual mode.

When `pmc-server` and HC run as independent services, restarting PMC leaves HC-managed Workers running. With the updated `pmc` CLI, an execution-bound `pmc update add` or `pmc checkpoint` waits for a refused connection within its normal 30-second request timeout. If PMC returns on the same address and database, the original attempt can finish writing and its registered Manager return follows normal settlement. If the outage outlasts the CLI call, or the connection drops after sending, check the original Run with `pmc run get RUN_ID --json` and its Work updates before submitting any missing write. To reproduce with a scratch database, real HC and a scripted DSH peer, run `make build` and `PMC_TEST_HC=/absolute/path/to/hc scripts/check-worker-restart.sh`.

For optional inbound chat messages and replies in the original conversation, see the [Feishu Manager setup](docs/feishu-manager.md).

Open **Manager Chat** from the floating button on any workspace page, including inside a Work or artifact detail. The floating and full-page views show the same saved conversation. You can minimize the chat or switch pages and come back to your draft in the same tab.

The overview shows recently created open Work and saved handoffs under **最近保存**, with their saved handoffs and links to available evidence. The Manager Chat launcher marks completed results and questions that need your attention. Opening the marked conversation takes you to the associated turn. Read state is saved in the workspace.

For an open question linked to a Work, open the question and select **就本题询问 Manager** to compare the options in its text or context. The suggestion is visible in that form only. Enter your own answer and select **记录回复** to save the decision on the original Work.

For a read-only historical review, ask Manager Chat to group up to five of your open MRs/CRs with no known SCM activity for 30 days and include source links and evidence. The corresponding ledger query is `pmc artifact list --audience authored --merge open --inactive-days 30 --json`. It uses the configured author identity for each provider and the later of its detail and discovery activity dates. Rows without a known provider date do not qualify. The answer uses imported observations and reports missing evidence or incomplete coverage. The query receipt remains available in the conversation.

Global Manager Chat on the Web and in paired Feishu private messages uses one persistent DSH ACP session. Install DSH with the ACP v1 profile (verified with `0.2.2-rc.5`), configure its model provider, and keep its session storage available to the PMC service account. To install the verified release for just this Manager, run `npm install --prefix "$HOME/.local/pmc-manager" @deepseek-ai/dsh@0.2.2-rc.5` as the service account and set `PMC_MANAGER_DSH_BIN` to the absolute path of its `node_modules/.bin/dsh`. Only global Manager Chat uses this override. When unset, it uses `PMC_DSH_BIN`, then `dsh` on PATH. Workers and other DSH callers continue using their existing configuration. A Manager preset must select DSH. The execution options still select the Worker for delegated work. The Manager can respond, clarify an ambiguous request, or accept an assignment. Open a CR detail and ask `这个 CR 怎么样？`, then follow up with `刚才那个 CR 呢？` after switching pages. The conversation keeps the chosen artifact. It reads the latest cached facts in PMC with their observation times. For a fresh provider check, refresh the artifact and wait for the result before asking again.

Ask `创建一个 LiCode 项目吧` to create a PMC project. The receipt opens the saved project. Follow up with `把 LiCode 的默认工作目录改成 /srv/licode` to update its working directory. The Web forms, Manager Chat and CLI share the same PMC workspace operations. Route coverage tests check that new operations are available to the Manager and CLI. When two records match, the Manager asks which one you mean.

You can also ask the Manager to open a record, filter a list, or change the theme in the current browser. Reopening the conversation shows the saved receipt. Use its button to repeat the browser action. The browser handles copying a record link and entering credentials in the corresponding settings form.

An accepted execution assignment links to its Work and Run. To continue or revise an existing assignment, refer to that Work, for example `继续 W_…，先核对最新评审意见。`. A verified Work ID or known artifact link also lets you refer to older records. Ask `先暂停这个工作。` to pause a linked responsibility. If an earlier execution still needs confirmation, its status stays visible while a replacement waits. The **加载更早消息** control opens older turns, and linked receipts show current Run state and recorded checkpoints.

Manager Chat uses the existing `PMC_AGENT_CWD` workspace. To select a directory just for this chat, set `PMC_MANAGER_CWD` to its absolute path (for example, the path to `team-workspace`). DSH loads project rules there. With no setting, the first session uses the service working directory. On restart PMC resumes the saved session in its original directory. Changing the setting to a different physical directory starts a fresh native conversation. The Web history and business receipts stay in SQLite. PMC sends the current message and relevant facts, including an explicitly quoted turn or the preceding operation receipt when applicable. PMC executes validated operations itself. A read produces its saved result receipt in the same turn. The operator can ask a further question about that receipt. PMC does not send a second automatic model prompt or replay the chat transcript. An interrupted prompt with an unknown outcome is marked for review and the next message can proceed. PMC-dispatched Worker and Manager Runs use the Herdr execution scheduler.

An operator can delegate a specific later Worker step on the same Work and explicitly allow the Manager to pick it up on a later occasion. When the first result arrives, the Manager can run the step immediately or retain it if its prerequisites hold. After answering an ordinary Web or paired private message, or handling another Work’s result, the same Manager may pick up retained steps that still have their original authorization and current handoff. Each result stays on its original Work. A separately resumed step has its own receipt on the original request. Stages continued without a break share one final receipt.

- **Codex conversation.** Install Codex so PMC can read its effective configuration through `app-server`. Configure a model and API-key access to a Responses API endpoint that accepts structured JSON output. PMC supports `OPENAI_API_KEY`, a native API-key login with file storage, or a compatible custom Responses provider with its configured bearer or `env_key` credential. The endpoint uses HTTPS, with HTTP available for loopback fixtures. A native ChatGPT or OAuth-only login requires a separate supported API-key provider for Web conversation.
- **DSH conversation.** Use a compatible DSH Headless profile with a configured model provider. PMC verifies that the profile supports a model-only call with the headless Agent runner disabled. An unavailable or unsupported provider appears as a conversation error. Configure an available provider and retry the saved message.

Create a project in **目标与项目** or use the CLI. You can set its default working directory to an absolute path on the execution host. Goals and services can still be created under the same menu. A Manager can use the same CLI commands as the person operating the workspace.

```sh
project=$(pmc project create --title 'Mission Control' --default-cwd "$PWD" --json | jq -er .id)
pmc project get "$project"
pmc run dispatch --manager default --project "$project" --prompt 'Review the open work'
pmc project update "$project" --clear-default-cwd
```

For a new execution, an explicit `--cwd` overrides the project's directory. A resumed session keeps its original directory. A work item can inherit the directory from its project. In Manager Chat, select the project under **执行选项** to use its directory. With no directory selected or inherited, PMC uses the directory from which the server was started. An existing `PMC_AGENT_CWD` setting still overrides that last fallback.

Changing the project directory affects new dispatches and future schedule occurrences. A manual request or schedule occurrence that has already queued with a project directory keeps that directory.

For a separate chat assignment, tell Manager Chat explicitly that the new work is a separate assignment. For an explicit Manager Run, use `pmc run dispatch --manager default --independent --prompt 'Describe the new task'`. This command uses the Manager slot and creates a separate execution scope, leaving any earlier missing checkpoint available for reconciliation.

For an older Run that ended without a checkpoint, open its execution detail or use `pmc run get RUN_ID --json`. On the original host, PMC can recover a recorded connection error if the matching Codex session log is still available. The `historical_review` field lists any project creation attributed to that Run. To retire a mistaken dispatch, cancel the associated Work and reconcile the Run after confirming it is inactive. Leave retry off to preserve the original input without scheduling it again. If a retained input is still eligible later, open the original Run and choose **重新入队保留输入**. PMC checks the input’s current event, schedule revision, and owner before requeuing it.

After upgrading from `5d2489a`, the receipt for a Manager follow-up accepted on the same binding may still show the earlier run ID. Use Pending or `pmc pending list --target-kind manager --target default --json` to find the original input, and keep it queued to avoid a duplicate independent dispatch. After confirming the earlier run's terminals are inactive and checking its external results, run `pmc run reconcile RUN_ID --confirmed-inactive --retry=false`. The scheduler can then claim the original queued follow-up once when a slot is available.

The Run settings panel can save work slots from 1 to 100 and urgent slots from 0 to 50. Saved limits apply to new execution claims and persist across restarts. Active runs continue when a limit is lowered. The manager limit comes from `PMC_MANAGER_SLOTS`. Manual mode holds these settings until automatic execution is enabled.

An agent reads `pmc context` for its assigned inputs and submits `pmc checkpoint --summary '…'` before its turn ends. The launcher binds those commands to the run attempt and server. Use `pmc run get ID` to inspect the recorded session, runtime outcome and checkpoint.

### Model preferences and selection

In **设置 → 模型设置**, use **模型使用偏好** to describe which models you have and when to use them. You can discuss preferences in Manager Chat and ask it to save standing guidance. Settings and the CLI show the saved value. Instructions about the model for a single task apply to that task.

Replace the example names below with model IDs available to your runtime. The Manager can use the standing preference for later delegations. Its own launch uses the explicit selection, a compatible role default, or the runtime default.

```sh
revision=$(pmc settings models get --json | jq -er .revision)
pmc settings models update --revision "$revision" \
  --guidance '我有 ab、cd、ef。日常整理优先 ab，复杂分析优先 cd，独立审查优先 ef。请记录选择理由。'
```

In Manager Chat, ask `把以下内容保存为模型使用偏好：日常整理优先 ab，独立审查优先 ef。` Open **设置 → 模型设置** or use `pmc settings models get` to read back the change. An explicit `pmc run dispatch` still schedules an execution.

With an empty catalog, a delegation can name a native model directly. For example, `pmc run dispatch --work WORK_ID --profile codex --model MODEL_ID --model-effort high --prompt 'Review the release'`.

For a controlled catalog, define **模型预设** with an ID, runtime, model and optional effort. Set **角色默认预设** using the `manager`, `worker` and `reviewer` roles. With a nonempty catalog, a native selection must match a configured runtime, model and effort. Selecting a preset by ID automatically uses its saved effort. Pass a partial JSON update through `--input FILE` or `--input -` with `revision` from the latest read. A supplied `presets` list or `defaults` object replaces that collection. Pass `--guidance=` with the current revision to clear the text. To clear the entire catalog and its defaults together, pass `"presets":[]` and `"defaults":{}`. Saved choices apply to new selections without a restart.

```sh
# Use a model available to the execution host's Codex runtime.
review_model='your-codex-model-id'
revision=$(pmc settings models get --json | jq -er .revision)
jq -n --argjson revision "$revision" --arg model "$review_model" \
  '{revision:$revision, presets:[{id:"review",profile:"codex",model:$model,effort:"high"}], defaults:{reviewer:"review"}}' |
  pmc settings models update --input - --json

pmc run dispatch --work WORK_ID --model-preset review --model-role reviewer \
  --model-reason 'Review the release diff' --model-locked --prompt 'Review the release changes'
```

#### An installed Codex Worker launcher

A Worker preset can select an operator-approved Codex wrapper when the same model ID is available through different local entry points.

1. Install a versioned regular executable file on the Worker host. If the installed entry is a symlink, register a short forwarding script that calls it with `exec /path/to/installed-entry "$@"`. It must accept PMC's Codex `exec` and `exec resume` arguments, preserve the working directory and execution context for `pmc checkpoint`, and share the service's Codex session store. Keep the launcher, the provider configuration it selects, and its dependencies stable at that version. Protect the installation from writes by Workers.
2. Set this environment variable on **pmc-server** and restart the service. Substitute your installed absolute path. Each value names one executable. The service account needs execute permission and read access for the identity check. The launch host uses `/usr/bin/sha256sum` or `/usr/bin/shasum` to check the entry when HC starts the process.

   ```sh
   PMC_CODEX_WORKER_LAUNCHERS='{"lab-v1":"/opt/pmc/launchers/lab-v1"}'
   ```

3. In **设置 → 模型设置 → 模型预设**, save a Codex preset such as `lab-worker` with the native model ID and Worker launcher alias `lab-v1`. Dispatch with `pmc run dispatch --work WORK_ID --model-preset lab-worker --prompt 'Review the release'`. The equivalent preset JSON is `{"id":"lab-worker","profile":"codex","model":"your-model-id","launcher":"lab-v1"}`.

PMC records the approved executable identity when the preset is saved and copies it into the accepted Run. Queued inputs, retries and pinned sessions retain that identity. Removing or changing the approved entry blocks its use and exposes the reason on the Run or pending input. For a new route, install a new version, register a new alias, and select it for new work. Keep the old entry available while its queued work or sessions need it. The wrapper owns its provider credentials and configuration. PMC can check the approved entry, while a routing change inside one of its external dependencies needs a new version from the operator.

Worker launcher presets can be bound to Worker purposes. When a Manager conversation selects one for a delegation, its own reasoning uses the Manager configuration. Leave `PMC_CODEX_BIN` at its existing value. A native `--model` selection uses an entry on the default harness; use the preset ID to select a wrapper.

Register reusable model purposes in the existing model settings, or send `roles: [{"id":"copy-desk","preset_id":"review"}]` with the current revision to `pmc settings models update --input -`. Submitting `roles` replaces the custom list. Omitting it preserves the list when editing presets, guidance or the three built-in defaults. Use `--model-role ID` to request the bound preset. Read the accepted purpose and selected parameters from the Run’s `model_selection`; runtime usage requires separate evidence.

Choose a per-run preset under **执行选项** in Manager Chat or in the execution and schedule forms. An explicit selection wins over a compatible role default. Use `--model-reason` to preserve why you chose it. A lock requires a concrete preset or native model. A locked Manager selection applies to child dispatches and schedules created using its active execution context. An accepted Run retains its selection. A resumed session uses its pinned model and effort. Start a new session to change either. A schedule with an explicit model keeps that selection. A schedule without a concrete selection resolves the role default when each occurrence is admitted.

When switching a schedule from a native model to a preset, pass `--model= --model-effort= --model-preset PRESET_ID` together to `pmc schedule update`. When switching to a native model, pass `--model-preset=` with the native options. Use `--expected-revision` with the current schedule revision.

`pmc run get RUN_ID --json` reports the selected policy in `model_selection`. When an active Agent selected it through its execution context, `selected_by_run_id` identifies that Run. These fields record what PMC asked the runtime to use. The current adapters leave the provider-reported model unknown. Runtime setup failures appear in the Run status.

- **Codex CLI.** PMC forwards `--model` and, when set, the `model_reasoning_effort` override on a fresh or resumed turn. The native CLI and provider determine whether the requested model and effort are available. The model flags were checked with Codex CLI 0.172.
- **DSH Headless.** PMC checks the local composed headless profile before launching a selected model. For DSH 0.2.2-rc.5 it recognizes the DeepSeek API-key catalog and explicit `config.providers.<route>.models[].id` entries of the enabled pi-ai plugin. A model must identify a single route. PMC pins that provider and model in an attempt-local patch and verifies the composed selection again. Use a model-only preset for a pi-ai route. DeepSeek API-key selections retain the native default model and the built-in choices `deepseek-flash` and `deepseek-v4-pro` when the list is absent. Explicit DeepSeek effort supports `off`, `low`, `high`, and `max`; a provider with reasoning disabled accepts only `off`.

### Automatic execution permissions

PMC starts and resumes Codex executions with the native `--dangerously-bypass-approvals-and-sandbox` flag. It starts and resumes DSH Headless executions with `--permission-mode danger-full-access --approval-policy never`. Tool commands use the permissions of the OS account running the harness. The flags apply to each execution launched by PMC.

Set the server environment override for your runtime before upgrading an installation that relies on a tighter native policy.

- For Codex, set `PMC_CODEX_SANDBOX=inherit` on the server to use the native sandbox and approval configuration. Set it to `read-only`, `workspace-write`, or `danger-full-access` to select the sandbox while keeping native approval configuration. An invalid value blocks execution preparation.
- For DSH, set `PMC_DSH_PERMISSION_MODE=inherit` on the server to retain native configuration and resumed-session permissions. Set it to a native preset name to select that preset and its approval policy. With `PMC_DSH_PERMISSION_MODE` unset, a nonempty `DSH_PERMISSION_MODE` in the server environment also keeps DSH's native permission handling. Set `PMC_DSH_PERMISSION_MODE=inherit` to preserve a `DSH_PERMISSION_MODE` configured only within a DSH profile or project environment file.

Use a Codex CLI that accepts the combined flag on `exec` and `exec resume`, and a DSH Headless version that supports both permission flags on fresh and resumed sessions. A future Claude Code execution profile would use its native `--dangerously-skip-permissions` flag for the equivalent unattended default.

### Codex CLI 0.166.0 on macOS

For a worker using a native network allowlist, set `PMC_CODEX_SANDBOX=inherit` and use a private `CODEX_HOME/config.toml`. Launch the server from a clean environment with the variables that worker needs. The launcher forwards `CODEX_HOME` and supplies `PMC_SERVER` and `PMC_EXECUTION_CONTEXT` for each run. In the reported Mac setup, enabling `network_proxy` made the configured destination allowlist take effect.

```toml
[features]
network_proxy = true

[shell_environment_policy]
inherit = "all"
ignore_default_excludes = false
include_only = [
  "PATH", "HOME", "TMPDIR", "SHELL", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE",
  "PMC_SERVER", "PMC_EXECUTION_CONTEXT",
]
```

In `0.166.0`, `inherit = "none"` starts with an empty shell environment and `include_only` retains names already present. With `ignore_default_excludes = false`, Codex removes names matching `*KEY*`, `*SECRET*` and `*TOKEN*` before it applies `include_only`. The example activates those exclusions explicitly since this release defaults the setting to `true`. [Shell environment implementation](https://github.com/openai/codex/blob/rust-v0.166.0/codex-rs/protocol/src/shell_environment.rs#L104-L169) · [Configuration defaults](https://github.com/openai/codex/blob/rust-v0.166.0/codex-rs/config/src/shell_environment_policy.rs#L133-L137)

If this worker requires `PMC_API_TOKEN` and its managed policy permits it, use a separate clean launcher and private configuration, add the exact `PMC_API_TOKEN` name to `include_only`, and set `ignore_default_excludes = true` in that configuration. Supply the bearer through the launcher environment.

To verify that the shell receives the right variables, copy the shell policy into a scratch `CODEX_HOME/config.toml` and run this check from a scratch project directory. It supplies dummy values and prints only whether the checks passed.

```sh
pmc_codex=$(command -v codex)
env -i HOME="$PWD" PATH=/usr/bin:/bin TMPDIR="${TMPDIR:-/tmp}" \
  CODEX_HOME=/absolute/path/to/scratch-codex-home \
  PMC_SERVER=http://127.0.0.1:1 PMC_EXECUTION_CONTEXT=synthetic-context \
  "$pmc_codex" sandbox --permission-profile :read-only --include-managed-config -- \
  /bin/sh -c 'test -n "${PMC_SERVER:-}" && test -n "${PMC_EXECUTION_CONTEXT:-}" && printf "%s\n" "PMC server and execution context present"'
```

To check the authenticated variant, supply `PMC_API_TOKEN=synthetic-bearer` to `env` and add `test -n "${PMC_API_TOKEN:-}"` to the shell test.
