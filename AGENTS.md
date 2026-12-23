# Working on Skírnir

Skírnir runs on a machine that holds agent subscriptions. It claims runs from Huginn, carries each out with an agent CLI (a harness), and reports the answer to a person waiting in a chat. Read README.md for what it promises, then docs/runs.md for what happens between a claim and its result.

## What good work looks like here

- A claimed attempt ends with a result that Huginn takes. A silent attempt holds its chat until the lease lapses, and the run may then be done again. For each step between claim and report, work out what happens when it fails, hangs or panics, or Huginn is down.
- Doing a run twice is worse than failing it, because a run pushes code and sends messages. Skírnir asks Huginn to try again (`retry_after: 0`, or `rate_limited`) only when it knows no turn has finished. An interrupted first turn can still repeat what it did, so do not widen that. When you cannot tell, fail plainly. An answer the harness already gave is kept, whatever went wrong after it.
- Huginn refuses a late result, so anything slow after the turn, such as an upload, needs a limit that leaves time to report.
- Not every run is started by the machine's owner. A run is given Huginn's worker MCP, and neither the account's own tools nor the runner token. For a new flag, variable or harness, check what it lets a run reach. The run writes its workspace, so treat every file there as hostile, links included.
- What a turn started ends with it, and Skírnir deletes only workspaces it made.
- Harnesses change their flags and output between versions. Check against the real CLI, and let a line Skírnir cannot read pass.

## How to know a change is right

- `go test -race ./...` and `uvx pre-commit run --all-files` pass. CI tests on Linux, macOS and Windows, so think of all three when you touch processes or paths.
- For a bug, first write a test that fails because of it. The tests run the real runner against a fake Huginn and a fake harness; docs/development.md says how to extend the fake.
- Each test's name is a sentence stating one promise. Changing one changes what Skírnir promises, so update docs/runs.md or docs/security.md with it.
- To try a change by hand, start a separate Skírnir with its own config and a temporary `state_dir`. One already running may be in the middle of someone's run.

## Writing the documentation

- When a user or operator would see a difference, update the page in docs/ in the same change. README.md lists the pages by task.
- Say what Skírnir cannot guarantee as plainly as what it can.
- A person in a chat reads the reason Skírnir reports for a failure, so say what went wrong and what would fix it.
- Examples use invented names, addresses and tokens.
