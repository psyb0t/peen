# run

Package `run` is the body of the internal `peen worker` command. One worker process serves one session: it reads the launch document its controller wrote to stdin, registers over the session's private socket, builds an agent runtime whose durable store is that socket, and serves the controller's commands until it is told to stop. It never opens SQLite and never reads `PEEN_STATE_DIR`. It is not a command for people to run: without a controller-issued launch document it refuses to start. Launching the process or container is the job of `controlspace` and `docker`, and the controller side of the socket is `supervisor` and `protocol`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/run`.

Importer: `cmd/commands.go` (imported as `workerrun`). The hidden `worker` cobra command calls `nondumpable.Enable` first and then `Run(command.Context(), Options{LaunchInput: command.InOrStdin()})`.

Dependencies inside Peen:

- `internal/pkg/worker` for `LaunchDocument` and `DecodeLaunchDocument`.
- `internal/pkg/worker/protocol` for `Dial`, `Connection`, `Store`, `WorkflowBackend`, the command names, and the command payload types.
- `internal/pkg/agent` for the model registry, `RuntimeOptionsFromConfig`, `NewRuntime`, `NewWorkflowWorker`, and the runtime methods each command calls.
- `internal/pkg/config` for `ParseWorker`, `Upstreams`, `CommandEnvironment`, and the MCP settings.
- `internal/pkg/harness` for the resolver and the system agent options, `internal/pkg/hooks` for the hook state root, `internal/pkg/mcptools` for the session's MCP servers, `internal/pkg/metrics` for the collector and reporter, `internal/pkg/session` for `CancelledTurnEnd`, and `internal/pkg/http/api` for the job signal request type.

## How it works

### Startup

`Run` does these steps in order:

1. `readLaunchDocument` reads at most 64 KiB from the launch input (stdin when `Options.LaunchInput` is nil), refuses an empty or oversized input, and decodes and validates the document. Nothing is dialed before this succeeds.
2. `workerScope` puts the session, generation, and agent space on the logging context, plus the system agent marker for a system worker.
3. `workerConfig` parses the deployment configuration with `peenconfig.ParseWorker` and overwrites `ConfigDirectory` with the one the launch document names. For a system worker, `isolateSystemWorker` then points the configuration directory at the worker's own empty workspace, forces the agent to `harness.SystemAgentName`, and turns MCP, auto-evolve, and the blank agent off.
4. `protocol.Dial` connects and registers. A refused registration ends the run.
5. The connection's read loop starts on a goroutine before the runtime is built, because building the runtime makes durable calls whose answers arrive through that loop.
6. `startMCP` loads the MCP configuration and starts the servers on a background goroutine. It returns nil when MCP is off.
7. `buildRuntime` loads the providers, discovers models, resolves the context budget, builds the harness resolver from the configuration directory, strips secrets from the environment agent commands get (`Config.CommandEnvironment`), and creates the runtime with `connection.Store()` as its store, the connection's workspace as its only workspace, and the launch document's session as its startup session. Hook state goes under the session socket directory (`workerHookStateRoot`), the one writable private mount a Docker worker has.
8. `attachWorkflows` starts the native workflow worker over `connection.Workflows()` and then calls `attach`, which stores the runtime and closes `ready`.
9. `serveSession` logs `session worker ready` and blocks in `serve`.

### Commands

`commandHandler` implements the protocol handler. `HandleCall` refuses everything: the controller never calls a worker for durable records. `HandleCommand` answers `shutdown` at once, without a runtime, by closing `stopped`. Every other command first waits in `awaitReady` until the runtime exists, the worker is stopping, or the command's context ends, and is then dispatched:

| Command | Handler | What it does |
| --- | --- | --- |
| `runTurn` | `runTurn` | Converts the payload with `turnMessage` and calls `Runtime.RunMessage`. |
| `cancel` | `cancelTurn` | Requests local cancellation in the store, cancels the session's child agents, and pauses session workflows. |
| `cancelTurn` | `cancelExactTurn` | Requires a turn ID, requests local cancellation of that turn, interrupts it, and ends it as cancelled in the store. |
| `signalJob` | `signalJob` | Signals one of this worker's jobs through `Runtime.SignalSessionJob`. |
| `cancelAgentRun` | `cancelAgentRun` | Cancels one child agent run. |
| `shutdown` | `stop` | Closes `stopped`. |

### Shutdown

`serve` waits for the read loop to end, for `stopped`, or for the context. When the read loop ends first, it returns that result. Otherwise it stops the workflow worker and releases its claims, cancels child agents and waits up to 10 seconds for them to record how they ended (`shutdownAgentRuns`), flushes metrics, cancels the read loop, and waits for it. `Run`'s deferred calls then close the MCP servers and the connection.

### Concurrency

- `ready` and `stopped` are channels closed once through `sync.Once`. `runtime` and `store` are written in `attach` before `ready` closes and read only after it, so they need no lock.
- The read loop, the MCP start, and the metrics reporter each run on their own goroutine. The metrics reporter runs until the serve context ends.
- `startNativeWorkflow` returns a stop function wrapped in `sync.OnceValue`, so the workflow worker is drained once however many times stop is called.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Run(ctx, Options)` | Runs one worker to completion. |
| `Options` | Test seams: `LaunchInput`, `ParseConfig`, `Driver`. Production passes only `LaunchInput`. |
| `readLaunchDocument` (unexported) | The bounded, validated read of the launch document. |
| `workerConfig`, `isolateSystemWorker` (unexported) | Configuration for this worker, and the system worker's isolation from the real configuration directory. |
| `buildRuntime`, `workerResolver`, `workerHookStateRoot`, `applyCommandEnvironment` (unexported) | Runtime construction over the protocol store. |
| `commandHandler` (unexported) | The protocol handler: readiness gate, command dispatch, stop signal, metrics reporter. |
| `turnMessage`, `systemPrompt` (unexported) | Conversion from `protocol.RunTurn` to `agent.MessageRequest`. |
| `startMCP`, `stopMCP` (unexported) | The session's MCP server manager. `stopMCP` accepts a nil manager. |
| `startSessionWorkflows`, `startNativeWorkflow`, `releaseWorkflowClaims` (unexported) | The native workflow worker's lifetime. |
| `serve`, `serveSession` (unexported) | The wait and the ordered shutdown. |

