# dockerproxy

Package `dockerproxy` is the read-only Docker Engine API proxy behind the `docker: readonly` grant. The controller runs one `Server` per worker on a Unix socket inside that session's own socket directory. The server forwards a fixed allowlist of `GET` and `HEAD` endpoints to the controller's own daemon socket, redacts environment values in container and image inspect output, and answers everything else with 403 before it reaches the daemon. It is not a general reverse proxy, it does not authenticate callers (the socket's location and mode do that), and it does not hide anything but environment values: a worker with this grant can still list and inspect every container, image, network, and volume on the host, read resource stats, and follow the daemon's event stream.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/dockerproxy`.

Importers:

- `internal/pkg/worker/docker/docker.go` calls `Start` from `startDockerProxy`, the production `ReadonlyProxyStarter`, and holds the `Server` through its `ReadonlyProxy` interface (`Close`).
- `tests/dockerworker` starts a proxy against a real daemon and reads `RefusalPrefix` and `RedactedValue`.

It imports no other Peen package. It uses `github.com/psyb0t/aichteeteapee` for header names, `ctxerrors`, and `ctxscope` for logging.

## How it works

### Lifecycle

`Start(ctx, socketPath, upstreamSocketPath)`:

1. Requires both paths to be absolute.
2. Removes any file already at `socketPath`. The path belongs to one session, and a socket file outlives the process that made it.
3. Listens on the Unix socket and sets its mode to `0600`. A failed `chmod` closes the listener and fails the start.
4. Builds a base context detached from `ctx` (`context.WithoutCancel`) with its own cancel. Every request context derives from it, so `ctx` only supplies logging scope.
5. Starts `http.Server.Serve` on a goroutine that recovers and logs a panic.

`Close` runs once (`sync.Once`) and returns the first result to later callers. It cancels the base context, which ends the upstream half of any open stream, closes the HTTP server and its connections, waits for the serve goroutine, closes idle upstream connections, and removes the socket file.

### One request

1. `refusalReason` runs the checks in this order: the method must be `GET` or `HEAD`; `URL.RawPath` must be empty (no encoded slash or other non-canonical escape); the path must be clean (no `.`, `..`, empty segment, or trailing slash); no `Upgrade` header and no `upgrade` token in `Connection`; and `classify` must not return `accessRefused`.
2. A refused request gets `403` with a Docker-style JSON error body whose message starts with `RefusalPrefix`. Nothing is sent to the daemon.
3. An allowed request goes through `httputil.ReverseProxy`. `Rewrite` points it at the daemon and removes `Accept-Encoding`. The transport dials the daemon socket per request, has compression disabled, and has no response timeout. The listener holds at most 64 live connections (`maxConnections`), so one worker cannot take the controller's descriptors, and the server closes a keep-alive connection that stays idle for two minutes (`idleTimeout`). The proxy flushes after every write so events arrive as the daemon sends them.
4. `ModifyResponse` is `redactResponse`. For a `200` answer to a `GET` whose path classifies as `accessRedactEnv`, it reads the whole body (limit 16 MiB), rewrites it with `redactInspectEnv`, and fixes `Content-Length`. A body that is too large or cannot be decoded fails the request.
5. `handleUpstreamError` answers `502` with a fixed message. The cause is logged on the controller, not sent to the worker. When the request context has already ended it writes nothing.

### The allowlist

`classify` strips one optional leading API version segment (`v<digits>.<digits>`) and matches what is left:

| Path | Access |
| --- | --- |
| `/_ping`, `/version`, `/info`, `/events`, `/networks`, `/volumes` | forward |
| `/system/df`, `/containers/json`, `/images/json` | forward |
| `/networks/{id}`, `/volumes/{name}` | forward |
| `/containers/{id}/stats` | forward |
| `/containers/{id}/json` | forward, redact environment |
| `/images/{name}/json`, where the name may contain slashes | forward, redact environment |
| anything else | refused |

### Redaction

`redactInspectEnv` decodes the inspect document as a map of raw JSON, rewrites `Config.Env` and `ContainerConfig.Env`, and re-encodes without HTML escaping. Each `NAME=value` entry becomes `NAME=<redacted>`; an entry with no `=` is kept. Every other field is carried over as raw JSON, so large numbers and unknown fields survive. Key order and whitespace may change. A document that is not an object, or whose `Config`, `ContainerConfig`, or `Env` has the wrong type, is an error, which fails the request.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Start` | Starts a proxy and returns its `Server`. |
| `Server.Close` | Stops the proxy and removes the socket. Safe to call more than once. |
| `Server.SocketPath` | The socket the proxy listens on. |
| `RedactedValue` | `<redacted>`, the replacement for every environment value. |
| `RefusalPrefix` | The start of every refusal message. |
| `refusalReason` (unexported) | The ordered request checks. Returns an empty string for a request to forward. |
| `classify`, `classifyOne`, `classifyPair`, `classifyLong`, `isAPIVersion` (unexported) | The path allowlist. |
| `isUncleanPath`, `requestsUpgrade` (unexported) | The canonical-path and upgrade checks. |
| `redactResponse`, `needsRedaction` (unexported) | The `ModifyResponse` hook and its condition. |
| `redactInspectEnv`, `redactConfigEnv`, `redactEnvironmentEntry`, `encodeJSON` (unexported) | The inspect rewrite. |
| `handleUpstreamError`, `writeError`, `errorBody` (unexported) | Error answers in the Engine API's `{"message": ...}` shape. |
| `newUpstreamTransport` (unexported) | The per-request Unix socket transport to the daemon. |

## Files

| File | What is in it |
| --- | --- |
| `dockerproxy.go` | Package comment, `Server`, `Start`, `Close`, the handler, `redactResponse`, error answers, the upstream transport. |
| `allowlist.go` | `refusalReason`, the path checks, `classify` and its helpers, the refusal reason strings. |
| `redact.go` | `redactInspectEnv` and its helpers. |
| `constants.go` | Socket mode, timeouts, the inspect body limit, `RedactedValue`, `RefusalPrefix`, the upstream failure message. |
| `dockerproxy_test.go` | The proxy end to end against a fake daemon on a Unix socket: every allowed path with and without a version prefix, every refusal with proof nothing reached the daemon, redaction, fail-closed inspect, `502` on a missing daemon, event streaming, `Close`, socket mode, stale socket replacement, relative path refusal. |
| `allowlist_test.go`, `redact_test.go` | Table tests for `classify`, `requestsUpgrade`, and `redactInspectEnv`, including malformed documents. |

## Rules for changing it

- Read `.agents/rule-details/security.md` first. It says: "Widening the allowlist is a security change with a test for each endpoint." Add the path to `TestProxyForwardsAllowedReads` and `TestClassify`, and add its neighbors to the refusal table.
- The default is refusal. A daemon endpoint that is not listed stays closed, so never match by prefix or by "anything under `/containers/{id}`".
- Keep the check order in `refusalReason`: the path checks run before the allowlist so a path that only reaches an allowed endpoint after decoding or cleaning is refused, not matched.
- Never forward a method other than `GET` and `HEAD`, and never forward a connection upgrade. A hijacked connection would let the worker write to the daemon past every check.
- Redaction fails closed. An inspect body the proxy cannot decode must fail the request, never pass through. If the daemon gains another place that carries environment values, add its key to `redactInspectEnv` with a test.
- Keep the daemon's error detail out of responses. The worker sees only `upstreamFailureMessage`.
- The socket must stay inside the session's own socket directory and at mode `0600`. The package comment and the capability warning in `internal/pkg/worker/agentspace.go` (`warningDockerReadonly`) describe what a worker can still learn; change them together with the allowlist.
- Tests: `make test-unit` runs this package without Docker. `make test-docker-worker-source` runs `tests/dockerworker`, which probes `docker: readonly` against a real daemon.
