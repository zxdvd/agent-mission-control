# Runtime interface checks

These probes establish what a server adapter can observe at a process boundary. They used local binaries, private test directories, and loopback model-protocol fixtures. No model account or external repository was involved.

| Program | Exercise | Observed result |
| --- | --- | --- |
| Herdr Core 0.1.22 (Linux) | Start a shell with a run label. Attach and detach, send it input, then let it exit with status 7. | The launch returns an address. Detach keeps the process live. Label lookup with `ls --all` still finds the terminal after exit. `get` reports state `finished`, reason `exited`, exit code 7. |
| Herdr Core 0.1.22 | Start and kill a separate sleeping process. | State `finished`, reason `killed`, signal 1, and a null exit code. |
| Codex CLI 0.172.0-alpha.2 | Start two separate HC terminals. In the second, resume the UUID emitted by the first. | Both JSONL streams contain `thread.started` with the same `thread_id` and end with `turn.completed`. Both processes exit 0. |
| DSH 0.2.2-rc.5 (headless) | Start one process, extract its native Session ID and resume it in a second process. | Both invocations report the same `sessionId` and a final event with `reason.kind=completed`. |
| DSH 0.2.2-rc.5 (SDK) | Send two prompts to one Session on the same stdio host, shut it down, start a new host and resume for a third prompt. | JSON-RPC initialize succeeded with provider `deepseek-official`. Each prompt returned a distinct message ID, each wait returned successfully and the replacement process accepted `session/resume` for the original ID. |

## Reproducing the HC process check

Use an isolated HC session and scratch directories. In an interactive terminal, detach from the fixture with Ctrl+Backslash before sending input.

```sh
probe=$(mktemp -d)
export HC_SESSION=pmc-probe
export XDG_CONFIG_HOME="$probe/config" XDG_STATE_HOME="$probe/state" XDG_RUNTIME_DIR="$probe/run"
mkdir -m 700 "$XDG_CONFIG_HOME" "$XDG_STATE_HOME" "$XDG_RUNTIME_DIR"
hc run --bg --json --no-parent --name fixture --label pmc.run_id=probe -- sh -c 'echo ready; read line; exit 7'
hc attach fixture
hc send fixture hello
hc ls --all --json --label pmc.run_id=probe
hc get --json fixture
hc server stop
```

## Harness commands checked

The ID in the second invocation comes from the first invocation's JSONL. Use a configured provider to reproduce a turn. A live provider may incur usage charges.

```sh
codex exec --sandbox read-only --json 'Reply ready' > first-codex.jsonl
thread=$(jq -er 'select(.type=="thread.started") | .thread_id' first-codex.jsonl)
codex exec --sandbox read-only resume --json "$thread" 'Reply ready again'

dsh --profile headless --json 'Reply ready' > first-dsh.jsonl
session=$(jq -er 'select(.type=="session") | .sessionId' first-dsh.jsonl)
dsh --profile headless --json --session-id "$session" 'Reply ready again'
```

An HC terminal address identifies a process. Each harness supplies its own native conversation identifier. A process exit is separate from a PMC checkpoint and from completion of a business responsibility. DSH background-job survival across SDK turns and paid model behavior require separate validation.

## PMC dispatch and checkpoint

A real HC terminal launched the Codex CLI with a private Codex home and a loopback Responses API fixture. The fixture returned a shell tool call. The real Codex shell ran the built PMC CLI to fetch its assigned inputs and submit a checkpoint to the running server. With access to the PMC endpoint, the saved run ended in `finished`, with the tool's checkpoint summary and the observed session ID.

With clean PMC launch settings, Codex CLI 0.172.0-alpha.2 received `--dangerously-bypass-approvals-and-sandbox` and DSH Headless 0.2.2-rc.5 received `--permission-mode danger-full-access --approval-policy never`. Native session records confirmed `danger-full-access` and `never` on fresh and resumed turns. All four runs used a native shell tool to write a marker outside the scratch workspace and its temporary directory, fetch `pmc context`, and submit a checkpoint. Both resumed runs kept their original native session ID. The probes used private homes and loopback Responses and Messages fixtures in an isolated network namespace.

With an explicitly network-restricted Codex sandbox, a Worker whose `pmc context` or `pmc checkpoint` call hits a known connection failure records the failed command, PMC endpoint and transport error on the Run for review. The Worker needs a current `pmc` executable alongside an updated `pmc-server` for this diagnosis. Runs without a checkpoint or evidence of a connection failure still receive the usual checkpoint reminder after a successful harness turn.
