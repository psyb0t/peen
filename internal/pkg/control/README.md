# control

Package `control` is the controller's side of every session operation. It decides which host directories may become sessions (`WorkspacePolicy`), turns a requested workspace into the one durable session for it (`Registry`), routes an accepted message to that session's worker (`TurnRouter`), carries committed feed rows to live clients (`FeedPump`), runs one turn for controller-side callers and waits for its answer (`Conversation`), and serves the workspace file API. It also holds the small pieces the control services share: the `Core` handoff, the in-process listener, the state directory lock, and the cron and Telegram interfaces. It does not run the model loop, launch workers, speak HTTP, or write SQL. Those belong to `internal/pkg/agent`, `internal/pkg/worker`, `internal/pkg/http/server`, and `internal/pkg/session`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/control`.

Who imports it:

| Importer | What it uses |
| --- | --- |
| `internal/pkg/services/control-core` | Builds everything: `LockStateDirectory`, `NewWorkspacePolicy` with `WithProtectedDirectories`, `NewRegistry`, `NewFeedPump`, `NewTurnRouter`, `NewConversation` for cron and Telegram, then publishes a `Core` through the `Handoff`. |
| `internal/pkg/services/control-api` | Awaits the `Core`, registers the feed sink with `FeedPump.SetSink`, builds the `Conversation` for the OpenAI and MCP endpoints, reads `InProcessEndpoint`, and uses `DialableAddress`. |
| `internal/pkg/services/control-cron`, `control-telegram` | Await the `Core` through `SharedHandoff` and use the service name constants. |
| `internal/pkg/http/server` | Calls `Registry` and `TurnRouter` through its own dependency interfaces, and uses `WorkspaceFileService`, `CronReader`, `ErrWorkspacePathRefused`, and `ErrSystemSessionAgentSpace`. |
| `internal/pkg/openaicompat`, `internal/pkg/mcpserver`, `internal/pkg/cronscheduler`, `internal/pkg/telegrambot` | Run turns with `ConversationRequest` and `ConversationResult`. `mcpserver` also uses `WorkspaceFileService`, and the cron and Telegram packages use `CronNotification` and `CronNotifier`. |
| `internal/pkg/oneshot` | Sets the listener on `SharedInProcessEndpoint`. |
| `internal/pkg/control/client`, `cmd/benchdriver` | `DialableAddress`. |

What it depends on inside Peen: `session` (the store, the admission gate, feed types), `worker` and `worker/supervisor` (agent spaces, worker lifecycle), `worker/protocol` (the commands sent to a worker), `agent` (message types, event type names, `SessionToAPI`), `harness` (the system agent name, learned files), `workspacefs` (the rooted filesystem), `http/api` (generated response types), `db` and `db/models`, `config`, `metrics`, and `metricsstore`.

## How it works

### Opening a workspace

1. `Registry.Open` checks a named agent space against the deployment's `AgentSpaceSet`. An undefined name is refused before anything else.
2. `WorkspacePolicy.Resolve` makes the path absolute, refuses it early when it is lexically outside every root, resolves its symlinks, requires a directory, then checks the resolved path again: it must be a root or sit beneath one, and it must not expose a protected directory. A workspace may not equal, contain, or sit inside a state directory, and may not equal or contain a configuration directory. Neither refusal names a directory.
3. `session.Store.OpenWorkspace` returns the session for that canonical path or creates it. An empty agent space takes the existing session's space, or the default for a new one. A different space on an existing session fails with `session.AgentSpaceConflictError`.

`OpenSystemSession` is the only code that creates a session whose root agent is `harness.SystemAgentName`. It creates `SystemWorkspace` with mode `0700`, resolves it, and opens it in the `control` agent space without consulting the policy. It returns `commerr.ErrPermissionDenied` when `SystemWorkspace` is empty.

### Routing a message

`TurnRouter.RunReservedSessionMessage` runs these steps in order:

1. `ReserveSessionMessage` takes a ticket in the session's `session.AdmissionGate` line. Callers that hand the message to a goroutine reserve first, so messages are admitted in arrival order.
2. The session row is loaded. `session.ValidateStopRevision` refuses a stale `ExpectedStopRevision`, and `checkSystemRouting` refuses a message whose `System` flag does not match the session, unless the message carries an `Origin`.
3. The ticket waits for its turn in line.
4. `WatchAdmission` registers a callback on the `FeedPump` for this session and request ID. The callback releases the ticket when the worker's `userMessage.created` row passes through the pump.
5. `EnsureSessionWorker` returns the session's live worker or launches one in the agent space stored on the session row. The request never chooses the workspace or the agent space.
6. `runInWorker` sends `protocol.RunTurn` and waits. A queued message answers at once. A started turn answers when it ends.

The ticket is released on admission or when the call returns, whichever comes first. `CancelSessionTurn` cancels every pending ticket for the session and asks the live worker to cancel its active turn. `CancelSessionRequest` marks one request cancelled in the store and asks the worker to cancel that exact turn. `SignalSessionJob` and `CancelSessionAgentRun` forward to the live worker and report "nothing done" when there is none.

### The feed pump

`session.Store` calls `FeedPump.Signal(sessionID, first)` after each committed transaction that added feed rows. The pump keeps one `feedPumpSession` per session with a cursor and single-flight flags. The first signal for a session sets the cursor to `first-1`, so a restarted controller delivers only new rows. A signal that arrives while the session's goroutine runs sets `dirty`, and the goroutine loops once more instead of a second one starting.

Each loop reads one page with `ListFeed` (up to `session.MaximumFeedLimit` rows) and calls `deliver`, which in order: fires and removes matching admission watches, sends the page to subscribers, and calls the sink when one is registered. A read error stops the goroutine and keeps the cursor. The next signal retries from the same place. Nothing retries on a timer.

`Subscribe` returns a channel with a buffer of `feedSubscriberBuffer` (8) pages. Delivery never blocks: a subscriber whose buffer is full has its channel closed and is removed. Every pump goroutine and every subscriber ends when the context given to `NewFeedPump` ends.

Locks: `stateMutex` guards the session map and each session's flags, `admissionMutex` the watches, `subscriberMutex` the subscribers, and `sinkMutex` the sink. Admission callbacks and the sink run on the session's pump goroutine, so they must not block.

### Running a conversation

`Conversation.Run` serves the OpenAI endpoint, the MCP control server, cron, and Telegram.

1. `validateConversationRequest` requires exactly one of `SessionID` and `Workspace`, refuses `AgentSpace` with a session ID, and refuses a message that sets `System`, `To`, or `Origin`. `CreatedMessage` is allowed only with `Workspace`. It is a builder that `resolve` passes to the store as `OpenSessionOptions.BeforeCreate`, so it runs only when the open creates the session. A builder error, or a built message that sets `System`, `To`, or `Origin`, refuses the open and creates no session.
2. `resolve` opens the workspace through `Registry.Open` or loads the session, then passes it through `Registry.workspaceSession`, which refuses the system session and rechecks the stored workspace against the current policy.
3. With `OnEvent` set, `subscribe` reads the feed head and subscribes to the pump for this session and request.
4. Two contexts are built. `caller` follows the caller's context. `turnContext` drops the caller's cancellation and ends only with the pump's service context, so a caller leaving does not tear down the worker RPC mid-turn.
5. `route` runs on a goroutine with `RequireNewTurn` set. `await` forwards subscribed pages to `OnEvent` until the result arrives.
6. `complete` treats `session.ErrTurnRoundLimit` and `session.ErrTurnTokenLimit` as a result with `LengthLimited` set. It drains the feed from the store up to the current head, so rows the pump has not delivered yet still reach `OnEvent` exactly once, then reads the turn row and the turn's model summary.

When the caller's context ends, or `Run` fails, `watchCancellation` waits until the message was admitted or the route ended, calls `TurnRouter.CancelSessionRequest` with a 10 second detached timeout, and then stops `turnContext`. It cancels only its own request ID, so a busy refusal cannot cancel another caller's turn.

### Workspace files

Each operation validates the path first: relative, clean, no NUL, no `.` or `..` segments. It then loads the session through `workspaceSession`, opens `os.OpenRoot` on the stored workspace, and works through `workspacefs.Root`, so no step can leave the workspace.

- List: reports the path's own metadata and, for a directory, its direct entries from `Lstat`. Symlinks are reported and never followed.
- Read: resolves internal symlinks, requires a regular file within `PEEN_MAX_FILE_API_BYTES`, opens it with `O_NONBLOCK` so a FIFO cannot block, rechecks type and size on the open file, and returns base64.
- Write: decodes strict base64 within the limit, resolves an existing path (which must be a regular file), optionally creates parent directories with mode `0750`, and replaces the file atomically with mode `0640`.
- Delete: removes a file, a symlink (dangling included), or an empty directory.

`workspaceFileError` maps filesystem errors to `commerr` kinds. A missing path or a path through a regular file is `ErrNotFound`. An operating system refusal is `ErrPermissionDenied`. An escape is `ErrPermissionDenied` joined with `ErrWorkspacePathRefused`.

### Reconfiguring a session

`Registry.ReconfigureSession` refuses the system session, selects the target agent space, and calls `session.Store.ReconfigureAgentSpace`, which refuses a busy session and an unchanged space and records the decision. It then stops the session's worker through the supervisor so the next turn launches in the new space. A failed stop is logged and does not fail the call.

### Service handoff and process state

Servicepack builds each service from a no-argument factory, so `control-core` publishes its `Core` through the process-wide `Handoff` and the other services `Await` it. `Publish` validates the `Core` and refuses a second one. `Clear` resets the handoff at shutdown. `InProcessEndpoint` carries the in-memory listener the one-shot command sets before the services start. `LockStateDirectory` takes a non-blocking exclusive `flock` on `controller.lock` in the state directory and fails with `commerr.ErrLockHeld` when another controller holds it. The kernel drops the lock when the process ends.

## Main types and functions

| Name | What it is |
| --- | --- |
| `WorkspacePolicy`, `NewWorkspacePolicy`, `Resolve`, `Roots` | The roots and protected directories, and the one function that turns a requested path into a canonical workspace. |
| `ProtectedDirectories`, `WithProtectedDirectories` | The controller's state and configuration directories. They are resolved through symlinks when the policy is built, and a part that does not exist yet is kept literally. |
| `Registry`, `RegistryOptions`, `NewRegistry` | The session registry. Holds the store, policy, agent spaces, supervisor, root agent, default model, file size limit, learned directory, and system workspace. |
| `Registry.Open`, `OpenWorkspaceSession`, `OpenResult` | Open or resume the session for a workspace. |
| `Registry.OpenSystemSession`, `SystemWorkspaceDirectory` | The system session and its directory name under the state directory. |
| `Registry.workspaceSession`, `ValidateWorkspaceSession`, `ResolveWorkspace`, `WorkspaceAgentSpace` | The guard integrations use: it refuses the system session and a stored workspace that no longer passes policy or no longer resolves to itself. |
| `Registry.ListSessions`, `AgentSpaces`, `WorkspaceRoots`, `ListAgentSpaceDecisions`, `ListWorkerGenerations`, `MCPStatus` | Read models converted to `http/api` types. `MCPStatus` decodes the latest `mcp.status` event. |
| `Registry.ReconfigureSession` | Moves an idle session to another agent space and stops its worker. |
| `Registry.ListLearnedFiles`, `ReadLearnedFile`, `DeleteLearnedFile` | Learned rules and skills in the session's workspace and the global learned directory, through `harness`. These load the session with `store.Get` and do not pass through `workspaceSession`. |
| `WorkspaceFileService`, `Registry.ListWorkspaceFiles`, `ReadWorkspaceFile`, `WriteWorkspaceFile`, `DeleteWorkspaceFile` | The workspace file API. The `WorkspaceFile*` types are aliases of the generated API types. |
| `TurnRouter`, `NewTurnRouter`, `WorkerSupervisor`, `AdmissionWatcher` | The message router and the two interfaces it depends on. The supervisor and the feed pump implement them. |
| `TurnRouter.ReserveSessionMessage`, `RunSessionMessage`, `RunReservedSessionMessage` | Reserve a place in line and run a message. |
| `TurnRouter.CancelSessionTurn`, `CancelSessionRequest`, `CancelSessionAgentRun`, `SignalSessionJob` | Cancellation and job signals forwarded to the live worker. |
| `FeedPump`, `NewFeedPump`, `Signal`, `SetSink`, `FeedSink` | Post-commit delivery of feed rows. |
| `FeedPump.WatchAdmission` | One-shot callback for a request's `userMessage.created` row. |
| `FeedPump.Subscribe`, `FeedFilter` | A bounded, non-blocking subscription to one session, optionally one request. |
| `Conversation`, `NewConversation`, `Run`, `ConversationRequest`, `ConversationResult`, `ConversationUsage` | One synchronous turn for controller-side callers. |
| `Core`, `Handoff`, `NewHandoff`, `SharedHandoff` | What `control-core` opens, and how the other services receive it. |
| `InProcessEndpoint`, `SharedInProcessEndpoint` | The optional in-memory listener for `control-api`. |
| `LockStateDirectory` | The one-controller-per-state-directory lock. |
| `DialableAddress` | Turns a listen address with no host, such as `:8080`, into `127.0.0.1:8080`. |
| `CronReader`, `CronScheduler`, `CronNotification`, `CronNotifier`, `TelegramController` | Interfaces and types that let the services and the cron and Telegram packages meet without importing each other. |
| `CoreServiceName`, `APIServiceName`, `CronServiceName`, `TelegramServiceName` | Service names for the Servicepack dependency graph. |
| `ErrWorkspacePathRefused`, `ErrSystemSessionAgentSpace` | Sentinels, each always joined with `commerr.ErrPermissionDenied`. |

## Files

| File | What is in it |
| --- | --- |
| `workspace.go` | The package comment, `WorkspacePolicy`, `ProtectedDirectories`, `Resolve`, and the path comparison helpers. |
| `registry.go` | `Registry`, `RegistryOptions`, `NewRegistry`, `Open`, `WorkspaceAgentSpace`, `Roots`. |
| `sessions.go` | `OpenWorkspaceSession`, `ListSessions`, and the paging helpers. |
| `workspacesession.go` | `workspaceSession`, `ValidateWorkspaceSession`, `ResolveWorkspace`. |
| `systemsession.go` | `OpenSystemSession` and `SystemWorkspaceDirectory`. |
| `agentspaces.go` | `AgentSpaces`, `WorkspaceRoots`, `ReconfigureSession`, the decision and worker generation lists. |
| `learned.go` | The learned file list, read, and delete operations and the token estimate. |
| `mcp.go` | `MCPStatus`. |
| `workspacefiles.go`, `workspacefiletypes.go` | The workspace file API, its path validation, its error mapping, and `WorkspaceFileService`. |
| `turns.go`, `turncancel.go` | `TurnRouter`, its interfaces, routing, cancellation, and job signals. |
| `feedpump.go`, `feedsubscribers.go` | `FeedPump`: signalling, the per-session read loop, admission watches, the sink, and subscribers. |
| `conversation.go`, `conversationfeed.go` | `Conversation`, its request and result types, cancellation, and the feed observation and drain. |
| `core.go` | `Core` and `Handoff`. |
| `inprocess.go`, `endpoint.go` | `InProcessEndpoint` and `DialableAddress`. |
| `statelock.go` | `LockStateDirectory`. |
| `cron.go`, `telegram.go` | The cron and Telegram interfaces and `CronNotification`. |
| `constants.go`, `errors.go` | The subscriber buffer, cleanup timeout, file modes, service names, and the two sentinels. |
| `workspace_test.go`, `registry_test.go`, `reconfigure_test.go`, `workspacesession_test.go`, `workspacefiles_test.go`, `mcp_test.go`, `statelock_test.go`, `inprocess_test.go` | Policy, registry, reconfiguration, the integration guard, the file API, MCP status, the state lock, and the in-process endpoint. |
| `routing_test.go`, `systemrouting_test.go`, `turns_test.go`, `feedpump_test.go`, `feedsubscribers_test.go`, `conversation_test.go`, `conversationlimits_test.go`, `conversationcontext_test.go` | The router against a real supervisor and an in-process worker (`routedWorker`), the pump against an in-memory store (`fakeFeedStore`), and the conversation runner. `conversationcontext_test.go` is the only internal (`package control`) test. |

## Rules for changing it

- Read `.agents/rule-details/security.md` first. `.agents/rule-gate.json` maps this directory to it. `.agents/rule-details/go.md` and `go-tests.md` apply to every file, and `constants.md` to `constants.go` and `errors.go`.
- `WorkspacePolicy.Resolve` is the only place a client-supplied path becomes a host path. Keep the check after symlink resolution, keep the comparison by path component (`isSameOrBeneath`), and keep refusals free of directory names. `workspace_test.go` and `tests/api/workspacepolicy_test.go` hold these rules.
- `Registry.Open` is the only place a requested workspace becomes a session. Do not reach `session.Store.OpenWorkspace` from an integration.
- `OpenSystemSession` is the only writer of the system root agent, and it skips the policy. The system workspace stays unreachable to clients only because `control-core` places it under the state directory and lists the state directory as protected. Keep both.
- Every controller integration (file API, OpenAI, MCP, cron, Telegram) reaches a session through `workspaceSession` or `Conversation`, which refuse the system session and recheck policy. A new integration uses the same paths and never takes a session selector from message text.
- `validateConversationRequest` and `checkSystemRouting` keep `System`, `To`, and `Origin` out of integration callers' hands. Do not relax them.
- The agent space always comes from the stored session row. No message, and no `ConversationRequest` for an existing session, chooses one.
- The admission ticket must be released on every path. `runReservedSessionMessage` defers the release, and callers that reserve on their own must do the same.
- Admission callbacks and the feed sink run on the pump goroutine. Blocking in either stalls that session's feed.
- `FeedPump` delivers only what `ListFeed` returns after a commit. Do not add a second delivery path that could show a client a row before it is stored.
- File API paths go through `validateWorkspaceFilePath` and `workspacefs.Root`. Do not join a request path onto the workspace with `filepath.Join`.
- Tests that open a database do not call `t.Parallel`, because `db.Open` installs the generated repositories as process-global state.
- Tests: `make test-unit` runs this package. `make test-api` covers the same behavior through HTTP and WebSocket. A change is done when `make lint` is clean and the tier that can see it passes.
