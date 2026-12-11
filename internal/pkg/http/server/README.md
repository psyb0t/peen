# server

Package `server` is the controller's client-facing HTTP surface. It serves the REST API under `/api/v1`, the WebSocket under `/ws/v1`, the optional OpenAI and MCP mounts under `/openai/v1` and `/mcp/v1`, the `/healthz` and `/ready` probes, and the embedded browser control surface for every other path. It maps transport requests onto the operations in its `Dependencies` and maps their errors onto the documented status codes and error codes. It does not run turns, open SQLite, launch workers, or decide workspace policy, and it does not serve `/metrics`, which has its own listener in `internal/pkg/metrics`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/http/server`.

Callers:

- `internal/pkg/services/control-api` builds the one production `Server` in `newControlServer`, registers `Server.BroadcastFeedItems` as the feed pump's sink, and then calls `Serve`, or `ServeListener` when the controller runs on an in-process listener.
- `tests/api` and `tests/real` import the package for its exported error codes.

Inside Peen it depends on:

- `internal/pkg/http/api`, the generated strict server interface, request and response types. `Server` implements `api.StrictServerInterface`.
- `internal/pkg/http/wsapi`, the generated WebSocket frame types and their strict decoders.
- `api` (`api.Spec`), the embedded OpenAPI document used for request validation.
- `internal/pkg/agent` for `agent.API`, `agent.MessageRequest`, and output schema validation.
- `internal/pkg/control` for `CronReader`, `WorkspaceFileService`, and the control sentinels.
- `internal/pkg/session`, `harness`, `events`, `worker`, `publicerror`, `openaicompat`, `config`, and `metrics` for sentinels, feed items, the admission ticket, safe error text, the OpenAI error bodies, the MCP policy, and request metrics.

Outside Peen it is built on `aichteeteapee` (`serbewr` for the listener and router, `wshub` for the WebSocket hub, `em-see-pee` for the MCP route), `kin-openapi` for validation, and the MCP Go SDK.

## How it works

### Construction

`New` checks that `Runtime` and `Sessions` are set, fills defaults for `ListenAddress`, `Metrics`, and `ServiceContext`, and then builds, in order: the MCP handler, the WebSocket hub and upgrade handler, the WebSocket client gauge, the OpenAPI validator, the generated API handler, the SPA handler, the `serbewr` router, a plain `http.ServeMux` copy of the same routes (`inProcessHandler`), and the `serbewr` server. It opens no listener. If a later step fails it closes the hub.

The same handlers and middleware lists are wired twice. `newRouter` builds the `serbewr.Router` that `Serve` uses. `newInProcessHandler` builds the mux that `ServeListener` and the package's handler tests use. A route or middleware added to one must be added to the other.

### Routes and middleware

| Path | Handler | Authentication |
| --- | --- | --- |
| `GET /healthz`, `GET /ready` | `handleOperationalProbe` | none |
| `GET /ws/v1` | `handleWebSocket` | `authenticate` |
| `/api/v1/...` | generated handler over `Server` | `authenticate` |
| `/mcp/v1`, `/mcp/v1/...` | `mcpHTTPHandler` | `authenticate`, wrapped inside the handler |
| `/openai/v1`, `/openai/v1/...` | `openAIHandler()` | `authenticate`, wrapped inside the handler |
| everything else | SPA handler | none |

Every route runs the global middleware in this order: `normalizeRequestID`, `RequestID`, `Logger` without the query string, `Recovery`, `SecurityHeaders`, `protocolCORS`, `requestMetrics`. The REST group then runs `authenticate`, `negotiateResponse`, `limitBody`, `validateJSONBody`, and the OpenAPI validator.

