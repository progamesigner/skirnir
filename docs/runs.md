# What happens to a run

A *run* is one piece of work Huginn queues, such as answering a chat message. An *attempt* is one try at it by one executor. Skírnir claims an attempt, runs the harness for one or more *turns*, and reports one result. This page follows an attempt from the claim to the result.

## From claim to result

1. Skírnir asks Huginn for an attempt at any of its executors and waits up to `claim_wait` seconds for one. With the attempt comes a token that only this attempt uses.
2. From then until the result is reported, Skírnir renews the attempt's lease every `renew_every` seconds. Each renewal also tells it whether the run was cancelled and which [steers](#steers) are waiting.
3. It waits for the run's [workspace](#workspaces), fetches the run's [input files](#files) and starts the harness there.
4. While the harness works, Skírnir sends its [progress](#progress) to Huginn.
5. When the turns end, Skírnir uploads the files the run hands back and reports the result.

## What Skírnir promises, and what it cannot

A claimed attempt ends with a result. A harness that cannot start, a file that cannot be fetched and a crash inside Skírnir itself are all reported as a failure at once, so the chat does not wait for the lease to lapse.

A result needs Huginn to take it. Skírnir tries eight times over about two minutes. If Huginn answers 404 or 409, Skírnir stops reporting as soon as it reads the status, even on a fallback failure. If the connection breaks before Skírnir knows whether Huginn took the result, it retries the same result while it has tries left. Huginn can acknowledge a result it already took.

If Huginn rejects the contents of the result, Skírnir reports a plain failure with Huginn's reason instead. If Huginn keeps answering 500 to a result that carries an answer, Skírnir reports a plain failure that quotes the start of the answer, because a lapsed lease would have the finished run done again. When none of this gets through, or when Skírnir is killed or its machine goes down, nobody renews the lease, and Huginn deals with the attempt once the lease lapses.

Skírnir does not have a finished turn done twice. It asks Huginn to try again, with `retry_after: 0` or `rate_limited`, only when it knows no turn of the attempt has finished. In most of those cases no harness has started. A stop or a spent quota can also come in the middle of the first turn, and then the harness may already have acted: work that turn did, such as a push or a message, can happen again when the run is tried again.

| What happened | What Skírnir reports |
| --- | --- |
| An input file did not arrive, and Huginn may still send it | failed, `retry_after: 0` |
| Fetching the inputs took too long | failed, `retry_after: 0` |
| A harness's listing of its MCP servers timed out | failed, `retry_after: 0` |
| Skírnir was told to stop before any turn finished | failed, `retry_after: 0`, with the session if the harness opened one |
| Skírnir was told to stop after a turn finished | failed without `retry_after`, since doing the run again would repeat that turn |
| The account ran out of quota before any turn finished | failed, `reason: "rate_limited"`; see [Spent quota](#spent-quota) |
| The harness did not know the session to continue before any turn finished | failed, `reason: "session_lost"`; see [Lost session](#lost-session) |
| The harness answered and was then cut off | succeeded with that answer; see [Stopping the harness](#stopping-the-harness) |
| Anything else failed | failed, with the reason |

When Huginn says it no longer counts the attempt as running, Skírnir stops the harness and reports nothing, because Huginn would refuse the result.

## The payload

Skírnir reads four payload fields:

| Field | Meaning |
| --- | --- |
| `prompt` | The text to send. Required. |
| `instructions` | Put before the prompt when the run starts a new session. A resumed session already holds them. |
| `sessions` | Each executor's session from the conversation's earlier turns. The executor running the attempt continues its own, or opens one when it has none. |
| `session` | Read only when `sessions` is absent: a session to continue. |

An attempt for an executor the config does not name, one without a prompt, or one whose session id does not look like one a harness makes fails without starting a harness.

The harness runs in the run's workspace, in its own process group (a Job Object on Windows), and reads the prompt from stdin, so its length has no argument limit. agy instead holds an ACP conversation on stdin and stdout: Skírnir opens or loads the session, sends the prompt, rejects any permission request because nobody is there to approve it, and closes stdin once the turn ends.

## The result

A succeeded attempt reports `{"text": <the agent's last message>, "session": <session id>}`. A failed one reports why the harness says the turn failed, or else the last error it reported, or else the last line it printed before it opened a session (an error, if one was among them), or else its exit code. codex and claude fail too when they exit without saying that the turn finished, and opencode when it reported an error and wrote nothing. An error longer than 4000 characters keeps its end. A failed attempt also reports the output once the harness has opened a session, but Huginn keeps a session only from a run that succeeded, so the chat's next turn resumes the one before the failure.

### Lost session

When the harness says it does not know the session it was to continue, for example because its files were deleted, the failed result carries `reason: "session_lost"`, so Huginn can run the job again in a new session. Skírnir says so only when this ended the attempt's first turn, before the agent did anything. It sends no files with that result: what an earlier turn left in `outbox/` goes with the next attempt. A Huginn that does not know the reason gets the same failure without it.

opencode refuses no session: it would open an empty one under the unknown id and go on without the history. Skírnir therefore looks the session up with `opencode session export` before each turn that continues one, which costs one more short start of opencode. Only the answer "Session not found" counts; if the lookup fails in another way, the turn runs as usual.

### Spent quota

When the account has run out of quota, the failed result also carries `reason: "rate_limited"`, so Huginn rests the executor and offers the run to the next one. `retry_after` says how many seconds until the quota is back, when the harness tells: claude's `rate_limit_event` gives the reset time, and an error saying "try again in 2 hours" gives the wait. Skírnir counts an error as a spent quota when it mentions a rate limit, a usage limit, hitting your limit, a quota, an exhausted resource, HTTP 429 or too many requests.

A cancelled or timed-out turn never counts as a spent quota. Neither does a steer's turn after an earlier turn of the attempt finished: offered to the next executor, the run would do that earlier turn again. Skírnir keeps no quota of its own. It does not retry the attempt or stop claiming for the executor, and leaves both to Huginn.

## Steers

Someone in the conversation can steer a run while it works. Huginn hands each steer out with every lease renewal until the runner says it has used it. Skírnir lets the current turn finish, renews once more to catch steers sent since the last renewal, then runs one more turn in the same session with the waiting steers, oldest first, as its prompt. It repeats this until no steer is waiting, and the result is the last turn's.

Each steer is used once, by its id, and listed as `consumed` on the renewal after the turn that used it finished. A steer whose turn failed, or that arrives after a turn has failed, is not listed and is left for the run's next attempt.

## Progress

While the harness works, Skírnir sends what it prints to Huginn as run events, about once a second (`events_every`), and Huginn shows them to the conversation's readers:

- `progress` with `{"text"}`: a message the agent wrote along the way. agy streams its words instead, as `delta` with `{"text"}`.
- `tool` with `{"name", "phase"}`: a tool the agent called, as `started`, then `finished` or `failed`. opencode tells of a tool only once it is done.

Each attempt numbers its events from 1. Events Huginn has not taken are sent again, in order, until it takes them or the attempt ends. Once the turns end, the result waits at most 5 seconds for them. While Huginn does not answer, Skírnir holds the newest 2000 events and drops older ones. A line of output that Skírnir cannot read as progress does not end the turn.

## Files

A run's `inputs` are files from the conversation. Before the harness starts, Skírnir fetches each into `inputs/` in the workspace, under its own name made safe and distinct, and starts the prompt with a line that lists them. It tries each fetch three times, for ten minutes in all, and gives up at once when the attempt must stop. A run whose file still does not come fails with `retry_after: 0`, since nothing has run yet, unless Huginn refused the file or no longer has it.

A new session is also told to put files it hands back in `outbox/`. When the turns end, Skírnir uploads each file there to Huginn, which passes it to the conversation, and removes it. A file larger than 20 MiB, one Skírnir cannot read, one Huginn refuses outright, or one that fails three times moves to the same place under `undelivered/`, so a later turn does not send it again.

Uploads stop after two minutes in all, or 5 seconds before the attempt's deadline (sooner for an attempt shorter than 100 seconds) if that comes first, so that the result still arrives in time; what is left goes with the conversation's next turn. A run with a workspace of its own has no next turn, so its workspace stays until it is idle for `workspace_idle_days`. The answer ends by naming the files that did not go with it, the first ten by name.

## Workspaces

Each run carries a `workspace_key`, and each key gets a directory under `workspaces` (by default `<state_dir>/workspaces`). The runs of one conversation share a key, so a later turn finds the files an earlier one left and can resume a session that lives in that directory. A run that asked for an `isolated` session has a key of its own. Runs of one key take turns: a second waits until the first lets go, and its lease is renewed while it waits.

The workspace of an isolated run, or of a run with no conversation, whose key is `run:<id>`, is deleted once Huginn says the run has ended; it stays while the run may try again or when a file was not delivered. Any workspace no run has held for `workspace_idle_days` (14 by default) is deleted before the next attempt starts.

Skírnir notes each workspace it makes or uses in `.skirnir/` beside them, and deletes no directory there without a note. You can keep other directories under `workspaces`; Skírnir leaves them alone.

## Stopping the harness

Skírnir stops the harness when:

- Huginn cancels the run, or no longer recognises the attempt;
- Skírnir itself is told to stop;
- Huginn has taken no renewal for 75 seconds, so that the harness is gone before the 90-second lease lapses and another attempt may begin;
- the attempt has 25 seconds left before its deadline (a quarter of a shorter attempt's time), which leaves time to report before Huginn times the attempt out.

The harness gets SIGTERM and ten seconds to exit before it is killed. On Windows, which has no signal a console program takes to stop gently, Skírnir ends the harness's Job Object at once.

A harness may answer and then stay for background work, as claude does for a command it left running. If the deadline or a stop ends it then, or a later turn that this work woke it for fails, the run succeeds with that answer. When claude still had such work open, the answer ends with a sentence saying that it was cut off and why. A run that Huginn cancelled fails even if its harness had answered.

Once told to stop, Skírnir claims nothing more and starts no harness. It stops those running and reports them as failed with `retry_after: 0` and no reason, so Huginn offers a run that has attempts left to a runner again. A run one of whose turns already finished is failed for good instead, since doing it again would repeat that turn.

### What a turn leaves running

Stopping a harness stops its whole process group, also once the harness has exited by itself. What else ends with the turn depends on the platform.

On Linux, Skírnir also stops what left the group: each command the harness still runs, and what a finished command left behind with `&` or `nohup`. Skírnir knows these processes by `SKIRNIR_GROUP`, a variable they inherit.

- A program outlives the turn when it leads a session of its own and no longer descends from the harness, as a tmux server and anything started with `setsid --fork` do. What runs in that session stays with it.
- A daemon that forks once more after `setsid`, so that its session has no leader left, ends with the turn. Start it with `setsid --fork` in its foreground mode instead.
- A process without that variable, or one whose environment Skírnir may not read, outlives the turn.
- A harness also gets SIGTERM when Skírnir dies without stopping it.

On macOS, everything that left the group outlives the turn. On Windows, everything in the Job Object ends with it.