## Files

| File | What is in it |
| --- | --- |
| `run.go` | Package comment, `Options`, `Run`, launch document read, configuration, runtime construction, `commandHandler` and the `runTurn`, `signalJob`, and `cancelAgentRun` commands, `serve`. |
| `workflow.go` | Workflow worker start and stop, `attachWorkflows`, `serveSession`, `cancelTurn`. |
| `turncancel.go` | `cancelExactTurn`. |
| `mcp.go` | `startMCP` and `stopMCP`. |
| `run_test.go`, `turncancel_test.go`, `workflow_test.go` | Launch document acceptance and refusals, `turnMessage`, the readiness wait, shutdown without a runtime, exact cancellation input checks, workflow start and drain ordering. |
| `systemworker_test.go` | The system worker ignores the real configuration directory, and an ordinary worker keeps its configuration. |

## Rules for changing it

- Read `.agents/rule-details/security.md` first, and `.agents/rule-details/go.md` and `go-tests.md` for the code.
- The launch document arrives on stdin only. Never accept it, or the credential in it, from an argument, an environment variable, or a file.
- The launch document decides the session, the socket, the workspace, and the configuration directory. Nothing from the environment may override them.
- A worker never opens SQLite and never needs `PEEN_STATE_DIR`. Keep `peenconfig.ParseWorker` as the default parser and keep every durable read and write on `connection.Store()`.
- The system worker loads no harness from the real configuration directory: `isolateSystemWorker` must keep `ConfigDirectory` on the worker's own workspace and keep MCP and auto-evolve off. `systemworker_test.go` holds this, and `security.md` names that file.
- Commands the agent runs and stdio MCP servers get `Config.CommandEnvironment`, never the worker's raw environment, so provider keys and the API token stay out of them.
- Hook state stays under the session socket directory, not under the configuration directory, which is read-only in a Docker worker.
- Keep `shutdown` answerable without a runtime, and keep the read loop running before `buildRuntime`.
- `cmd/commands.go` calls `nondumpable.Enable` before `Run`. Do not move work that reads the credential ahead of it.
- Tests: `make test-unit` runs this package. Its tests stop before `protocol.Dial`, so the path from registration to shutdown is exercised only by `make test-api`, which boots the real image.