- `normalizeRequestID` drops a client `X-Request-ID` that is not a UUID, so the next middleware mints one.
- `authenticate` lets every request through when `APIToken` is empty. Otherwise it accepts `Authorization: Bearer <token>`, and on `/ws/v1` also a `Sec-WebSocket-Protocol` entry `peen.bearer.<base64url token>`. Both comparisons are constant time. A refusal is a `401 UNAUTHORIZED` envelope, or the OpenAI error shape under `/openai/v1`.
- `negotiateResponse` answers `406` unless `Accept` is empty or allows `application/json` or `*/*`.
- `limitBody` caps the body at 1 MiB, except `PUT /api/v1/session/files/content`, whose cap is the base64 length of `MaxFileAPIBytes` plus 64 KiB.
- `validateJSONBody` reads a JSON body fully and refuses anything but exactly one JSON value with `400 VALIDATION_FAILED`.
- `specValidator` validates each request that matches an operation in `api.Spec` and answers `400 VALIDATION_FAILED` with a fixed message. A request that matches no operation passes through, so the mux keeps its own 404 and 405. Authentication is left to `authenticate`.
- `protocolCORS` applies the shared CORS middleware everywhere except `/mcp/v1`, where the MCP route's own Host and Origin policy decides.
- `requestMetrics` records method, route label, status, and duration. `metricRoute` maps a request to a bounded label: the probes, the WebSocket path, `/mcp/v1`, `/openai/v1`, the matched OpenAPI path template for a REST request (such as `/api/v1/session/jobs/{jobId}/output`), `controlSurface` for the SPA catch-all, or `unmatched` for a REST request the spec does not declare.

### REST handlers

Each REST method on `Server` calls one dependency and maps the result. The mapping is the same everywhere:

- `commerr.ErrNotFound` from an operation that resolves only the session becomes `404 SESSION_NOT_FOUND`.
- `commerr.ErrNotFound` from an operation that resolves a record inside the session goes through `missingRecordError`, which asks `Runtime.SessionExists` and answers `SESSION_NOT_FOUND` or `NOT_FOUND` with a message that names the record.
- `commerr.ErrValidationFailed` becomes `400 VALIDATION_FAILED`. The message is `clientMessage(err)`, which strips source locations, or a fixed string for the workspace file routes.
- Any other error is returned to the generated strict handler, whose `handleResponseError` logs it and answers `500` with a fixed message.
- Successful responses carry `X-Request-ID` and, for session-scoped operations, `X-Session-ID`.

Three operations need the session's worker, so they call `Turns` as well as the durable store. `CancelSession` records the request through `Runtime.CancelSession` first and then calls `Turns.CancelSessionTurn`. `CancelSessionAgentRun` records first and forwards to the worker when the run is `running` or `cancelled`. `SignalSessionJob` asks the worker first and falls back to `Runtime.SignalSessionJob` when no live worker holds the job.

### WebSocket inbound

`handleWebSocket` parses the optional `sessionId` query parameter, removes the client's `clientID` and `sessionId` query values and `X-Client-ID` header, and hands the request to the hub's upgrade handler. For a filtered connection it mints the client ID itself and records the filter before the upgrade, so a client can never pick its own hub identity.

The hub delivers each `message.send` frame to `handleWebSocketMessage` on that client's read loop:

1. A frame with no `id` is refused to the sender only.
2. The session comes from the frame's `sessionId` metadata, or from `Runtime.SessionID()` when the frame names none. A missing or malformed session is refused to the sender only.
3. `decodeWebSocketMessageWithLimit` decodes the data with the strict `wsapi.MessageSendData` codec, converts it to `agent.MessageRequest`, decodes image base64, and validates the raw `outputSchema` bytes against `MaxOutputSchemaBytes`.
4. `Turns.ReserveSessionMessage` takes the message's place in the session's admission line while the read loop still holds the receive order.
5. A new goroutine runs `runWebSocketMessage`, which overwrites `request.SessionID` with the routed session, calls `Turns.RunReservedSessionMessage`, and broadcasts `message.completed` or `message.failed`. It releases the reservation and recovers a panic.

A frame that does not decode as an event reaches `handleInvalidWebSocketFrame`, which answers `message.failed` to the sender without quoting the frame. `webSocketMessageFailureFor` maps an error to a code, a message, and an optional reason. Specific sentinels are checked before the general class they also belong to.

### WebSocket outbound

Turn events do not flow through this package's request path. A write commits to SQLite, the feed pump reads the committed rows, and `BroadcastFeedItems` renders each row with `feedItemFrame` and sends it. `ListSessionFeed` renders stored rows through the same `feedItemFrame`, so a replayed row and its live frame match: the frame ID is the row ID, the timestamp is the row's `createdAt`, and `metadata.sequence` is the feed sequence.

