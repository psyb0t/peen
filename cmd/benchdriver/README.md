# benchdriver

`benchdriver` runs a scripted scenario against Peen inside a benchmark task container. It starts `peen run` as a child process, opens sessions through the control API, and executes steps that send messages, answer questions, post events, stop turns, kill the worker or the controller, restart the controller, and run commands. At the end it writes each session's stored feed for the graders. It is a test tool for the harness suite. It is not part of the `peen` binary, not shipped in the production image, and not a general client for Peen.

## Where it sits

The package is `main` at `github.com/psyb0t/peen/cmd/benchdriver`. Nothing imports it. [`scripts/make/bench.sh`](../../scripts/make/bench.sh) builds it as the static `driver` binary next to `peen` and `relay` (`make bench-build`), and the benchmark adapter in `bench/` copies it into the task container when a task ships `environment/scenario/scenario.json`. [Benchmarks](../../docs/benchmarks.md) documents the scenario format for task authors.

It depends on these Peen packages:

| Package | Used for |
| --- | --- |
| `internal/pkg/control/client` | The control client: `Reachable`, `OpenSession`, `GetSession`, `CancelSession`, `RunTurn`, `Attach`, and `ListSessionFeed`. |
| `internal/pkg/control` | `DialableAddress`, to turn the listen address into a base URL for the driver's own HTTP requests. |
| `internal/pkg/http/api` | Request and page types: `OpenSessionRequest`, `FeedFrame`, `ModelRunPage`, and `ModelCallPage`. |
| `internal/pkg/http/wsapi` | `MessageSendData`, the body of a sent message. |

## How it works

### One run

1. `main` parses `-scenario`, `-out` (default `/peen`), and `-peen` (default `/usr/local/bin/peen`), and exits with status 1 when `run` fails.
2. `loadScenario` decodes the file and refuses unknown fields. A scenario with no sessions gets one named `main` at `/app`. `validateSteps` checks every step, nested ones included, and fills an empty `session` with `main`.
3. `run` creates the output directory and opens the driver log, `driver.jsonl`, in append mode.
4. `newRunner` builds the control client from `PEEN_HTTP_LISTEN_ADDRESS` and `PEEN_API_TOKEN`, seeds the random source from the scenario's `seed` or from the clock, and records `scenario.started` with the seed.
5. `execute` starts the controller, opens every session in the `control` agent space, starts the memory sampler when `sampleMemorySeconds` is set, runs the steps, writes the feeds, and records `scenario.finished`. A deferred call stops the controller.

A step that fails does not stop the scenario. `runStep` records `step.started` and `step.finished`, with the error text when there is one, and the next step runs. Only a failure to load the scenario, open the output, start the controller, or open a session makes the driver exit with status 1.

### Steps

| Op | What `dispatch` does |
| --- | --- |
| `send` | Runs one turn over the WebSocket. See the next section. |
| `parallel` | Runs the nested steps in goroutines and waits for all of them. |
| `repeat` | Runs the nested steps `count` times. `expandIteration` replaces `{i}` in `message`, `summary`, and `label`. A direct child's `kill` with `everyNth` is removed on iterations that are not a multiple of it. |
| `awaitIdle` | Polls once a second until the session has no active turn and no running child agent for `settleSeconds` (default 3), or fails after `timeoutSeconds` (default 30 minutes). A failed poll counts as busy. |
| `postEvent` | Posts to `/api/v1/session/notices` and fails on a status of 400 or more. |
| `stop` | Cancels the session's turn through the API. |
| `kill` | Sends SIGKILL to the controller, or to every Peen worker under it. |
| `restart` | Stops the controller and starts it again. |
| `exec` | Runs a command and records up to 8192 bytes of its combined output. |
| `sleep` | Waits `seconds`. |

### A send step

`send` builds a `sendState` and picks the kill point with `killPoint`: the `afterToolUses` value, or a draw between it and `afterToolUsesMax` from the seeded source. It records `kill.planned`, starts the compaction or kill-file watcher when the kill asks for one, opens a `live-<n>.jsonl` file when `disconnectAfterToolUses` is set, and calls `runTurn`.

`runTurn` calls the client's `RunTurn` with a timeout (default 30 minutes) and the handler from `handle`. For each frame the handler records the frame's sequence, writes a live line when a live file is open, and then:

- on `tool.use`, counts the call when it matches `onTool`, starts `fireKill` in a goroutine once the count reaches the kill point, and returns `errDisconnect` once the count reaches the disconnect point;
- on `question.asked`, sends the next entry of `answers`, or records `question.unanswered` when none is left.

After `errDisconnect`, `reattach` follows the session with `Attach` from the last sequence seen until a `turn.completed`, `turn.failed`, or `turn.cancelled` frame. It only writes live lines. It does not count tool calls, fire kills, or answer questions.

`fireKill` waits `delayMilliseconds`, then cancels the turn through the API for the `stop` target, or kills the process. After a controller kill with `restartAfterSeconds`, it waits and starts the controller again. `watchKillFile` polls every 100 ms for the `onFile` path, which `send` removed first, and calls `fireKill` when it appears. `watchCompaction` polls the model audit API for a running root compaction call, and kills the worker once the same call has been seen running for `delayMilliseconds`.

A turn that ended in an error is not a step failure when the step's kill fired or the error is one of the two planned ones, `errDisconnect` and `errTurnEnded`.

### The controller process

