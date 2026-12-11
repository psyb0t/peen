# protocol

Package `protocol` is the private wire protocol between the controller and one session's worker. It carries newline-delimited JSON frames over one Unix socket per session: the worker registers with its credential, calls a closed set of durable operations, and receives commands such as `runTurn` and `cancel`. Both ends live here: the controller's `Listener`, `Controller`, and `Worker` handle, and the worker's `Dial`, `Connection`, `Store`, and `WorkflowBackend`. It does not launch workers, decide who may connect (the supervisor's `Registrar` does), or run turns. It is not a public API, and the frames carry no protocol version.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/protocol`.

Importers:

- `internal/pkg/worker/supervisor` opens a `Listener` for each launch, implements `Registrar`, and hands out `*Worker`.
- `internal/pkg/worker/run` is the worker side: it calls `Dial`, uses `Connection.Store` as its `session.Storage` and `Connection.Workflows` as its workflow backend, and implements `Handler` for commands.
- `internal/pkg/control/turns.go` and `internal/pkg/services/control-core/resumecrashed.go` drive a session's `*Worker`.

Inside Peen it depends on `internal/pkg/worker` (launch document, credential, generation states), `internal/pkg/session` (the store it proxies and its input and result types), `internal/pkg/db` and `internal/pkg/db/models` (workflow storage and row types), `internal/pkg/metrics` (worker report ingest), `internal/pkg/contentblob`, `internal/pkg/harness`, and `internal/pkg/publicerror` (error mapping). The workflow half uses `github.com/psyb0t/go-workflows`.

## How it works

### Frames and the connection

A `Frame` has a `kind`, an `id`, a `method`, a `payload`, and an `error`. The kinds are `hello`, `helloAck`, `call`, `result`, `command`, and `commandResult`. A worker sends calls and the controller answers with results. The controller sends commands and the worker answers with command results.

`Conn` multiplexes both directions on one socket:

- `Send` marshals a frame, refuses one over `maxFrameBytes` (32 MiB) with `errFrameTooLarge` before writing anything, and writes it plus a newline under `writeMutex`.
- `Receive` reads one line and decodes it. It checks `maxFrameBytes` against what has arrived so far, without the newline, the same bytes `Send` measures, and closes the connection once a frame passes it, because the stream is no longer at a frame boundary.
- `Call` registers a one-slot channel under a fresh UUID in `pending`, sends the request, and waits for the answer, the connection closing (`commerr.ErrFetchFailed`), or the caller's context.
- `Serve` is the read loop. It closes the connection when its context ends and returns `nil` on a clean close.
- `dispatch` completes a waiter inline for an answer frame and starts one goroutine per inbound `call` or `command`, so a slow durable write cannot delay a cancellation frame behind it. A second `hello` is answered with a conflict.
- `answer` runs the `Handler`, turns a handler panic into a failed result, and sends the answer. When the answer is too large for one frame it sends an error for that one call and keeps the connection. Any other send failure closes the connection.

### Registration

1. The supervisor calls `Listen`. It creates the socket directory with mode `0700`, removes a stale socket file, listens, and sets the socket to `0600`.
2. `Listener.Serve` accepts connections and runs `serveConnection` for each on its own goroutine.
3. `register` reads the first frame within `helloTimeout` (30 seconds), then lifts the deadline. At most `maxPendingRegistrations` (4) connections may wait for their hello at once. `Serve` closes any connection past that at once. It must be a `hello` whose session ID equals the listener's. Then `Registrar.AcceptWorker` verifies the generation and the credential hash and returns the `HelloAck`.
4. `accept` builds a `Controller` for that session and generation, binds workflow storage when the listener has it, creates the metrics ingest, refuses the registration when the listener already holds a live worker or is registering one, sets the connection's handler, sends the `helloAck`, and only then installs the `Worker`, so `Connected` never returns a worker that has not been acked. A failed ack gives the slot back and closes the connection and the metrics ingest.
5. `Registrar.WorkerConnected` is called after the ack is sent. It is the supervisor's readiness signal.
6. `conn.Serve` runs until the worker disconnects. `disconnect` then clears the installed worker, closes the metrics ingest, and calls `WorkerDisconnected` when the registrar implements it.

A refused registration is answered with a `helloAck` frame that carries an error, so the worker exits with a reason. On the worker side `Dial` validates the launch document, connects, sends the `hello` with the credential, and turns any refusal into `ErrWorkerRejected`. The credential crosses the socket once, in that frame.

### Durable calls

`Controller.HandleCall` is the controller's dispatch. `workflow.backend` and `execution.store` have their own handlers. Every other method goes through the per-area tables (`handleSessionCall`, `handleTurnCall`, `handleModelCall`, `handleJobCall`, `handleAgentRunCall`, `handleAgentRunRecoveryCall`, `handleRecordCall`, `handleContentBlobCall`). An unknown method is refused with `commerr.ErrNotImplemented`.

Every request envelope carries a session ID, and `assertSession` refuses one that differs from the connection's session. The generic helpers `callSession`, `callChild`, `callOptions`, `callChildOptions`, `callInput`, `callChildInput`, `callNestedInput`, `callNestedRead`, `callNestedWrite`, and `callHash` decode, check the session, and forward to `session.Store`, so a new method cannot skip the check.

Ownership checks beyond the session:

- `turn.acquire` and the deferred turn admission overwrite `WorkerGenerationID` with the connection's generation.
- `turn.recordWorkerGeneration`, `agentRun.create`, `agentRun.claim`, and `agentRun.prepareRecovery` refuse any generation but the connection's. The two recovery methods also require the generation to be `starting` or `ready`.
- Child-writing agent run methods run under `session.WithAgentRunOwner` with the connection's generation.
- `turn.endRunning` accepts only the cancelled, timeout, and failed turn ends, so a worker cannot store an arbitrary terminal frame.
- `execution.store` and `workflow.backend` calls require the generation to be active and to be the session's current generation (`requireCurrentWorkflowWorker`). Activity and lease operations also require the generation named in the request to be the connection's.
- `metrics.report` and `metrics.query` go through the connection's `metrics.WorkerIngest`, which stamps the authenticated session and generation.

### The worker's store

`Store` implements `session.Storage`, `session.ExecutionStorage`, `session.ExecutionAgentControls`, and `session.ChildExecutionInboxStorage` by sending one call per method. Operations that belong to the control plane (`OpenWorkspace`, the `Recover*` methods, `CreateWorkerGeneration`, `UpdateWorkerGenerationState`) return `commerr.ErrPermissionDenied` locally.

The turn lease and its cancellation live in the worker's memory, in `Store.active` under `activeMutex`, keyed by session:

- `AcquireTurn`, `AcquireDeferredExecutionTurn`, and `RestoreExecutionTurn` record the lease with `rememberTurnLease`, which cancels a previous different lease's callback.
- `RegisterCancellation` attaches a cancel function to the current lease and fires it at once when a cancellation already arrived.
- `Cancel` records the request on the controller and then cancels locally. `RequestLocalCancellation` and `RequestLocalTurnCancellation` cancel without a durable write, for the `cancel` and `cancelTurn` commands. The turn-scoped form leaves a replacement turn untouched.
- `FinalizeTurn` drops the local lease whether or not the call succeeded. `ReleaseTurn` drops it and then waits up to 10 seconds for the controller to release its own.

### Errors across the socket

`NewError` turns a Go error into an `Error` with a `Code` and a message. `Error.Unwrap` rebuilds an error on the far side that still matches with `errors.Is`. `detailedFailures` is checked before `sentinels`, so a specific refusal such as `session.ErrTurnTimeout` comes back matching both its own sentinel and its `commerr` class. An unknown skill travels with its sender-facing message. The two turn limit codes are marked `public` and carry `publicerror.Message` text without the wrap chain.

### Workflows

`WorkflowBackend` implements the go-workflows `backend.Backend` on the worker by sending `workflow.backend` calls. It encodes payloads through a `contentblob` converter, so a long string is stored once and referenced by hash from history events. Retention and statistics are refused locally.

`workflowController` serves those calls on the controller against storage bound to the worker's generation (`Controller.BindWorkflows`):

- The only queue a worker may use is its session ID. The SDK's system queue is tolerated in a queue list but never polled.
- A workflow instance ID is `<session ID>/<execution ID>` (`WorkflowInstanceID`). `instance` checks it for the instance and every parent, up to 128 levels, and `ownedInstance` also checks that the stored instance's queue is the session's.
- `workflowEvent` decodes a history event strictly before its attributes reach the backend: a non-nil UUID ID, a timestamp, non-negative sequence IDs, and object attributes that deserialize for the event type.
- Task claims (`getWorkflowTask`, `getActivityTask`) end with the connection or with the worker's `releaseClaims` call, whichever comes first, so a claim cannot wake and lock a task after the worker stopped polling.
- History is returned in pages of at most `workflowHistoryPageBytes` (8 MiB) of encoded events, always at least one event, and the worker reads until `More` is false.

### Concurrency and lifecycle

- One `Listener` serves one launch of one session. The supervisor opens a new one for each generation and closes it when the generation ends. `Listener.Close` stops accepting, disconnects the live worker, and removes the socket file.
- `Conn.pending` is guarded by `pendingMutex`, writes by `writeMutex`, and close by a `sync.Once`.
- `Listener.connected` is guarded by `Listener.mutex`. `Connected` reports a worker only while its connection is open.
- The protocol writes nothing durable itself. Every durable effect is a `session.Store` or workflow storage call on the controller.

## Main types and functions

| Name | Side | What it is |
| --- | --- | --- |
| `Frame`, `Kind`, `Command`, `Method` | both | The envelope and its closed sets of kinds, commands, and methods. |
| `Conn`, `NewConn`, `Handler` | both | The multiplexed connection and what answers inbound frames. |
| `Error`, `Code`, `NewError`, `Error.Unwrap` | both | Errors as they cross the socket. |
| `ErrWorkerRejected` | worker | A refused registration. The worker must exit, not retry. |
| `Hello`, `HelloAck` | both | Registration payloads. |
| `RunTurn`, `TurnOrigin`, `TurnResult`, `CancelResult`, `CancelTurn`, `CancelAgentRun`, `SignalJob`, `SignalJobResult`, `Ack`, `BoolResult`, `AgentRunCancellationResult` | both | Command and result payloads. |
| `SessionRequest`, `ChildRequest`, `OptionsRequest`, `ChildOptionsRequest`, `InputRequest`, `ChildInputRequest`, `NestedChildInputRequest`, `NestedChildRequest`, `LeaseRequest`, `LeaseInputRequest`, `CheckpointRequest`, `EndTurnRequest`, `RecordTurnWorkerRequest`, `SnapshotRequest`, `HashRequest`, `ContentBlobsRequest`, `ContentBlobHashesRequest`, `CreateOrResumeRequest` | both | The call envelopes. |
| `Listener`, `Listen`, `ListenerOption`, `WithMetrics`, `WithAllSessionMetrics`, `WithWorkflowStorage` | controller | One session's socket and its options. |
| `Registrar` | controller | `AcceptWorker` and `WorkerConnected`, implemented by the supervisor. `WorkerDisconnected` is optional. |
| `Worker` | controller | The registered worker: `RunTurn`, `Cancel`, `CancelTurn`, `CancelAgentRun`, `SignalJob`, `Shutdown`, `Done`, `Disconnect`. |
| `Controller`, `NewController`, `BindWorkflows` | controller | Answers one worker's calls for one session and generation. |
| `workflowController` | controller | Serves `workflow.backend` with the session and queue checks. |
| `Dial`, `Connection` | worker | Connect and register, then `Store`, `Workflows`, `Serve`, `Close`, `Done`. |
| `Store`, `NewStore` | worker | The durable surface over the connection, with the local lease and cancellation. |
| `WorkflowBackend`, `NewWorkflowBackend`, `ReleaseClaims` | worker | The go-workflows backend over the connection. |
| `WorkflowInstanceID` | both | `<session ID>/<execution ID>`. |
| `executionRequest`, `executionOperation` | both | The one envelope and operation set behind `execution.store`. |
| `workflowRequest`, `workflowOperation`, `workflowEvent`, `workflowTask`, `workflowActivity`, `workflowHistoryPage` | both | The envelope, operations, and wire types behind `workflow.backend`. |

## Files

| File | What is in it |
| --- | --- |
| `frames.go` | Package comment, `Kind`, `Command`, `Frame`, registration and command payloads. |
| `methods.go` | The `Method` constants and the call envelopes. |
| `conn.go` | `Conn`, `Handler`, the frame limit, the read loop, and dispatch. |
| `errors.go` | `Code`, `Error`, the sentinel and detailed failure tables, `NewError`, `Unwrap`. |
| `listener.go` | `Listener`, `Registrar`, registration, and the controller's `Worker` commands. |
| `turncancel.go` | `Worker.CancelTurn` and `Store.RequestLocalTurnCancellation`. |
| `dialer.go` | `Dial`, the worker's registration, `Connection`. |
| `controller.go` | `Controller`, the dispatch tables, the session and ownership checks, the generic call helpers. |
| `store.go` | `Store`: one method per durable operation, the local lease map, `call` and `callVoid`. |
| `turnlease.go` | `Store.rememberTurnLease`. |
| `executiontypes.go` | `execution.store` operations and `executionRequest`. |
| `executionstore.go`, `executionseal.go` | The worker's execution, activity, and completion seal calls. |
| `executioncontroller.go` | The controller's `execution.store` entry, the current-generation check, record and activity dispatch. |
| `executionturn.go`, `deferredturn.go` | Execution turn lease restore and reads, and deferred turn admission, both sides. |
| `executioninbox.go`, `executiondeferred.go` | Execution inbox accept, deliver, list, and defer, both sides. |
| `executionagentcontrol.go`, `executionagentresolution.go` | Resume and resolve an execution from an activity, both sides. |
| `workflowtypes.go` | `workflow.backend` operations, `workflowRequest`, wire task types and their conversions. |
| `workflowevent.go` | `workflowEvent` and its strict decoding. |
| `workflowbackend.go`, `workflowconnection.go` | The worker's `WorkflowBackend` and `Connection.Workflows`. |
| `workflowcontroller.go` | `BindWorkflows`, `workflowController`, queue and instance ownership, history paging. A multi-page history read loads storage once: the controller keeps the unserved tail for the next page of the same read. |
| `controller_test.go`, `store_test.go`, `errors_test.go`, `turncancel_test.go`, `turnend_test.go`, `metricsquery_test.go`, `metricsreport_test.go` | The session guard on published methods, wire shapes of store calls, local lease and cancellation, error round trips, turn end validation, and metrics identity. They hold the shared fixtures `newControllerFixture` and `newStoreHarness`. |
| `execution*_test.go`, `deferredturn_test.go` | Execution, activity, inbox, deferred turn, and turn lease operations over a real store through an in-memory pipe, including forged session and generation refusals and the replaced-worker refusal. |
| `workflow*_test.go`, `contentblob_test.go` | A native go-workflows worker over the protocol, cross-session and queue refusals, released claims, event decoding, history paging, content blobs, and the oversized answer. `workflowbackend_test.go` holds `newWorkflowRPCFixture`. |

## Rules for changing it

- Read [`.agents/rule-details/security.md`](../../../../.agents/rule-details/security.md) first. This package is the boundary between a session's worker and every other session's data, and a Docker worker is on the untrusted side of it.
- Every call checks the session. Add a method through one of the `call*` helpers, or call `assertSession` yourself before touching the store, and add the method to `TestControllerRefusesAnotherSessionOnEveryPublishedRead` or an equivalent test.
- The method set is closed. A method the controller does not publish is refused, and nothing here may become a generic query or a pass-through to SQL.
- Never trust an identity field in a payload. Overwrite it with the connection's generation, as `acquireTurn` and `createAgentRun` do, or refuse a mismatch.
- A worker may not send commands. `Controller.HandleCommand` refuses all of them.
- The controller refuses any operation that belongs to the control plane, and `Store` also refuses it locally. Keep both.
- The credential appears only in the `hello` frame. Never log a `Hello` or put the credential in an error. `Error.Message` crosses to the worker, so keep internal detail the worker must not see out of errors returned to it.
- Keep `maxFrameBytes` on both `Send` and `Receive`. A result that can grow without bound needs paging, as workflow history has, not a larger frame.
- The socket directory is `0700` and the socket `0600`. A Docker worker mounts its own session directory and nothing above it.
- A new failure that the far side must recognise gets a `Code`, an entry in `detailedFailures` or `sentinels`, and a case in `errors_test.go`. `detailedFailures` is matched first.
- Wire names are camelCase, see [`.agents/rule-details/naming.md`](../../../../.agents/rule-details/naming.md). The `session` option and input structs without JSON tags cross the socket under their Go field names, and `store_test.go` pins that. `workflowEvent` keeps the field tags of the go-workflows history format, which that library owns and persists, so do not rename them.
- Workflow queues and instance IDs carry the session ID. Do not accept a queue or instance the session checks did not see.
- [`.agents/rule-details/go.md`](../../../../.agents/rule-details/go.md) and [`.agents/rule-details/go-tests.md`](../../../../.agents/rule-details/go-tests.md) apply. `make test-unit` runs this package's tests against a temporary SQLite database and in-memory pipes. `internal/pkg/worker/supervisor` tests cover registration over a real socket. `make lint` must be clean.
