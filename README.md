# Skírnir

Skírnir is a runner for [Huginn](https://github.com/progamesigner/huginn). It claims Huginn's runs and carries each one out with an agent CLI (a *harness*: codex, claude, copilot, opencode or agy) on the machine that holds your subscription logins. Huginn keeps the conversations, the identities and the memory scopes; Skírnir only holds the logins and runs the harnesses.

Huginn never connects to Skírnir, so the machine needs no open port. Skírnir long-polls Huginn for attempts at its runs, renews each attempt's lease from the claim until its result is reported, and reports the result. When something goes wrong in between, it reports a failure at once, so the chat does not wait for the lease to lapse. [What happens to a run](docs/runs.md) says when that can still happen.

## Get started

You need:

- Linux, macOS or Windows, on amd64 or arm64. Skírnir is one static binary with nothing else to install.
- A harness on `PATH`, logged in to the account it will use.
- A runner entry in Huginn's `runners` config, and its token.

A run does whatever the harness's arguments allow, as the user Skírnir runs as. Before you serve runs that other people can start, read [what a run can reach](docs/security.md) and give Skírnir an account of its own.

### Install

Each [release](https://github.com/progamesigner/skirnir/releases/latest) carries a binary per platform, named like `skirnir_v1.2.3_linux_amd64`, with `SHA256SUMS` and a build provenance attestation for every binary. Download yours and `SHA256SUMS`, then check the download before running it:

```sh
sha256sum --check --ignore-missing SHA256SUMS
gh attestation verify skirnir_v1.2.3_linux_amd64 --repo progamesigner/skirnir
```

Rename the binary to `skirnir` (`skirnir.exe` on Windows) and put it on your `PATH`. On Linux and macOS, run `chmod +x skirnir` first. With Go 1.27.5 or newer you can build it instead: `go install github.com/progamesigner/skirnir/cmd/skirnir@latest`.

### Configure

Write `~/.config/skirnir/config.yaml`. This one serves a single executor with claude:

```yaml
huginn: https://huginn.example.com
executors:
  workstation/claude/main:
    harness: claude
    args:
    - --permission-mode
    - bypassPermissions
```

The executor name is the one Huginn's runs ask for. Skírnir does not read it; the entry decides which harness and account it stands for here. Nobody is there to approve a tool call during a run, so `args` has to say what the harness may do without asking. [`skirnir.example.yaml`](skirnir.example.yaml) has an entry for each harness.

Put the runner token in `SKIRNIR_TOKEN` and check the config:

```sh
export SKIRNIR_TOKEN=<the runner token>
skirnir check
```

It prints each executor with its harness, and where the workspaces go:

```text
workstation/claude/main: claude
workspaces: /home/alex/.local/state/skirnir/workspaces
```

`check` reads the config and the token. It does not start the harness or call Huginn.

### Serve

```sh
skirnir serve
```

Skírnir logs `msg=serving` and waits. Send a message to a Huginn agent that uses this executor. Skírnir logs the attempt when it claims it and again when Huginn has the result, and the answer appears in the chat:

```text
level=INFO msg=serving huginn=https://huginn.example.com executors=1 version=v1.2.3
level=INFO msg=running attempt=… run=… kind=prompt executor=workstation/claude/main
level=INFO msg=reported attempt=… status=succeeded
```

A line with `msg="claiming failed"` means Skírnir cannot reach Huginn or Huginn refused the token. Skírnir keeps trying, waiting longer each time, up to a minute.

## Everyday use

- Stop Skírnir with Ctrl+C, SIGTERM or SIGHUP. It claims nothing more, stops the harnesses that are running and reports their attempts as failed before it exits. A second signal ends it at once, without reporting them. [Stopping the harness](docs/runs.md#stopping-the-harness) says which of those runs Huginn offers again.
- To serve more accounts or harnesses, add entries under `executors` and restart. Use `skirnir -config FILE serve` to run from another config file.
- To see what a harness printed during an attempt, open `<state_dir>/attempts/<attempt id>.jsonl`. `state_dir` is `~/.local/state/skirnir` unless the config says otherwise.
- The files of a conversation's runs are under `workspaces`, one directory per conversation. Skírnir deletes a workspace that no run has used for 14 days.
- `skirnir version` prints the version. To upgrade, replace the binary and restart.

## Documentation

| I want to… | Start here |
| --- | --- |
| Set up executors, accounts and every config option | [Configuration](docs/configuration.md) |
| Know what happens to a run: its result, retries, steers, progress, files and workspace | [What happens to a run](docs/runs.md) |
| Decide which user Skírnir runs as, and what a run can and cannot reach | [What a run can reach](docs/security.md) |
| Change the code, run the checks or publish a release | [Development](docs/development.md) |
| Change the code with a coding agent | [AGENTS.md](AGENTS.md) |

## Development

With Go 1.27.5 or newer and [uv](https://docs.astral.sh/uv/) for `uvx`, from a checkout:

```sh
go test -race ./...
uvx pre-commit run --all-files
make build
```

The tests run the runner against a fake Huginn and a fake harness, so they need neither. `make build` writes `dist/skirnir`. [Development](docs/development.md) says where things are in the code and what CI checks.

## License

The source code and documentation for Skírnir are licensed under the [Apache License 2.0](LICENSE). Third-party licenses are included in the separate release license archive.

Copyright (c) 2026 Yang Sheng Han
