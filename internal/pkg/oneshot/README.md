# oneshot

Package `oneshot` runs one turn from the command line and returns how it ended. It reaches a controller, opens the session for a workspace (or the system session), sends one message over WebSocket, renders the session's frames until that message's turn ends, and lets the controller go. When no controller answers, it starts one inside the process on an in-memory listener and stops it afterwards. It is not the controller, it holds no session state, and it parses no flags and maps no exit codes: `cmd/exec.go` does that. The user documentation is [docs/command-line.md](../../../docs/command-line.md).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/oneshot`.

Importers:

- `cmd/exec.go` (`peen exec`) builds `Options` from flags, wires signals to `Options.Interrupt`, calls `Run`, and turns the result into an exit code. It sets `Options.Answers` to stdin only when stdin is a terminal and the prompt did not come from stdin.
- `cmd/system.go` uses `Run` for the system session with its own `ConnectFunc` that only accepts a running controller.
- `cmd/exec_test.go` tests that wiring.

Inside Peen the package depends on `internal/pkg/control/client` (the REST and WebSocket client, `TurnFrame`, `TurnResult`), `internal/pkg/control` (`SharedInProcessEndpoint`), `internal/app` (the Servicepack application that runs the controller), `internal/pkg/config` (`Parse`), `internal/pkg/memlistener`, `internal/pkg/http/api` and `internal/pkg/http/wsapi` (request and frame types), `internal/pkg/agent` (event type names), and `internal/pkg/worker` (the `docker:` prefix and default profile name).

## How it works

### Run

1. `Run` derives `runCtx` and starts the interrupt listener when `Options.Interrupt` is set.
2. It calls `Options.Connect`, or `Connect` when that is nil.
3. `runTurn` opens the session, picks a renderer, and calls `client.RunTurn` with a handler that renders each frame and starts answering when a `question.asked` frame arrives.
4. When `RunTurn` returns an error, the stream stopped while the turn may still run, so `runTurn` asks the controller to cancel the turn.
5. `Run` always calls `Connection.Close` with a context that is not cancelled, and joins its error with the turn's.

`openSession` opens the system session when `Options.System` is set. Otherwise it normalizes the agent space (`docker` means `docker:default`) and opens the workspace's session in it. If the controller answers with a conflict because the workspace already runs in another agent space, it opens the session as it is and then calls `ReconfigureSession` to move it, with the reason `peen exec --agent-space`.

### Connecting

`Connect` parses the `PEEN_` configuration and probes the controller at `PEEN_HTTP_LISTEN_ADDRESS`. When it is reachable, the run borrows it and `Close` does nothing. Otherwise `startInProcess` creates a `memlistener`, publishes it through `control.SharedInProcessEndpoint()`, runs the application in a goroutine, and polls readiness every 50 ms with a 1 s deadline per probe, for at most 2 minutes. A controller that stops or panics during startup is reported at once with its own error. `Close` cancels the controller's context, waits for its goroutine to return, clears the shared endpoint, and closes the listener, so SQLite is closed and every worker stopped before the command exits. The in-process controller opens no TCP port.

### Interrupts

`interruptRouter` decides what one interrupt does. Before the turn and after it, an interrupt cancels `runCtx` and abandons the run. During the turn, it asks the controller to cancel the turn and the run keeps streaming until the controller confirms. The cancel request uses a context detached from the turn, because the cancel usually ends the turn before its own response arrives.

### Questions

When `Options.Answers` is nil, `questionHandler.refuse` cancels the turn once and `Run` returns `ErrQuestionUnanswerable` next to the cancelled result. Otherwise the handler starts one reader goroutine, once, that reads lines from `Answers` and offers each on an unbuffered channel. Each question gets a goroutine that writes the `answer> ` prompt to stderr and waits for a line or for the turn's context. An empty line, EOF without text, or a read error refuses the question. A non-empty line is sent with `TurnConnection.Reply`. The reader goroutine cannot be cancelled, because a terminal read cannot be, so it is the one goroutine that `Run` does not wait for.

### Rendering

- `jsonlRenderer` writes each frame's raw bytes on one line of stdout, with the frame's trailing line ending trimmed.
- `textRenderer` writes reply text deltas to stdout and thinking deltas to stderr. Tool calls, failed tool results, provider retries, questions, child agent starts and ends, turn failure and cancellation, a failed message, and an output validation error become one line each on stderr. It tracks whether each stream is at a line end, so an event line never starts in the middle of streamed text, and `finish` ends an open reply line.
- `structuredRenderer` is used when the message carries an output schema. It writes only the validated output of `turn.completed` to stdout and sends every other frame to an inner renderer whose stdout and stderr are both the run's stderr.

### Goroutines

`Run` waits for the interrupt listener (`listener`) and for every question goroutine (`workers`) before it returns. Each of them recovers a panic through `recoverWorker` and logs it. `runController` converts a controller panic into an error.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Run(ctx, Options) (controlclient.TurnResult, error)` | Runs one turn. Returns an error when the controller could not be reached, the session not opened, or the stream not followed. |
| `Options` | Workspace, agent space, the system switch, the `message.send` data, output format, writers, `Answers`, `Interrupt`, and `Connect`. |
| `Connect(ctx) (Connection, error)` | The default `ConnectFunc`: borrow a running controller or start one in the process. |
| `Connection`, `ConnectFunc` | The client and its `Close`. |
| `OutputFormat`, `OutputFormatJSONL`, `OutputFormatText`, `ParseOutputFormat` | The two output formats. |
| `NormalizeAgentSpace` | Expands `docker` to `docker:default`. |
| `ErrQuestionUnanswerable` | The agent asked a question that the run refused. |
| `runTurn`, `openSession`, `openWorkspaceSession` | Unexported: the turn flow and session opening. |
| `interruptRouter` | Unexported: routes interrupts by phase. |
| `questionHandler` | Unexported: answers or refuses questions. |
| `startInProcess`, `awaitInProcess`, `runController` | Unexported: the in-process controller lifecycle. |
| `renderer`, `jsonlRenderer`, `textRenderer`, `structuredRenderer`, `summarize` | Unexported: output. |

