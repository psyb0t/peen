# docker

Package `docker` launches a session worker as a sibling container of the controller. It turns a launch document, an agent space, and the controller's host identity into one Engine API container create request, feeds the launch document to the container over stdin, starts it, relays its logs, and stops and removes it later. It also holds the small Engine API client those steps need. It does not decide which agent space a session gets, does not record worker generations, and does not speak the worker protocol: the supervisor does all three. It is not a general Docker client, and the read-only proxy a `docker: readonly` worker talks to lives in `dockerproxy`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/docker`.

Importers:

- `internal/pkg/services/control-core/controlcore.go` (imported as `dockerworker`) builds the launcher at startup in `newDockerLauncher`: `CurrentHostIdentityWithOverride`, `NewDaemonClient`, `SocketGID`, `ValidateFullAccessSocket`, then `New`. The launcher is registered with the supervisor under `worker.KindDocker`.
- `tests/dockerworker` drives `NewDaemonClient`, `BuildCreateRequest`, `ReadonlyProxySocketPath`, `SocketGID`, and `CurrentHostIdentityWithOverride` against a real daemon.

Dependencies inside Peen:

- `internal/pkg/worker` for `LaunchDocument`, `LaunchRequest`, `AgentSpace`, `Mount`, `Process`, `Descriptor`, the container name and label helpers (`ContainerName`, `ContainerLabels`, `OwnedBy`), and the image reference helpers (`ImageRepositoryOf`, `ImageDigestOf`).
- `internal/pkg/worker/dockerproxy` for the production `docker: readonly` proxy.
- `internal/pkg/worker/workerlog` for `Relay`, which writes container output into the controller's logger.

## How it works

### Building the request

`BuildCreateRequest(LaunchSpec)` is a pure function and the last boundary before the daemon sees anything.

1. `LaunchSpec.validate` checks the launch document, requires a Docker agent space, runs `AgentSpace.Validate` (which refuses reserved profile environment keys), runs `validateRuntimeEnvironment` on the controller-selected environment, requires an image, and validates the host identity.
2. `buildMounts` adds, in order: the workspace (writable), the configuration directory (read-only unless the document says writable), the learned directory when the document names one (after the configuration mount, so its own mode wins when it sits inside it), the session's own socket directory (writable), and the profile's extra mounts. Every path keeps its literal host path. Only `docker: full` adds the controller's Docker socket, mounted at `/var/run/docker.sock`, plus the socket's group. That branch refuses a socket GID of 0 or less and an empty socket path.
3. `environment` layers the profile's `Env`, then the runtime environment (which wins on a clash), then `HOME`, `USER`, and `LOGNAME`, then the Git identity variables, then `PEEN_CONFIG_DIR`, then the `PEEN_WORKER_*` bootstrap variables. `PEEN_WORKER_ALLOW_SUDO=true` is set only for `sudo: true`. `DOCKER_HOST` is set only for `docker: readonly` and points at the proxy socket.
4. The request always starts the container as `0:0`. The image entrypoint creates the host account from the bootstrap variables and drops to it. `NoNewPrivileges` is set unless the profile grants sudo. The command is always `worker`, the name is `peen-worker-<session>`, and the labels are exactly `peen.managed` and `peen.session`.

The image is `ImageOverride`, else the profile's image, else `ImageFallback`.

### Launching

`Launcher.Launch` runs these steps in order:

1. Build the create request. A `docker: readonly` space with no controller socket is refused with `worker.ErrDockerAuthorityUnavailable`.
2. Inspect the image, pulling it first when the daemon answers not found, and resolve the repository digest to record. A digest is recorded only when it belongs to the same repository as the reference. A local image with no repository digest records none.
3. Encode the launch document.
4. `clearStaleWorker`: if a container already holds the session's name, stop and remove it when its labels mark it as this session's worker. Anything else holding the name fails the launch and is left alone.
5. Start the read-only proxy for a `docker: readonly` space, before the container exists.
6. Create the container, attach to its stdin and write the launch document, start it, and inspect it.
7. Start the log relay on a goroutine with a context detached from the launch, and log the start.

A failure after the proxy started closes the proxy. A failure after the container was created calls `abandon`, which stops and removes the container through the same ownership-checked path and returns the original error.

### Stopping

`process.Stop` is serialized by a mutex and remembers only success: a failed stop can be retried, and a stop after a successful one returns nil without asking the daemon. It inspects the container, refuses unless `worker.OwnedBy` matches the session, stops it when running (10 second daemon timeout), inspects again to read the exit code, removes it, and then closes the read-only proxy. A container the daemon no longer knows, at the first inspect, the stop, or the remove, counts as stopped. The proxy is closed on the first attempt, even when that attempt failed, and never again. `process.Wait` does not block on the container: it waits for a `Stop` in progress and returns the exit code `Stop` read. When no exit code was read (no `Stop` yet, a failed stop, a container already gone, or a failed exit inspect) it returns `ErrExitStatusUnknown`, so the supervisor records an unknown status instead of exit code 0.

### The daemon client

`daemonClient` speaks Engine API `v1.43` over the controller's Unix socket with `net/http`. Ordinary calls use a client with a 30 second timeout. Image pulls and log follows use a second client with no timeout. `AttachStdin` dials the socket itself, sends an upgrade request by hand, expects `101`, writes the document, and half-closes the connection so the worker sees EOF. `assertSuccess` maps 404 to `commerr.ErrNotFound`, 401 and 403 to `commerr.ErrPermissionDenied`, and other failures to `commerr.ErrExecFailed`, and never puts the daemon's response body into an error. `PullImage` reads the whole progress stream and fails on an `error` entry inside it, reporting the reference and not the daemon's text.

