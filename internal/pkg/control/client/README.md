# client

Package `client` is the local control client behind Peen's command line. It talks to a running controller over the control HTTP API and the WebSocket, and it can start a controller when none is listening. It never opens SQLite, never builds an agent runtime, and never resolves a workspace itself, so a command cannot disagree with the running controller about durable state. It is not the public Go HTTP client, which is generated in `pkg/http/api/client`, and it covers only the operations the commands need.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/control/client`. Callers import it as `controlclient`.

Who imports it:

| Importer | What it uses |
| --- | --- |
| `cmd/commands.go` | `New`, `EnsureRunning`, `Reachable`, `OpenSession`, `ListSessions`, `CancelSession`, and `Attach` for the `session` and `control` commands. |
| `cmd/exec.go` | `TurnResult` and the `TurnOutcome` values, to turn a turn's outcome into the command's result. |
| `internal/pkg/oneshot` | `New` with a `Dial` function for the in-process controller, `RunTurn`, `TurnFrame`, `TurnConnection`, `TurnResult`, and the outcomes. |
| `cmd/benchdriver` | `New`, `RunTurn`, and `Attach` to drive benchmark scenarios. |

What it depends on inside Peen: `internal/pkg/control` for `DialableAddress`, `internal/pkg/http/api` for the generated REST types, `internal/pkg/http/wsapi` for the WebSocket frame types, and `internal/pkg/agent` for the turn event type names.

## How it works

### REST calls

`New` builds the base URL as `http://` plus `control.DialableAddress(ListenAddress)`, so `:8080` becomes `127.0.0.1:8080`. Without an `HTTPClient` it uses one with a 30 second timeout. A `Dial` function becomes the transport's dial only when the HTTP client has no transport of its own.

Every request goes through `doWithSession`. It sets `Content-Type: application/json` when there is a body, `X-Session-ID` for a session-scoped endpoint, and `Authorization: Bearer <token>` when a token is configured. `callJSON` expects `200`. `callSessionBodyJSON` takes the expected status, which is `202` for cancel. Any other status goes to `responseError`, which reads at most 4096 bytes of the body, and when it holds the API's error envelope returns `control API returned <status> <code>: <message>`. The error wraps `commerr.ErrFetchFailed`, joined with `commerr.ErrConflict` for a `409`.

### Starting a controller

`EnsureRunning` follows this sequence:

1. Probe `/ready`. Return when it answers `200`.
2. Refuse a `ReadyTimeout` that is not positive and an empty state directory, before any side effect.
3. Take an exclusive `flock` on `control.lock` in the state directory, creating the directory with mode `0750` when needed. The lock is tried without blocking every 50 milliseconds, so a wait for another command's start ends when the context does.
4. Probe again under the lock. Another client may have started the controller in between.
5. Start the controller: `StartController` when set, otherwise `startControllerProcess`, which runs `<executable> run` in its own session (`Setsid`), does not tie it to the command's context, and sends its output to `controller.log` in the state directory (mode `0600`, truncated at each start).
6. Poll `/ready` every 50 milliseconds until it answers or `ReadyTimeout` passes. A controller the client started that exits first ends the wait at once, and the error quotes the end of `controller.log`. A timeout names the file.

The lock is held until step 6 ends. This start lock is a different file from the controller's own `controller.lock`, which `control.LockStateDirectory` holds for the controller's lifetime.

### Attaching to a session

`Attach` streams one session's feed to a sink until the context ends or the controller closes the socket normally.

1. With a cursor, `attachCatchUp` replays the feed after it through `GET /api/v1/session/feed`, page by page. Without one, `GetSession` reads the session's `feedSequence` and streaming starts live from there.
2. `dialWebSocket` connects to `ws://<address>/ws/v1?sessionId=<id>`, so the filter is server side. The subprotocols are `peen.v1` and, when a token is set, `peen.bearer.` plus the base64url token.
3. `streamAttachedEvents` reads frames. A frame with `metadata.sequence` beyond `last+1` triggers a REST catch-up first. A sequence at or below `last` is dropped as a duplicate. A frame with no sequence is a live-only acknowledgement and is passed on with a nil `Sequence`.
4. A normal close (`1000` or `1001`) or a cancelled context ends `Attach` with nil. Any other read error, or a failed dial, waits out a backoff that starts at 500 milliseconds, doubles up to 10 seconds, and adds up to half as jitter, then catches up over REST and dials again. A socket that connected resets the backoff to 500 milliseconds. A handshake answered with a `4xx` status other than `408` and `429` ends `Attach` with an error that names the status, and any other failed dial is logged at debug and retried. `RunTurn` reports the same status in its dial error.

A sink error ends `Attach` with that error. So does a failed REST catch-up. Reads take no context, so a goroutine closes the socket when the context ends.

### Running a turn

`RunTurn` dials a socket for the session, sends one `message.send` frame with a new message ID, and passes every frame it receives to the handler until that message's turn ends. `turnTracker` decides when that is:

