# control-api

`control-api` (Go package `controlapi`) is the Servicepack service that serves the controller's network surface: the REST API, the global WebSocket hub, the optional OpenAI and MCP entry points, and the metrics endpoint. It serves the state that `control-core` opened and creates no durable state of its own. It holds no handlers: those are in `internal/pkg/http/server`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/services/control-api`.

Only the generated `internal/pkg/services/services.gen.go` imports it, to register `controlapi.New` under `control-api`.

It depends on:

- `internal/pkg/control` for the `Core` it serves, the `Handoff` it waits on, the in-process endpoint, the conversation runner, and `DialableAddress`.
- `internal/pkg/http/server` for the HTTP and WebSocket server.
- `internal/pkg/metrics` for the metrics server.
- `internal/pkg/openaicompat` and `internal/pkg/mcpserver` for the two optional protocols.
- `internal/pkg/session` for the feed item type.

## How it works

`Run` does this, in order:

1. Sets the `service` log scope and waits for `control-core` through `handoff.Await`. With no published core it fails when the context ends.
2. Builds the HTTP server with `newControlServer`. This creates the OpenAI handler when `PEEN_OPENAI_API` is on and the MCP control server when `PEEN_MCP_SERVER` is on. Each gets its own `control.Conversation` over the core's sessions, turns, and feed. A nil handler disables that protocol.
3. Registers the feed sink with `core.Feed.SetSink`, so every committed feed row is broadcast to WebSocket clients. Until this happens the pump reads rows but delivers them nowhere.
4. If an in-process listener is set on the shared `control.InProcessEndpoint`, serves the API on it and returns when serving ends. No TCP listener and no metrics listener are opened, and the service is marked ready before serving starts. `peen exec` uses this path.
5. Otherwise creates the metrics server, opens the metrics listener on `PEEN_METRICS_LISTEN_ADDRESS`, logs the addresses and whether a token is configured, and starts the readiness probe.
6. Serves the API and metrics together with `serveBoth`. When either server returns, the other is cancelled, and both results are joined.

Readiness: `Ready()` returns a channel that closes once the API answers a connection. `signalReadyWhenListening` dials the configured address every 20 ms until the service stops and closes the channel on the first successful dial. After 2 seconds without one it logs a warning once and keeps probing. A listen address without a host, such as `:8080`, is dialed on `127.0.0.1`.

`Dependencies()` returns `control-core`, so the service manager starts this service after `control-core` is ready.

`Stop` only logs. Serving ends when the `Run` context is cancelled.

The `ServiceContext` given to the HTTP server returns the `Run` context, so work the server starts on behalf of a request can outlive the request but not the service.

## Main types and functions

- `ServiceName`: `control-api`, from `control.APIServiceName`.
- `ControlAPI`: the service. `New()` builds it for the generated registration.
- `(*ControlAPI).Name`, `Dependencies`, `Ready`, `Run`, `Stop`: the service manager contract.
- `serviceDependencies`: the test seams, namely the handoff, the in-process endpoint, the `listen` function for the metrics listener, and the `dial` function for the readiness probe. `newControlAPI` fills a nil field with the production value.
- `newControlServer`: maps the core and its configuration onto `peenhttp.Dependencies`.
- `openAIHandler`, `mcpServer`: build the optional protocol handlers.
- `signalReadyWhenListening`, `serveInProcess`, `serveBoth`: readiness and the two serving modes.

## Files

| File | What is in it |
| --- | --- |
| `controlapi.go` | The service, the server wiring, the OpenAI handler, readiness, and serving. |
| `mcpserver.go` | The MCP control server wiring. |
| `controlapi_test.go` | Builds a real `control.Core` with a scripted model driver and checks the dependency edge, readiness, the session surface, a refused workspace, failure with no published core, and that in-process mode opens no network listener. The tests that open the store do not run in parallel. |

## Rules for changing it

- The service must not open SQLite, build a runtime, or create a session. It serves `control.Core` and nothing else.
- Never import a sibling service. Shared pieces go in `internal/pkg/control`. The test builds its own core for that reason.
- In-process mode must open no listener at all, metrics included. `TestControlAPIInProcessOpensNoNetworkListener` holds that.
- Readiness must mean that the endpoint answers. Clients that start a controller send a request as soon as it is reachable.
- `APIToken` is passed to the HTTP server and never logged. The log line records only whether one is configured. Read `.agents/rule-details/security.md`.
- A new HTTP dependency is wired in `newControlServer`. Read `.agents/rule-details/http-api.md` and `.agents/rule-details/go.md`.
- `make test-unit` runs this package's tests. `make test-api` checks the wiring in the production image.
