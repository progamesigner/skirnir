# Configuration

Skírnir reads one YAML file, by default `~/.config/skirnir/config.yaml`. Pass `-config FILE` before the command to use another:

```sh
skirnir -config /etc/skirnir/config.yaml check   # load the config and list the executors
skirnir -config /etc/skirnir/config.yaml serve   # claim attempts and run them until stopped
```

A key the config does not know is an error, never ignored. `skirnir check` reports the first mistake it finds and exits with status 1. It reads the config and the token, and with `run_as` it also checks that the user can reach the workspaces. It does not start a harness or call Huginn.

In every path, `~` is the home directory of the user Skírnir runs as and `$NAME` is an environment variable, which must be set. [`skirnir.example.yaml`](../skirnir.example.yaml) is a complete config to copy from.

## Options

| Key | Default | Meaning |
| --- | --- | --- |
| `huginn` | required | Where Huginn answers, as an `http` or `https` URL. The attempts API and the worker MCP server sit under it. |
| `token.value_from` | `{env: SKIRNIR_TOKEN}` | Where the runner token is: exactly one of `{env: NAME}` or `{file: PATH}`. This is the token of the runner's entry in Huginn's `runners` config. Space around it is dropped. |
| `executors` | required | One entry per executor name; at least one. See [Executors](#executors). |
| `state_dir` | `~/.local/state/skirnir` | Where Skírnir keeps each attempt's output, in `attempts/<attempt id>.jsonl`. Skírnir does not delete these files. |
| `workspaces` | `<state_dir>/workspaces` | Where each workspace key gets its directory. See [Workspaces](runs.md#workspaces). |
| `workspace_idle_days` | `14` | A workspace no run has held for this long is deleted. Above 0; fractions are allowed. |
| `concurrency` | `1` | How many attempts run at once, 1 to 16. Each holds one harness process. Runs can reach each other when it is above 1; see [what a run can reach](security.md#keeping-runs-from-the-runner). |
| `pass_env` | none | Names of environment variables the harnesses get beyond the [basic ones](security.md#environment), such as `GH_TOKEN`. |
| `run_as` | none | Linux only, with Skírnir started as root: the user the harnesses run as. See [what a run can reach](security.md#keeping-runs-from-the-runner). |
| `claim_wait` | `30` | How many seconds one claim request waits at Huginn for a run, 1 to 30. |
| `renew_every` | `30` | How many seconds pass between lease renewals, above 0 and at most 30. Huginn's lease lasts 90 seconds, and it has to outlive a renewal that fails. |
| `events_every` | `1` | How many seconds pass between batches of [progress events](runs.md#progress). Above 0. |

When the token comes from a variable, `skirnir serve` removes that variable from its own environment once it has read it.

## Check for cancellation every five seconds

For a local runner that should notice cancellations sooner, set this key at the top level of the YAML file that `serve` reads:

```yaml
renew_every: 5
```

If the service passes `-config FILE`, only that file applies. Otherwise use `~/.config/skirnir/config.yaml` for the account running Skírnir. Check the same file with `skirnir -config FILE check` and restart the runner when it is idle. Runners that omit the key still renew every 30 seconds.

Each active attempt now sends about 12 periodic renewals a minute instead of two. Skírnir learns of a cancellation on the next successful renewal. A slow or failed request can delay that, and [stopping the harness](runs.md#stopping-the-harness) takes additional time.

## Executors

Huginn asks for a run by executor name and treats the name as opaque. Each entry under `executors` decides what the name means on this machine: the harness, its account and its arguments. Skírnir claims attempts for exactly the names in its config.

```yaml
executors:
  workstation/codex/main:
    harness: codex
    home: ~/.codex
    args:
    - --dangerously-bypass-approvals-and-sandbox
    keep_mcp_servers:
    - docs
```

| Key | Default | Meaning |
| --- | --- | --- |
| `harness` | required | `codex`, `claude`, `copilot`, `opencode` or `agy`. |
| `command` | the harness's name | The program to start: a name on `PATH` or a path. |
| `home` | the harness's own default | The directory that holds the account's login and config. The [table below](#harnesses) says how each harness receives it. With `run_as`, `~` here is that user's home. |
| `args` | none | Extra arguments for the harness, passed as given. This is where you choose a model and say what the harness may do without asking, since nobody is there to approve a tool call. |
| `mcp_server` | `huginn` | The name the run sees for Huginn's worker MCP server. Letters, digits, `_` and `-` only. |
| `keep_mcp_servers` | none | The account's own MCP servers a run may still use; all others are [turned off](security.md#the-accounts-own-mcp-servers). Keep none that holds memory or credentials. A claude executor refuses this key, because claude loads none of the account's servers. |
| `account_connectors` | `false` | Keeps the tools that come with the login: claude.ai's connectors and ChatGPT's apps and plugins. Only codex and claude executors take it. See [tools that come with the login](security.md#tools-that-come-with-the-login). |

To serve two accounts of one harness, write two entries with different `home` directories and log each in once.

## Harnesses

| `harness` | Runs | `home` becomes | Continues a session with |
| --- | --- | --- | --- |
| `codex` | `codex exec --json` | `CODEX_HOME` | `resume <thread>` |
| `claude` | `claude -p --output-format stream-json` | `CLAUDE_CONFIG_DIR` | `--resume <session>`; claude finds a session only from the directory it began in, which the workspace keeps |
| `copilot` | `copilot --output-format json` | `COPILOT_HOME` | `--resume=<session>` |
| `opencode` | `opencode run --standalone --format json` | nothing: opencode keeps its login and config in the XDG directories, so `home` is refused | `--session <session>` |
| `agy` | `agy acp`, an [Agent Client Protocol](https://agentclientprotocol.com) agent | `--gemini-dir`, which holds agy's login and config (by default `~/.gemini`) | `session/load` |

Skírnir adds the arguments that connect the run to Huginn and turn the account's own tools off; [what a run can reach](security.md) lists them. Your `args` come after those and before the session to resume.

An agy executor's runs fail while its config enables an MCP server that `keep_mcp_servers` does not name, because agy cannot turn a server off for one session. [The account's own MCP servers](security.md#the-accounts-own-mcp-servers) says how to give agy a `home` of its own.
