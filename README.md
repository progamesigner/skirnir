# Skírnir

Skírnir claims Huginn's runs and carries them out with an agent CLI on this machine. Huginn keeps the conversations, the identities and the memory scopes; Skírnir only holds the subscription logins and runs the harnesses.

Huginn never connects to Skírnir. Skírnir long-polls Huginn for attempts at its runs, renews each attempt's lease from the claim until its result is reported, and reports the result. Whatever goes wrong in between, short of Huginn dropping the attempt, is reported as a failure, so a run never waits for a lapsed lease.

## Requirements

- Linux, macOS or Windows, on amd64 or arm64. Skírnir is one static binary with nothing else to install.
- The harness each executor names on `PATH`, logged in for every account an executor uses
- A runner entry in Huginn's `runners` config that lists the same executor names

## Install

Each [release](https://github.com/progamesigner/skirnir/releases) carries a binary per platform, `SHA256SUMS`, and a build provenance attestation for every binary. Check a download before running it:

```sh
sha256sum --check --ignore-missing SHA256SUMS
gh attestation verify skirnir_v1.2.3_linux_amd64 --repo progamesigner/skirnir
```

Or build it yourself with `go install github.com/progamesigner/skirnir/cmd/skirnir@latest`.

## Configuration

Copy `skirnir.example.yaml` to `~/.config/skirnir/config.yaml`, or pass `-config`. `token.value_from` names where the runner token is: `{env: NAME}` (by default `SKIRNIR_TOKEN`) or `{file: PATH}`. A key the config does not know is an error, never ignored.

```sh
skirnir check   # load the config and list the executors
skirnir serve   # claim attempts and run them until SIGINT, SIGTERM or SIGHUP
```

Executor names are opaque to Huginn. Each entry under `executors` decides what the name means here: the harness, its account (`home`) and extra arguments for the harness (`args`).

## Harnesses

| `harness` | Runs | `home` becomes | Continues a session with |
| --- | --- | --- | --- |
| `codex` | `codex exec --json` | `CODEX_HOME` | `resume <thread>` |
| `claude` | `claude -p --output-format stream-json` | `CLAUDE_CONFIG_DIR` | `--resume <session>`; claude finds a session only from the directory it began in, which the workspace keeps |
| `copilot` | `copilot --output-format json` | `COPILOT_HOME` | `--resume=<session>` |
| `opencode` | `opencode run --standalone --format json` | nothing: opencode keeps its login and config in the XDG directories, so `home` is refused | `--session <session>` |
| `agy` | `agy acp`, an [Agent Client Protocol](https://agentclientprotocol.com) agent | `--gemini-dir`, which holds agy's login and config (by default `~/.gemini`) | `session/load` |

## What a run becomes

Skírnir reads four payload fields:

| Field | Meaning |
| --- | --- |
| `prompt` | The text to send. Required. |
| `instructions` | Put before the prompt when the run starts a new session. A resumed session already holds them. |
| `sessions` | Each executor's session from the conversation's earlier turns. The executor running the attempt continues its own, or opens one when it has none. |
| `session` | Read only when `sessions` is absent: a session to continue. |

The harness runs in the run's workspace, in its own process group (a Job Object on Windows), and reads the prompt from stdin, so its length has no argument limit. agy instead holds an ACP conversation on stdin and stdout: Skírnir opens or loads the session, sends the prompt, rejects any permission request because nobody is there to approve it, and closes stdin once the turn ends.

A succeeded attempt reports `{"text": <the agent's last message>, "session": <session id>}`. A failed one reports why the harness says the turn failed, or else the last error it reported, or else its exit code. It also reports the output once the harness has opened a session, but Huginn keeps a session only from a run that succeeded, so the chat's next turn resumes the one before the failure.

When the account has run out of quota, the failed result also carries `reason: "rate_limited"`, so Huginn rests the executor and offers the run to the next one. `retry_after` says how many seconds until the quota is back, when the harness tells: claude's `rate_limit_event` gives the reset time, and an error saying "try again in 2 hours" gives the wait. Skírnir counts an error as a spent quota when it mentions a rate limit, a usage limit, a quota, HTTP 429 or too many requests. A cancelled or timed-out turn never does, and neither does a steer's turn after an earlier turn of the attempt finished: offered to the next executor, the run would do that earlier turn again. Skírnir keeps no quota of its own: it does not retry the attempt or stop claiming for the executor, and leaves both to Huginn.

## Steers

Someone in the conversation can steer a run while it works. Huginn hands each steer out with every lease renewal until the runner says it has used it. Skírnir lets the current turn finish, renews once more to catch steers sent since the last renewal, then runs one more turn in the same session with the waiting steers, oldest first, as its prompt. It repeats this until no steer is waiting, and the result is the last turn's. Each steer is used once, by its id, and listed as `consumed` on the renewal after the turn that used it finished. A steer whose turn failed, or that arrives after a turn has failed, is not listed and is left for the run's next attempt.

## Progress

While the harness works, Skírnir sends what it prints to Huginn as run events, about once a second (`events_every`), and Huginn shows them to the conversation's readers:

- `progress` with `{"text"}`: a message the agent wrote along the way. agy streams its words instead, as `delta` with `{"text"}`.
- `tool` with `{"name", "phase"}`: a tool the agent called, as `started`, then `finished` or `failed`. opencode tells of a tool only once it is done.

Each attempt numbers its events from 1. Events Huginn has not taken are sent again, in order, until it takes them or the attempt ends.

## Files

A run's `inputs` are files from the conversation. Before the harness starts, Skírnir fetches each into `inputs/` in the workspace, under its own name made safe and distinct, and starts the prompt with a line that lists them. It tries each fetch three times, for ten minutes in all, and gives up at once when the attempt must stop. A run whose file still does not come fails with `retry_after: 0`, since nothing has run yet, unless Huginn refused the file or no longer has it.

A new session is also told to put files it hands back in `outbox/`. When the turns end, Skírnir uploads each file there to Huginn, which passes it to the conversation, and removes it. A file larger than 20 MiB, one Skírnir cannot read, one Huginn refuses outright, or one that fails three times moves to the same place under `undelivered/`, so a later turn does not send it again. Uploads stop 5 seconds before the attempt's deadline, so that the result still arrives in time; what is left goes with the conversation's next turn. The answer ends by naming the files that did not go with it.

## Workspaces

Each run carries a `workspace_key`, and each key gets a directory under `workspaces` (by default `<state_dir>/workspaces`). The runs of one conversation share a key, so a later turn finds the files an earlier one left and can resume a session that lives in that directory. A run that asked for an `isolated` session has a key of its own. Runs of one key take turns: a second waits until the first lets go.

The workspace of an isolated run, or of a run with no conversation, whose key is `run:<id>`, is deleted once Huginn says the run has ended; it stays while the run may try again. Any workspace no run has held for `workspace_idle_days` (14 by default) is deleted before the next attempt starts. Skírnir notes each workspace it makes in `.skirnir/` beside them and deletes no other directory there. One made before it kept notes is noted, and so deleted when idle, once a run uses it again.

Skírnir stops the harness when Huginn cancels the run, when Huginn no longer recognises the attempt, when Skírnir itself is told to stop, or 25 seconds before the attempt's deadline (a quarter of a shorter attempt's time), which leaves time to report before Huginn times the attempt out. Stopping a harness stops its whole process group, also once the harness has exited. On Linux it also stops what left the group: each command the harness still runs, and what a finished command left behind with `&` or `nohup`. Skírnir knows these processes by `SKIRNIR_GROUP`, a variable they inherit. A program outlives the turn on Linux when it leads a session of its own and no longer descends from the harness, as a tmux server, a terminal started with `hc run` and anything started with `setsid --fork` do; what runs in that session stays with it. A daemon that forks once more after `setsid`, so that its session has no leader left, ends with the turn; start it with `setsid --fork` in its foreground mode instead. So does a process without that variable, or one whose environment Skírnir may not read. On macOS everything that left the group outlives the turn. A harness on Linux also gets SIGTERM when Skírnir dies without stopping it. On Windows, which has no signal a console program takes to stop gently, Skírnir ends the harness's Job Object at once. Once told to stop, Skírnir claims nothing more and starts no harness; it stops those running and reports them as failed with `retry_after: 0` and no reason, so Huginn offers a run that has attempts left to a runner again. A run one of whose turns already finished is failed for good instead, since doing it again would repeat that turn. A harness may answer and then stay for background work, as claude does for a command it left running: if the deadline or a stop ends it then, or a later turn that this work woke it for fails, the run succeeds with that answer. When claude still had such work open, the answer ends with a sentence saying that it was cut off and why. Each attempt's output is kept in `<state_dir>/attempts/<attempt id>.jsonl`.

## What a run can reach

A run sees Huginn's worker MCP and nothing else. The MCP server named by `mcp_server` points at it, authenticated with the attempt's token. It offers Huginn's own tools, such as `reply_segment` and `react`, and the MCP tools of the Huginn agent behind the run, with that agent's memory scope enforced by Huginn. Without the rest of this section, a run could reach a memory server in the account's own config and skip that scope.

A harness gets only part of the runner's environment: `PATH`, `HOME`, the locale, `TERM`, `TMPDIR`, `TZ`, the user's name and shell, `XDG_*`, certificate bundles and proxies, plus the variables `pass_env` names, such as `GH_TOKEN`. The runner token is never among them. That does not keep the token from a run that shares the runner's user: such a run can read `/proc/<runner>/environ`, a token file the runner can read, or the files s6 keeps the container's environment in. Only a harness under another user, with the token in a file that user cannot read, keeps it out of reach:

- Linux: start Skírnir as root with `run_as: <user>` and the token in a file only root reads (mode 0400). Each harness runs as that user, with that user's `HOME`, `USER` and `LOGNAME` and none of the runner's `XDG_*`, in a workspace that user owns. In a container, also set `allowPrivilegeEscalation: false`, so no run can become root again. Keep the config, the state directory and the token where only root can write, since the config decides what root starts. `~` in an executor's `home` means that user's home; in `state_dir` and `workspaces` it means root's, which that user cannot enter, so give those absolute paths. `skirnir check` fails when that user cannot reach the workspaces.
- macOS and Windows: run Skírnir under a dedicated account, not your own, so a run cannot reach your files or logins. Give that account the harness logins it needs.

```yaml
# Linux, started as root
token: {value_from: {file: /etc/skirnir/token}}
run_as: skirnir
state_dir: /var/lib/skirnir
workspaces: /var/lib/skirnir/workspaces
```

Runs are kept from the runner, not from each other: every harness runs as the same user, so with `concurrency` above 1 one run can read another's attempt token in `/proc` and enter its workspace. Keep `concurrency: 1` where runs must not reach each other.

Skírnir opens every file in a workspace through a root bound to that workspace, so a link the run leaves in `inputs/` or `outbox/` cannot lead Skírnir to a file outside it. It uploads only regular files and, under `run_as`, only that user's. An input always lands in a new file, so a link left in its place is replaced, never written through. Input names lose the characters any of Linux, macOS or Windows refuses.

The attempt token never appears on the command line:

- codex: two `-c` overrides name `HUGINN_JOB_TOKEN` as the bearer token's variable.
- claude: `--mcp-config` with an `Authorization: Bearer ${HUGINN_JOB_TOKEN}` header, which claude expands.
- copilot: `--additional-mcp-config` with the same header, which copilot expands.
- opencode: `OPENCODE_CONFIG_CONTENT` with the token written into the header. opencode blanks `{env:...}` references whose names contain `TOKEN`, `SECRET` or `KEY`, so the token goes inline; that variable is as private as `HUGINN_JOB_TOKEN`.
- agy: the session's `mcpServers` in ACP's `session/new` or `session/load`, with the token in the header. It travels on stdin, so the attempt's log, which keeps only what agy prints, does not hold it.

The account's own MCP servers stay off. Before each attempt, Skírnir asks the harness which servers the account and the working directory define, and turns each one off for the run:

- codex: `codex mcp list --json`, then `-c mcp_servers.<name>.enabled=false`. A server whose name is not a bare TOML key cannot be turned off this way, so its runs fail until it is renamed or kept.
- copilot: `copilot mcp list --json`, built-in servers such as `github-mcp-server` included, then `--disable-mcp-server <name>`.
- opencode: `opencode debug config --standalone`, then `{"disabled": true}` for each server in `OPENCODE_CONFIG_CONTENT`.

Each of these commands gets 30 seconds. One that takes longer, as a harness's first start after a restart can, fails the attempt with `retry_after: 0` and no reason: the harness has not run, so Huginn offers a run that has attempts left to a runner again.

`keep_mcp_servers` names servers a run may still use, such as a documentation server.

Some tools come with the login rather than any config: claude.ai's connectors for claude, and ChatGPT's apps and plugins for codex. They reach the account owner's mail, files and other services without Huginn's bindings or approvals, so Skírnir turns them off, with `ENABLE_CLAUDEAI_MCP_SERVERS=false` for claude and `--disable apps --disable plugins` for codex. An executor with `account_connectors: true` keeps them; the other harnesses have none and refuse the setting.

agy offers no way to turn a server off for one session: every session loads the servers in `config/mcp_config.json` under its `home` (by default `~/.gemini`) and in the working directory's `.agents/mcp_config.json`. Skírnir reads both files first and fails the run while either enables a server that `keep_mcp_servers` does not name. Turn such servers off with `agy mcp disable <name>`, or give agy runs a `home` of their own whose config holds none, and sign it in once with `agy acp --gemini-dir <home> --login`.

claude needs no list: `--strict-mcp-config` skips every server in the account's and the project's config files. To give a claude run another server, add `"--mcp-config", "<file>"` to `args`. The account's hooks and settings still load; narrow them with `--setting-sources` in `args` if a run must not see them.

## Code

`internal/runner` claims, renews and reports; it knows nothing about any harness. Beside `runner.go`, `workspaces.go` gives each key its directory, `files.go` moves a run's files in and out, `stream.go` sends its events and `steers.go` keeps track of its steers. Each harness in `internal/harness` has three duties: `Launch` builds the command and its environment, `Converse` hands the turn over once it runs (agy, which `Listens`, also reads what it prints), and `Line` folds each printed line into the outcome as it arrives, so a turn's output is never held whole in memory. `internal/huginn` speaks Huginn's attempts API, `internal/config` reads the YAML config, and `internal/proc` starts and stops a harness with all it started, on each platform.

## Development

`checks.yaml` runs these: every pre-commit hook in one step, and the tests on Linux, macOS and Windows. `.pre-commit-config.yaml` pins yamlfmt and golangci-lint, the latter through `go run`, and `.golangci.yaml` says which linters run.

```sh
go test -race ./...
uvx pre-commit run --all-files
uvx pre-commit install
```

`uvx pre-commit install` runs the same hooks before each commit.

The tests run the runner against a fake Huginn and a fake harness, `internal/runner/testdata/fake`, built once under each harness's name, so they need neither.

## Releases

The root `VERSION` file is the product version used by `make build` and CI binary stamps. Update it before pushing a matching `vMAJOR.MINOR.PATCH` tag, or `vMAJOR.MINOR.PATCH-PRERELEASE` such as `v1.2.0-rc.1`. `release.yaml` checks the tag format and exact version match, and requires successful `main` push checks for the same commit. It then builds the binaries, attests them and creates the release with them attached. A prerelease tag makes a GitHub prerelease, which never becomes the latest release. Nobody sees a release before its binaries are attached.

## License

The source code and documentation for Skírnir are licensed under the [Apache License 2.0](LICENSE). Third-party materials retain their own licenses.

Copyright (c) 2026 Yang Sheng Han