`broadcastWebSocketEvent` sends to the clients `webSocketClientsFor` returns: every hub client without a filter, plus the clients whose filter names the session. Every outgoing frame passes `validateServerFrame`, which checks it against `wsapi.ServerEvent` and only logs a mismatch. The hub queues frames per client and drops a frame when that client's send buffer is full, so a slow client recovers through the feed sequence and `GET /api/v1/session/feed`.

### Concurrency and lifecycle

- `webSocketFilterMutex` guards `webSocketFilters`. An entry is marked `registered` the first time the hub holds its client and is deleted once a registered client is gone. An unregistered entry is a connection still upgrading and is kept.
- Each `message.send` runs on its own goroutine. Order within a session is fixed by the reservation taken before the goroutine starts. `pendingMessages` counts the goroutines per session and refuses the frame past `webSocketMaxPendingMessages` (64) with `USER_MESSAGE_QUEUE_FULL`.
- `Serve` runs the `serbewr` server until the context ends and closes the hub on return. `Stop` closes the hub and stops the server.
- `ServeListener` serves `inProcessHandler` on a caller's listener with the same timeouts. On cancellation it stops new upgrades through `inProcessUpgradeGate`, closes the hub, and then shuts the HTTP server down, because `Shutdown` does not wait for hijacked connections.
- The OpenAI mount clears the connection write deadline per request with `prepareLongResponse`. The MCP route does the same through `emseepee.WithoutWriteDeadline`.

The package persists nothing.

### Static control surface