`logDemultiplexer` unwraps the daemon's 8-byte framed log stream into one byte sequence and refuses a frame larger than 16 MiB.

### Concurrency

A `Launcher` holds no mutable state after `New`, so launches for different sessions run concurrently. The supervisor serializes launches and stops for one session. Each `process` serializes its stops with a mutex. One goroutine per worker relays logs until the stream ends.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Client` | The daemon surface the launcher calls: create, attach stdin, pull, stream logs, start, stop, remove, inspect container, inspect image. Tests fake it. |
| `NewDaemonClient(socketPath)` | The real `Client`. Refuses an empty path with `worker.ErrDockerAuthorityUnavailable`. |
| `CreateRequest` | One resolved container launch. `Entrypoint` is never set by `BuildCreateRequest`; it exists for `tests/dockerworker`. |
| `ContainerState`, `ImageIdentity` | What inspect calls return. `ImageIdentity.ID` is a local ID and is never recorded as a digest. |
| `LaunchSpec`, `BuildCreateRequest` | The inputs and the pure builder described above. |
| `Options`, `New`, `Launcher` | The `worker.Launcher` for `worker.KindDocker`. `New` validates the client, the identity, and the runtime environment at startup. |
| `ReadonlyProxy`, `ReadonlyProxyStarter` | The seam for the read-only proxy. Nil in `Options` uses `dockerproxy.Start`. |
| `ReadonlyProxySocketPath(document)` | `docker.sock` beside the worker socket in the session's socket directory. |
| `ValidateFullAccessSocket(spaces, gid)` | Startup check: refuses a `docker: full` space when the socket group is 0 or unreadable. |
| `SocketGID(path)` | The socket's owning group, or 0 when it cannot be read. |
| `HostIdentity` | The account every worker runs as. `Validate` refuses root, a missing username, negative IDs, and a relative home. |
| `CurrentHostIdentity`, `CurrentHostIdentityWithOverride` | Read the controller's account. The override takes `PEEN_HOST_USERNAME` and `PEEN_HOST_HOME` together for a controller whose UID has no passwd entry. |
| `process` (unexported) | The `worker.Process` for one container: `Describe`, `Stop`, `Wait`. |
| `validateRuntimeEnvironment`, `workerEnvironmentReserved` (unexported) | Refuse a controller-owned key in the runtime environment: every key `config.WorkerEnvironmentReserved` names, plus the account variables the entrypoint sets. A second check behind the allowlist in `internal/pkg/config/workerenvironment.go`. |
| `clearStaleWorker`, `abandon`, `startLogRelay`, `resolveImageDigest`, `inspectOrPull` (unexported) | The launch steps described above. |

## Files

| File | What is in it |
| --- | --- |
| `client.go` | Package comment, `Client`, `CreateRequest`, `ContainerState`, `ImageIdentity`. |
| `daemon.go` | `daemonClient`, the Engine API payload types, pull reference splitting, attach, `assertSuccess`, `SocketGID`. |
| `docker.go` | `Options`, `Launcher`, `Launch` and its steps, `process`, the proxy seam. |
| `launch.go` | `LaunchSpec`, `BuildCreateRequest`, mounts, environment, reserved keys, `ValidateFullAccessSocket`, `ReadonlyProxySocketPath`. |
| `identity.go` | `HostIdentity` and the functions that read it. |
| `logstream.go` | `logDemultiplexer`. |
| `createrequest_test.go`, `createrequestaccess_test.go`, `profileenvironment_test.go` | `BuildCreateRequest`: names, labels, mounts, identity, environment refusals, image precedence, Docker access, network, sudo. |
| `launch_test.go`, `launchreadonly_test.go`, `fakedaemon_test.go`, `helpers_test.go` | `Launch` and `Stop` against a fake `Client` and a fake proxy: ordering, stale containers, pulls, digests, abandon paths, ownership. |
| `daemon_test.go`, `daemon_attach_test.go`, `logstream_test.go` | The real client against a fake Engine API on a Unix socket, the attach status check, and the demultiplexer. |
| `identity_test.go` | The identity override. |
| `image_test.go` | Reads the repository's `Dockerfile` and `docker/entrypoint.sh` and runs the entrypoint as a non-root user, to hold the image to what the launcher assumes. |

## Rules for changing it

- Read `.agents/rule-details/security.md` and `.agents/rule-details/docker.md` first, and `.agents/rule-details/go.md` and `go-tests.md` for the code.
- The credential travels only in the launch document over stdin. Never put it in the command, the environment, a label, or a log line.
- Nothing in a `CreateRequest` may come from a client request or model output. Every input is operator configuration or the controller's own identity.
- A worker gets its own session socket directory, never the socket root, and never the state directory or the API token. It gets the Docker socket only for `docker: full`.
- Keep the container start user at `0:0` together with the entrypoint contract in `docker/entrypoint.sh`. The agent must never run as root, and `NoNewPrivileges` must stay set unless the profile grants sudo. `image_test.go` and `tests/dockerworker` hold that contract.
- `Stop` and `clearStaleWorker` act on a container only after `worker.OwnedBy` confirms both labels. Do not add a path that stops or removes by name or ID alone.
- A new controller-only setting goes into `workerEnvironmentReserved` in `internal/pkg/config/workerenvironment.go`. This package calls it through `config.WorkerEnvironmentReserved`, so both checks refuse the key.
- Never put the daemon's response body or pull error text into an error or a log line.
- `engineAPIVersion` is pinned and `daemon_test.go` spells the value out on purpose. Change both together.
- Tests: `make test-unit` runs this package without a daemon. `make test-docker-worker-source` runs `tests/dockerworker` against real Docker and is required after a change to the create request, the attach path, or the entrypoint contract.
