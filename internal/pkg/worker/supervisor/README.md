# supervisor

Package `supervisor` owns the lifecycle of one controller's session workers. It is the only place a worker is created: it picks the agent space from the session row and the deployment's allowed set, writes the worker generation row before anything launches, mints the one-time credential, opens the session's private socket, asks a launcher to start the process or container, waits for the worker to register with that credential, and later stops it or settles it after its connection dies. It does not start processes or containers itself (the `controlspace` and `docker` launchers do), does not define the wire protocol (`protocol` does), and does not decide whether a workspace may be opened (`internal/pkg/control` does).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/supervisor`.

Importers:

- `internal/pkg/services/control-core/controlcore.go` builds the supervisor in `newWorkerSupervisor` and calls `StopAll` at shutdown. `resumecrashed.go` in the same package calls `EnsureSessionWorker` through an interface.
- `internal/pkg/control` holds it as `Registry.workers`: `turns.go` calls `EnsureSessionWorker` and `Current`, `turncancel.go` calls `Current`, and `agentspaces.go` calls `Stop` after a session's agent space changes.
- Tests in `internal/pkg/control` and `internal/pkg/services/control-api` build one for their fixtures.

Dependencies inside Peen:

- `internal/pkg/session` for the store (session rows, generation rows, turn recovery, execution pausing) and the per-session `AdmissionGate`.
- `internal/pkg/worker` for agent spaces, launchers, the credential, the launch document, socket paths, and generation states.
- `internal/pkg/worker/protocol` for `Listen`, `Listener`, `Worker`, `Hello`, and `HelloAck`. The supervisor is the listener's `Registrar` and its disconnect observer.
- `internal/pkg/db` for the workflow storage it lends each listener, `internal/pkg/metrics` for worker start and exit observations, and `internal/pkg/harness` for `SystemAgentName`.

## How it works

### Ensuring a worker

`Ensure` (and `EnsureSessionWorker`, the same call with positional arguments):

1. Takes the session's lifecycle gate, so one launch, stop, or disconnect cleanup runs per session at a time.
2. Returns the live worker when the session's listener has a connected one.
3. Calls `settleDisconnectedWorker` to reap a held worker whose connection has ended.
4. `agentSpaceFor` loads the session row. A session whose root agent is the system agent runs in the `control` space, and only when `Options.SystemAgent` is set; the caller's agent space name is ignored for it. Any other session goes through `AgentSpaceSet.Select`, which refuses a name the deployment does not offer.
5. `launcherFor` picks the launcher for the space's kind. A Docker space with no Docker launcher fails with `worker.ErrDockerAuthorityUnavailable`. There is no fallback to another space.
6. `launch` runs the steps below.

### Launching

1. `recordGeneration` mints a credential, writes the generation row in state `requested` with the credential's SHA-256 hash, and builds the launch document. A system session's document also carries the real configuration and state directories.
2. The `supervised` entry is put in the session map.
3. `start` opens the listener on the session's socket and serves it on a goroutine with a detached context, marks the generation `starting`, calls the launcher, records the process ID or the container ID and image digest, and waits in `awaitRegistration`.
4. `awaitRegistration` waits for `ready`, the ready timeout (60 seconds by default), or the context. It then requires the listener to still have the connection and marks the generation `ready`.
5. On any failure, `abandon` removes the entry, stops the process with a detached context bounded by the stop timeout, closes the listener, and marks the generation `failed` with the cause.

### Registration

The listener calls `AcceptWorker` with the worker's hello. It loads the generation by session and generation ID, refuses a generation in a terminal state, compares the credential against the stored hash in constant time (`Credential.Matches`), and answers with the session's workspace and the generation's agent space. After the listener has installed the connection it calls `WorkerConnected`, which closes `ready` when the generation is the one this supervisor holds for that session.

### Stopping

`Stop` takes the lifecycle gate, removes the entry, and calls `stopHeld`: mark the generation `stopping`, send the worker the `shutdown` command, stop the process through its launcher, record the exit code, close the listener, and mark the generation `stopped`. The whole stop is bounded by the stop timeout (20 seconds by default). `StopAll` stops every session and returns the first error after trying them all.

### A lost connection