`spa.go` embeds `web/dist` and serves it from the catch-all route. A path under `/v1`, `/api`, or `/ws` that reached the catch-all answers a JSON `404`, a method other than `GET` or `HEAD` answers `405`, `/metrics` answers `404`, an existing asset is served, and anything else returns `index.html` so the client resolves its own route. `web/dist` is the generated build of `web/`; `make web-build` writes it and it is committed.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Dependencies` | Everything the server needs: `Runtime` (`agent.API`), `Sessions`, `Turns`, `WorkspaceFiles`, `Cron`, `MCPServer`, `MCPPolicy`, `OpenAIHandler`, `APIToken`, `ListenAddress`, `Metrics`, `ServiceContext`, and the byte limits. |
| `TurnRouter` | Reserves and runs a session message in its worker, and routes turn cancel, child agent cancel, and job signals there. |
| `SessionRegistry`, `SessionHarnessReader` | Open, list, and reconfigure sessions, list workers and agent spaces, read MCP status, and read or delete learned files. |
| `Server` | The server. Holds the router, the in-process handler, the hub, and the filter map. |
| `New(deps)` | Builds a wired `Server` without opening a listener. |
| `Server.Serve`, `Server.Stop` | Run and stop the `serbewr` listener on `ListenAddress`. |
| `Server.ServeListener` | Serve on a supplied listener, such as an in-memory one. |
| `Server.BroadcastFeedItems` | The feed pump's sink: renders committed feed rows and sends them to WebSocket clients. |
| `ErrMissingDependency` | Returned by `New` when `Runtime`, `Sessions`, `Turns`, or `WorkspaceFiles` is nil. |
| `ErrorCode...` constants | Peen's own API error codes, typed as `aichteeteapee.ErrorCode`. |
| `feedItemFrame` | The single renderer for a stored feed row, used live and on replay. |
| `validateServerFrame` | Contract check for outgoing frames. Logs, never withholds. |
| `webSocketMessageFailureFor` | Error to `message.failed` mapping. |
| `missingRecordError` | Tells a missing session from a missing record. |
| `clientMessage` | Error text that is safe to send: `publicerror.Message`. |
| `inProcessUpgradeGate` | Refuses new WebSocket upgrades and waits for running ones before the hub closes. |
| `metricRoute` | Request to metric route label. |

## Files

| File | What is in it |
| --- | --- |
| `server.go` | `Dependencies`, `TurnRouter`, `SessionRegistry`, `Server`, `New`, `Serve`, `Stop`, hub and API handler setup. |
| `router.go` | The `serbewr` router, the global and REST middleware lists, the MCP and OpenAI routes. |
| `handler.go` | The in-process mux, `inProcessUpgradeGate`, `ServeListener`. |
| `middleware.go` | Request ID normalization, metrics, authentication, body limit, JSON body check, `Accept` negotiation, metric route labels. |
| `validation.go` | The OpenAPI request validator. |
| `responses.go`, `json.go` | Request and response error handlers, the shared error envelopes, `missingRecordError`, `clientMessage`, `writeAPIError`. |
| `constants.go`, `errorcodes.go`, `errors.go` | Paths, header names, client-facing messages, body limits, error codes, `ErrMissingDependency`. |
| `websocket.go` | Upgrade, session filters, `message.send` handling, completion and failure frames, failure mapping. |
| `turnsettings.go` | `outputSchema` and `timeoutSeconds` on a message, and their failure codes. |
| `feed.go` | `feedItemFrame`, `BroadcastFeedItems`, `ListSessionFeed`. |
| `framecontract.go` | `validateServerFrame`. |
| `handlers.go` | Messages, session details, cancel, events, notices. |
| `sessions.go`, `workspaces.go`, `agentspaces.go`, `models.go` | Open and list sessions, the system session, workspace roots, agent spaces, workers, reconfigure, decisions, models. |
| `durablereads.go`, `agentruns.go`, `jobs.go` | Turns, compactions, model runs, snapshots, child agent runs, jobs and job signals. |
| `files.go`, `learned.go`, `mcp.go`, `cron.go` | Workspace files, learned files, session MCP status, cron jobs and runs. |
| `mcpserver.go`, `openai.go`, `longresponse.go` | The `/mcp/v1` and `/openai/v1` mounts and the write deadline helper. |
| `operational.go` | The probes. |
| `spa.go` | The embedded control surface handler. |
| `webgen.go` | `go:generate` directives for the web client's REST and WebSocket types. |
| `web/dist/` | The generated, committed control surface build that `spa.go` embeds. |
| `testruntime_test.go`, `testsessions_test.go`, `helpers_test.go` | Test doubles for `agent.API`, `SessionRegistry`, and `TurnRouter`, `newTestServer`, and envelope assertions. |
| other `*_test.go` | One file per source file or behavior. They call `inProcessHandler` or a real socket on `httptest`. `framecontract_test.go` renders every server frame type and checks it against `wsapi`. |

## Rules for changing it

- Read `.agents/rule-details/http-api.md` before touching anything here, `.agents/rule-details/security.md` for authentication, the protocol mounts, and untrusted input, `.agents/rule-details/web.md` and `generated-code.md` for `web/dist`, and `constants.md` for `constants.go` and `errorcodes.go`.
- Keep `newRouter` and `newInProcessHandler` in step. The package's tests only exercise the mux; `make test-api` exercises the `serbewr` router.
- The probes and the SPA are the only unauthenticated routes. The MCP and OpenAI routes carry `authenticate` inside their handlers, not in a route group, so a new protocol mount must wrap itself the same way.
- The routed session of a WebSocket message comes from the transport. Never let the decoded message body set `request.SessionID`.
- Never forward a client-supplied `clientID` or `X-Client-ID` to the hub. The hub would attach the connection to an existing client with that ID.
- Reserve the admission ticket on the hub's read loop before starting the goroutine, and release it on every path.
- Never send `err.Error()` to a client. Use a fixed message, `clientMessage`, or a sentinel whose text is written for the sender. Responses must not name workspace roots, agent spaces a caller was refused, or host paths.
- A REST operation that resolves a record inside a session answers a missing record through `missingRecordError`, and has a row in `notFoundRoutes` in `notfound_test.go`.
- Render feed rows only through `feedItemFrame`. A second renderer makes replay and live frames differ.
- `validateServerFrame` must not drop a frame. A new server frame type needs a schema in `api/asyncapi.yaml` and a case in `framecontract_test.go`, which fails when `agent.EventTypes()` has a type with no case.
- A new REST operation starts in `api/api.yml`. Run `make generate`, implement the method on `Server`, and add its path to `metricRoute` if it should have its own metric label.
- Do not edit `web/dist`. Change `web/` and run `make web-build`.
- Tests: `make test-unit` for the package, `make test-api` for HTTP and WebSocket wiring in the real image, `make test-browser` for the control surface. `make lint` must be clean.