`controller.start` runs `<peen> run` with the driver's environment, appends its output to `runtime.log`, and polls `/ready` every 250 ms for up to two minutes. The command's context is detached from the step's, so only `stop` and `kill` end it. A goroutine waits for the process and closes the `exited` channel. `stop` sends SIGTERM, waits 30 seconds, and then kills. `killWorkers` reads `/proc`, walks the controller's descendants, and kills each process whose first argument has the base name `peen` and whose second is `worker`.

### Output files

| File | Written by | Content |
| --- | --- | --- |
| `driver.jsonl` | `recorder` | One line per event: scenario, session, step, turn, kill, restart, and failure records, each with a UTC time. |
| `runtime.log` | `controller` | The controller's stdout and stderr, across restarts. |
| `frames.jsonl`, `frames-<session>.jsonl` | `dumpFeed` | Each session's whole stored feed, oldest first, in the shape of a live frame. `main` goes to `frames.jsonl`. `writeFeeds` starts the controller first when it is not running. |
| `live-<n>.jsonl` | `sendState.writeLive` | The sequence and type of every frame a send with a planned disconnect saw, marked `first` or `reattach`. |
| `memory.jsonl` | `sampleMemory` | Resident memory of the controller and every process under it, from `/proc/<pid>/status`, at each interval. |

### Concurrency

- `recorder.mu` serializes writes to the driver log. Steps under `parallel`, kill goroutines, and watchers all write to it.
- `sendState.mu` guards the tool count, the last sequence, the kill and disconnect flags, and the live encoder. The frame handler holds it while it answers a question.
- `sendState.killDone` is a `WaitGroup` that `send` waits on after the turn, so a delayed kill or restart finishes inside its step. Each watcher and each `fireKill` call releases it exactly once.
- `controller.mu` guards the current command and its `exited` channel.
- `runner.randomMu` guards the seeded source, and `runner.liveMu` the live file counter.

## Main types and functions

| Name | What it is |
| --- | --- |
| `scenario`, `step`, `kill` | The JSON shape of `scenario.json`. |
| `loadScenario`, `validateSteps`, `validateStep`, `validateSend` | Decoding and validation. |
| `runner` | Holds the client, the controller, the recorder, the session IDs, the seeded source, and an HTTP client for the endpoints the control client does not cover. |
| `runner.execute`, `runSteps`, `runStep`, `dispatch`, `dispatchControl` | The step loop. |
| `runner.send`, `sendState` | One turn and its kill, disconnect, and answer handling. |
| `runner.killPoint` | The tool call that triggers a kill. Zero means no tool-count trigger. |
| `runner.awaitIdle`, `isBusy` | The idle wait. |
| `runner.sessionRequest` | A session-scoped HTTP request with the `X-Session-ID` header and the bearer token. |
| `runner.runningCompaction`, `runningModelCall` | The paged search for a running root compaction model call. |
| `controller` | The `peen run` child process: `start`, `awaitReady`, `stop`, `kill`, `killController`, `killWorkers`, `isRunning`, `pid`. |
| `recorder` | The driver log. |
| `sampleMemory`, `takeSample` | The memory sampler. |
| `dumpFeed`, `feedFrame` | The feed dump. |
| `readProcessTable`, `parseParentPID`, `descendants`, `workers`, `isWorker`, `residentBytes` | The `/proc` reader. |

## Files

| File | What is in it |
| --- | --- |
| `main.go` | Flags, `run`, `newRunner`, `execute`, session opening, and `writeFeeds`. |
| `constants.go` | File names, API paths, frame types, timeouts, and `/proc` field names. |
| `scenario.go` | The scenario types, validation, and `expandIteration`. |
| `steps.go` | The `runner` type, the step dispatch, `repeat`, `parallel`, `exec`, `awaitIdle`, `postEvent`, and small helpers. |
| `send.go` | `sendState`, the frame handler, kill firing, the kill-file watcher, answers, and the reattach. |
| `compaction.go` | The compaction watcher and the model audit reads. |
| `controller.go` | The controller child process. |
| `process.go` | The `/proc` process table. |
| `record.go` | The driver log, the memory sampler, and the feed dump. |
| `scenario_test.go`, `compaction_test.go`, `process_test.go` | Tests for scenario loading and validation, `killPoint`, the kill-file and compaction watchers, the model audit reads against a test server, and the `/proc` parsing. |

## Rules for changing it

- The driver log and the frames files are inputs to the graders and the audit tools in `bench/harness`. Changing an event name, a field, or a file name changes what they read. Change both sides together.
- A scenario field is a contract with every `scenario.json` under `bench/harness/tasks`. `loadScenario` refuses unknown fields, so a renamed field breaks existing tasks. Update the step table in `docs/benchmarks.md` in the same change.
- Kills must stay reproducible. Draw every random choice from `runner.random` under `randomMu`, and record the seed.
- Keep `killDone` balanced: one `Add` for each watcher or `fireKill` goroutine and exactly one `Done` on every path out of it. `send` blocks on it.
- The driver passes `PEEN_API_TOKEN` to the controller and in the `Authorization` header. Never write it to the driver log or to any output file.
- The driver runs only in a networkless task container. `exec` runs whatever command the scenario names, and the kill steps send SIGKILL to processes found in `/proc`. Do not run it on a development machine against a real Peen.
- The `/proc` reader is Linux-only.
- The area rules are [`go.md`](../../.agents/rule-details/go.md), [`go-tests.md`](../../.agents/rule-details/go-tests.md), and [`constants.md`](../../.agents/rule-details/constants.md) for `constants.go`.
- `make test-unit` runs the package's tests. `make test-coverage` leaves `cmd/` out of the coverage gate. The turn handling, the controller, and the feed dump have no unit tests and run only in `make bench-harness`, which needs a live model and costs money.