The listener calls `WorkerDisconnected` when a registered connection ends. With a detached context bounded by the stop timeout, it takes the lifecycle gate and calls `settleDisconnectedWorker` for that generation. Settling does nothing when the entry is gone (a deliberate `Stop` removed it), belongs to another generation, or is still connected. Otherwise it stops the process, records its exit, closes the listener, ends the turns the worker held (`RecoverWorkerTurns`), pauses the session's unfinished executions unless `ResumeAfterCrash` is set, marks the generation `failed` with `worker connection ended`, and removes the entry. When the generation was still held and `ResumeAfterCrash` is set, `resumeAfterDisconnect` then starts a replacement worker if the session has unfinished executions.

### Concurrency and persistence

- `Supervisor.mutex` guards the session map only. The per-session `AdmissionGate` serializes `Ensure`, `Stop`, and `WorkerDisconnected` for one session.
- `Current` and `WorkerConnected` do not take the gate.
- All durable state is the generation row in SQLite, written through `session.Store`. The supervisor keeps no file of its own. The raw credential exists only in memory and in the launch document.
- Nothing here runs at startup. Generations a previous controller left behind are not touched until their session launches again.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Options`, `New` | Dependencies and settings. `New` requires the store, the agent space set, the socket root, and the configuration directory, validates the socket root's length, and fills in the timeouts. |
| `Supervisor` | Holds one `supervised` entry per session with a worker. |
| `EnsureRequest`, `Ensure`, `EnsureSessionWorker` | Return the session's registered worker, launching one when needed. |
| `Current` | The session's live worker without launching one. |
| `Stop`, `StopAll` | End one or every worker and record the transition. |
| `AcceptWorker`, `WorkerConnected` | The `protocol.Registrar` methods. |
| `WorkerDisconnected` | Called by the listener when a registered connection ends. |
| `AgentSpaces` | The deployment's agent space set, for reporting. |
| `supervised` (unexported) | One session's generation ID, listener, process, `ready` channel, and agent space. |
| `agentSpaceFor`, `launcherFor`, `recordGeneration`, `start`, `awaitRegistration`, `abandon` (unexported) | The launch steps. |
| `settleDisconnectedWorker`, `reapDisconnectedWorker`, `releaseDisconnectedWork`, `resumeAfterDisconnect` (unexported) | Cleanup and recovery after a lost connection. |

## Files

| File | What is in it |
| --- | --- |
| `supervisor.go` | Package comment, `Options`, `Supervisor`, `Ensure`, the launch path, registration, `Stop`, `StopAll`, exit recording, metrics observations. |
| `recovery.go` | `WorkerDisconnected` and the settle, reap, release, and resume steps. |
| `supervisor_test.go` | A real store and a real socket with a fake launcher and an in-process fake worker: generation states, worker reuse, refusals of an unoffered or unlaunchable agent space, a worker that never registers, forged launch documents, the worker's confinement to its own session and generation, and stop. |
| `recovery_test.go` | A disconnected worker is recorded and replaced, and its unfinished work is paused or resumed by setting. |
| `systemagent_test.go` | The system session runs in `control` with its launch paths only when the setting is on, and an ordinary session gets no system launch. |

## Rules for changing it

- Read `.agents/rule-details/security.md` first, and `.agents/rule-details/go.md` and `go-tests.md` for the code.
- Every worker goes through `Ensure`. Do not add a second path that launches one, and do not launch before the generation row exists.
- The agent space is decided here from the session row on every launch. The system agent rule in `agentSpaceFor` is a security boundary: only a session whose stored root agent is the system agent gets the `control` space beside a Docker daemon, and only with `Options.SystemAgent`. `systemagent_test.go` holds it, and `security.md` names that file.
- Never fall back from a Docker space to `control` when the launcher is missing.
- Store only the credential's hash. Keep the comparison in `Credential.Matches`. Never log the launch document without `Redacted`, and never put the credential in `FailureDetail`.
- `EnsureSessionWorker` takes the workspace and agent space as arguments and trusts them. Callers must pass the stored session's values, as `internal/pkg/control/turns.go` does, never a client's.
- Take the lifecycle gate in anything that launches, stops, or settles a session's worker. `WorkerDisconnected` must release it before `resumeAfterDisconnect`, because `Ensure` takes it again.
- Cleanup after a failure uses `context.WithoutCancel` with the stop timeout, because the context that failed is often already cancelled.
- The tests do not call `t.Parallel`: `db.Open` installs process-global repositories.
- Tests: `make test-unit` runs this package. `make test-api` exercises it through production wiring with the real image.