## Files

| File | What is in it |
| --- | --- |
| `oneshot.go` | Package comment, `Options`, `Run`, `runTurn`, session opening, `interruptRouter`, `questionHandler`, `recoverWorker`. |
| `connect.go` | `Connection`, `Connect`, and the in-process controller start, readiness wait, and stop. |
| `render.go` | `OutputFormat` and the three renderers. |
| `errors.go` | `ErrQuestionUnanswerable`. |
| `oneshot_test.go`, `connect_test.go` | `Run` against an `httptest` REST and WebSocket stub, the interrupt router, and the in-process lifecycle with a fake controller. The `connect_test.go` tests are serial because the in-process endpoint is process-wide. |
| `render_test.go`, `structuredrender_test.go` | Renderer and `summarize` tests. |

## Rules for changing it

- Read `.agents/rule-details/security.md` and `.agents/rule-details/go.md` first.
- In JSONL mode stdout carries frames only, exactly as the controller sent them. Never write logs, prompts, or anything else to stdout. The `answer> ` prompt and every event line go to stderr.
- With an output schema, stdout carries only the validated output.
- `Connection.Close` must always run, and for an in-process controller it must wait for the controller to return before the command exits. `TestStartInProcessCloseWaitsForController` and `TestRunClosesAfterOpenFailure` hold this.
- `control.SharedInProcessEndpoint()` is process-wide. Every path out of `startInProcess` clears it.
- The in-process controller serves only the in-memory listener. Do not add a TCP listener to this path.
- A cancel request must not share the turn's context. Keep `context.WithoutCancel` in `requestCancel` and `refuse`.
- A turn nobody watches is cancelled, never left running: keep the `stream_stopped` cancel in `runTurn`.
- Every goroutine that `Run` starts is waited for, except the terminal reader, and each recovers panics.
- `Options.System` opens the system session. Keep it a field the command sets, never something read from the prompt.
- A change to flags' meaning, output, or exit behavior updates `docs/command-line.md` and the CHANGELOG in the same change.
- Tests run with `make test-unit`. `make test-execution-forms` exercises the command from source and installed binaries.