- The acknowledgement is the `message.completed` or `message.failed` frame whose `triggeredBy` is the message ID. Its `metadata.requestId` names the turn.
- Not queued: the turn is over when a `turn.completed`, `turn.failed`, or `turn.cancelled` frame with that request ID has been seen, before or after the acknowledgement. A `message.failed` for a turn that never started ends it at once.
- Queued (`message.completed` with `queued: true`): the message joined a running turn, so the turn is over at the first turn end seen after the acknowledgement, whatever its request ID.

After a non-queued acknowledgement, `streamTurn` sets one read deadline of `turnTerminalGrace` (30 seconds). If it expires, `turnReadFailure` logs `terminal_frame_missing` and returns the outcome the acknowledgement implies. A queued acknowledgement sets no deadline, because the running turn may take any length of time.

The handler receives a `TurnConnection`. Its `Reply` sends another `message.send` on the same socket and repeats the turn's `system` field, because the controller refuses a frame whose field does not match the session. Writes are serialized with a mutex. Cancelling the context closes the socket and does not cancel the turn on the controller.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Options`, `DialFunc`, `New`, `Client` | Client construction. `ListenAddress` is required. |
| `Client.Reachable` | Whether `/ready` answers `200`. |
| `Client.OpenSession`, `OpenSystemSession` | `POST /api/v1/sessions/open` and `POST /api/v1/sessions/system`. |
| `Client.ListSessions` | `GET /api/v1/sessions`, following `hasMore` with `offset` until the last page. Returns every session as one page. |
| `Client.GetSession`, `ListSessionFeed` | One session and one feed page after a cursor. |
| `Client.CancelSession` | `POST /api/v1/session/cancel`. Reports whether anything was cancelled. |
| `Client.ReconfigureSession` | `POST /api/v1/session/reconfigure`. |
| `LaunchOptions`, `Client.EnsureRunning` | Discovery and auto-start. `StartController` replaces the process launch in tests. |
| `Client.Attach`, `AttachEvent` | The session feed stream with replay, gap catch-up, duplicate suppression, and reconnect. |
| `Client.RunTurn`, `TurnHandler`, `TurnFrame`, `TurnConnection`, `TurnConnection.Reply`, `TurnResult`, `TurnOutcome` | One message and its turn over a dedicated socket. |
| `turnTracker` | The state machine that follows a message from send to the end of its turn. |
| `responseError` | Turns a failed response into an error that carries the controller's code. |
| `acquireStartLock`, `startControllerProcess`, `awaitReady` | The pieces of `EnsureRunning`. |
| `dialWebSocket`, `webSocketSubprotocols` | The socket dial shared by `Attach` and `RunTurn`. |

## Files

| File | What is in it |
| --- | --- |
| `client.go` | The package comment, `Options`, `New`, the REST operations, the request helpers, and `responseError`. |
| `launch.go` | `LaunchOptions`, `EnsureRunning`, the start lock, the detached `peen run` launch, and the readiness poll. |
| `attach.go` | `Attach`, catch-up, the reconnect backoff, the live frame rules, and the WebSocket dial. |
| `turn.go` | `RunTurn`, `TurnConnection`, frame decoding, and `turnTracker`. |
| `client_test.go`, `attach_test.go`, `turn_test.go` | Tests against `httptest` servers. `attach_test.go` defines `attachServer`, the stub controller that `turn_test.go` reuses. |

## Rules for changing it

- Read `.agents/rule-details/security.md` first. `.agents/rule-gate.json` maps this directory to it. `.agents/rule-details/go.md` and `go-tests.md` apply to every file, and `http-api.md` when a path, header, or frame changes.
- The client speaks only the control API. Do not import `session`, `db`, or the agent runtime here to read state directly.
- The token goes only into the `Authorization` header and the WebSocket subprotocol. Never log it or put it in an error.
- A response body is remote input. Keep the `maxErrorBodyBytes` bound in `responseError`.
- The paths, the `X-Session-ID` header, the `peen.v1` and `peen.bearer.` subprotocols, and the `sessionId` query key are hand-written constants. Change them together with `api/api.yml`, `api/asyncapi.yaml`, and the server.
- `startControllerProcess` starts the controller from an argument list and must stay detached from the command's context, or the controller dies with the command that started it.
- Keep the second `/ready` probe under the start lock. It is what makes two racing clients start one controller. `TestEnsureRunningStartsOneControllerUnderContention` holds it.
- `turnTracker` relies on the acknowledgement and the turn's own frames arriving in either order. Keep both orders working. The cases in `TestRunTurnFollowsTheAcknowledgedTurn` cover them.
- `Attach` must deliver each sequenced frame exactly once and in order. Keep `last` advancing only through catch-up pages and accepted live frames.
- Tests: `make test-unit` runs this package. `make test-execution-forms` runs `tests/executionforms` against source and installed binaries. A change is done when `make lint` is clean and the tier that can see it passes.
