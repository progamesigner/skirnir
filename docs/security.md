# What a run can reach

A run is started by a message in a chat, and the person who wrote it may not be you. This page says what Skírnir lets such a run reach on the machine, what it keeps away, and what you have to set up yourself.

A run sees Huginn's worker MCP and nothing else of Huginn. The MCP server named by `mcp_server` points at it, authenticated with the attempt's token. It offers Huginn's own tools, such as `reply_segment` and `react`, and the MCP tools of the Huginn agent behind the run, with that agent's memory scope enforced by Huginn. Without the rest of this page, a run could reach a memory server in the account's own config and skip that scope.

What the harness may do on the machine itself, such as run commands or edit files without asking, is decided by the `args` you give it.

## Environment

A harness gets only part of the runner's environment:

- `PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `TERM`, `TMPDIR` and `TZ`;
- the locale: `LANG`, `LANGUAGE` and `LC_*`;
- `XDG_*`;
- certificate bundles and proxies: `SSL_CERT_DIR`, `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, and `ALL_PROXY`, `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` in either case;
- on Windows, the variables programs need to find the system, the profile and temporary files, such as `SYSTEMROOT`, `USERPROFILE`, `APPDATA` and `TEMP`;
- the variables `pass_env` names, such as `GH_TOKEN`.

Skírnir adds `HUGINN_JOB_TOKEN`, the attempt's token, and the variable that points the harness at its account. The runner token is never among them.

## Keeping runs from the runner

The environment does not keep the runner token from a run that shares the runner's user. Such a run can read `/proc/<runner>/environ`, a token file the runner can read, or the files that s6 keeps a container's environment in. Only a harness under another user, with the token in a file that user cannot read, keeps it out of reach:

- Linux: start Skírnir as root with `run_as: <user>` and the token in a file only root reads (mode 0400). Each harness runs as that user, with that user's `HOME`, `USER` and `LOGNAME` and none of the runner's `XDG_*`, in a workspace that user owns. In a container, also set `allowPrivilegeEscalation: false`, so no run can become root again. Keep the config, the state directory and the token where only root can write, since the config decides what root starts. `~` in an executor's `home` means that user's home; in `state_dir` and `workspaces` it means root's, which that user cannot enter, so give those absolute paths. `skirnir check` fails when that user cannot reach the workspaces.
- macOS and Windows: run Skírnir under a dedicated account, not your own, so a run cannot reach your files or logins. Give that account the harness logins it needs.

```yaml
# Linux, started as root
token: {value_from: {file: /etc/skirnir/token}}
run_as: skirnir
state_dir: /var/lib/skirnir
workspaces: /var/lib/skirnir/workspaces
```

Runs are kept from the runner, not from each other. Every harness runs as the same user, so with `concurrency` above 1 one run can read another's attempt token in `/proc` and enter its workspace. Keep `concurrency: 1` where runs must not reach each other.

## Files in a workspace

Skírnir opens every file in a workspace through a root bound to that workspace, so a link the run leaves in `inputs/` or `outbox/` cannot lead Skírnir to a file outside it. It uploads only regular files and, under `run_as`, only that user's. An input always lands in a new file, so a link left in its place is replaced, never written through. Input names lose the characters any of Linux, macOS or Windows refuses.

## The attempt token

The attempt token never appears on the command line:

- codex: two `-c` overrides name `HUGINN_JOB_TOKEN` as the bearer token's variable.
- claude: `--mcp-config` with an `Authorization: Bearer ${HUGINN_JOB_TOKEN}` header, which claude expands.
- copilot: `--additional-mcp-config` with the same header, which copilot expands.
- opencode: `OPENCODE_CONFIG_CONTENT` with the token written into the header. opencode blanks `{env:...}` references whose names contain `TOKEN`, `SECRET` or `KEY`, so the token goes inline; that variable is as private as `HUGINN_JOB_TOKEN`.
- agy: the session's `mcpServers` in ACP's `session/new` or `session/load`, with the token in the header. It travels on stdin, so the attempt's log, which keeps only what agy prints, does not hold it.

## The account's own MCP servers

The account's own MCP servers stay off. Before each attempt, Skírnir asks the harness which servers the account and the working directory define, and turns each one off for the run:

- codex: `codex mcp list --json`, then `-c mcp_servers.<name>.enabled=false`. A server whose name is not a bare TOML key cannot be turned off this way, so its runs fail until it is renamed or kept.
- copilot: `copilot mcp list --json`, built-in servers such as `github-mcp-server` included, then `--disable-mcp-server <name>`.
- opencode: `opencode debug config --standalone`, then `{"disabled": true}` for each server in `OPENCODE_CONFIG_CONTENT`.

Each of these commands gets 30 seconds. One that takes longer, as a harness's first start after a restart can, fails the attempt with `retry_after: 0` and no reason: the harness has not run, so Huginn offers a run that has attempts left to a runner again.

`keep_mcp_servers` names servers a run may still use, such as a documentation server.

agy offers no way to turn a server off for one session: every session loads the servers in `config/mcp_config.json` under its `home` (by default `~/.gemini`) and in the working directory's `.agents/mcp_config.json`. Skírnir reads both files first and fails the run while either enables a server that `keep_mcp_servers` does not name. Turn such servers off with `agy mcp disable <name>`, or give agy runs a `home` of their own whose config holds none, and sign it in once with `agy acp --gemini-dir <home> --login`.

claude needs no list: `--strict-mcp-config` skips every server in the account's and the project's config files. To give a claude run another server, add `"--mcp-config", "<file>"` to `args`. The account's hooks and settings still load; narrow them with `--setting-sources` in `args` if a run must not see them.

## Tools that come with the login

Some tools come with the login and not from any config: claude.ai's connectors for claude, and ChatGPT's apps and plugins for codex. They reach the account owner's mail, files and other services without Huginn's bindings or approvals, so Skírnir turns them off, with `ENABLE_CLAUDEAI_MCP_SERVERS=false` for claude and `--disable apps --disable plugins` for codex. An executor with `account_connectors: true` keeps them; the other harnesses have none and refuse the setting.
