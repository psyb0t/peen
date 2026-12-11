# Embedding Peen

`pkg/peen` runs the durable agent engine inside a Go process. A `Runtime` owns SQLite, in-process workflow workers, jobs, child agents, event delivery and harness resolution. A `Session` addresses one conversation. The engine starts no HTTP listener or Servicepack services and reads no `PEEN_` environment variables.

[`examples/embedding`](../../examples/embedding/main.go) is a complete program that runs one turn against any OpenAI-compatible endpoint.

The [embedding guide](https://psyb0t.github.io/peen/embedding/) covers sessions, replay, subscriptions, custom tools, hooks, and filesystems. The [option mapping](https://psyb0t.github.io/peen/embedding-options/) lists the deployment equivalent of each option.

The rest of this file is for maintainers of the package. It describes how the package is built, not how to use it.

## Where it sits

The import path is `github.com/psyb0t/peen/pkg/peen`. It is the only public Go API for the engine. Inside this repository the only importers are [`examples/embedding`](../../examples/embedding/main.go) and this package's own external tests. The controller does not use it: the HTTP service builds its runtime through the same `agent.Assemble` call, not through `peen.New`.

The package is a boundary layer. It owns its option, request, and record types and converts them to and from these internal packages:

| Package | Used for |
| --- | --- |
| `internal/pkg/agent` | `agent.Assemble`, `agent.Runtime`, the workflow worker, model resolution, and every read and control method a `Session` calls. |
| `internal/pkg/session` | The store: opening a workspace session, listing sessions, `ErrTurnTimeout`, and `ErrSessionBusy`. |
| `internal/pkg/db` | The SQLite handle and the workflow storage each worker borrows. |
| `internal/pkg/harness`, `internal/pkg/workspacefs` | Harness resolver options, in-memory harness layers, and the filesystem backends behind `HostFS`, `RootedFS`, and `ReadOnlyFS`. |
| `internal/pkg/hooks`, `internal/pkg/events` | The Go hook callback, the hook command runner, hook state, and the notice bus. |
| `internal/pkg/tools`, `internal/pkg/config` | Tool limits and their validation, the context budget helpers, the compaction defaults, and the state directory check. |
| `internal/pkg/http/api` | The generated REST types. The internal runtime returns them, and this package copies them into its own records. |
| `internal/pkg/auditlog`, `internal/pkg/metrics`, `internal/pkg/naming`, `internal/pkg/runtimecontext` | The audit log sink, the Prometheus collector, tool name validation, and the logger carried in a context. |

## How it works

### Construction

`New` runs these steps in order and returns the first error:

1. `Options.validate` checks dependencies for typed-nil pointers, required fields, model references, numeric bounds, and `DisableTools`. `withDefaults` then fills `RootAgent`, `MaxEventWakesPerHour`, and `ModelRequestTimeout`.
2. `resolveEmbeddingWorkspace` picks the initial workspace. A `*HostFS` is a host workspace and supplies its directory when `Workspace` is empty. Any other `Filesystem` is a virtual workspace, needs `WorkspaceID`, and uses it as the workspace identity. With no filesystem and no `Workspace`, the process working directory is read once.
3. `resolveEmbeddingDirectories` makes `ConfigDirectory` absolute, defaults `StateDirectory` to the config directory with a `-state` suffix, and refuses a state directory that overlaps the config directory.
4. `resolveEmbeddingModels` wraps `ModelResolver` when it is set and otherwise builds a static registry from `Models`. `withContextBudget` fills a zero `MaxContextTokens` and `OutputReserveTokens` from the models' published limits.
5. `prepareExtensions` validates and wraps custom tools, builds the Go hook callback, and turns each `HarnessLayer` into a read-only in-memory filesystem.
6. `configureEmbedding` builds the `agent.RuntimeOptions`. With `InMemoryStore` it creates a private `peen-state-*` temporary directory for hook state. It builds the telemetry, sets `WorkflowManaged`, and wires the event hub as the runtime's event observer. A virtual workspace with no `CommandRunner` disables the process tools and makes every hook command fail with a permission error.
7. `agent.Assemble` opens SQLite, builds the store and the initial session's runtime, and settles turns a previous process left running. The HTTP service uses the same call, so both get the same wiring.
8. `newEmbeddedRuntime` lists every stored session, page by page, and starts one workflow worker for each. If that fails, `abortStartup` cancels and drains whatever started and releases SQLite, the temporary state, the telemetry, and the event hub.

### Sessions and workers

The initial session uses the runtime `agent.Assemble` built. Every other session gets its own `agent.Runtime` from `Assembled.NewSessionRuntime`. `embeddedWorkflows.ensure` creates that runtime on first use, borrows workflow storage under a new worker generation ID, starts a workflow worker with a context that outlives the caller's, and records it in a map keyed by session ID. A goroutine waits for the worker to finish and stores its error. `Session.core` returns the session's runtime from that map, or the initial runtime when the session has none.

Every public call is admitted through the initial runtime's `BeginOperation`, whatever session it addresses. That one gate is what makes `Close` able to refuse new calls and wait for admitted ones.

`Session.Send` converts the request, makes sure the session's worker exists, and calls `RunMessage`. `MessageRequest.Timeout` is rounded up to whole seconds and refused when negative or over one day. An empty `RequestID` gets a new UUID. `To` routes the message to a child run. `translateTurnError` maps a turn timeout to `ErrTurnTimeout`, a busy session to `commerr.ErrConflict`, and a cancellation to `commerr.ErrCancelled`, checking the timeout first because a timed-out turn is stopped by cancelling it.

`Runtime.Message`, `Stream`, `ListMessages`, `Details`, and `Cancel` are the older methods that address the initial session.

### Reads

The replay, job, and agent methods all go through `sessionRead`. It admits the call, runs the internal method, and passes the returned `internal/pkg/http/api` value to `convertRecord`, which encodes it to JSON and decodes it into the record type in `records.go`. The JSON tags are the mapping. A field the API type has and the record lacks is dropped without an error. `Harness` uses the same conversion for the resolved snapshot. Transcript messages and session details are converted field by field in `convert.go` instead.

### Live events

`eventHub` holds a set of subscriptions per session. The runtime calls `eventHub.publish` for every live event, including wake and child turns. Each subscription has a buffered channel of `EventLimits.SubscriberBuffer` events, 32 when zero. `publish` never blocks: when a channel is full it counts the event in `Dropped` and moves on. `Subscription.Close` is safe to call more than once. `Runtime.Close` closes every remaining channel.

The sink passed to `Send` or `Stream` is different: the turn calls it in order and an error from it aborts the turn.

### Shutdown

`Close` uses `closeGate`, a channel of capacity one, as a lock that a context can give up on. It shuts down the initial runtime, which refuses new operations, waits for admitted ones, pauses workflows, and stops children and jobs. It then shuts down each session runtime, cancels its worker, and waits for the worker goroutine. After that it closes SQLite, removes the temporary state directory, unregisters the metrics, closes the audit log, closes the event hub, and marks the runtime closed.

When the context expires first, `Close` cancels the admitted operations and returns the context error. The caller calls `Close` again to finish. A call made after shutdown began fails with `ErrClosed`.

### Locks

- `embeddedWorkflows.mutex` guards the session map. `ensure` holds it while it creates a session runtime and starts its worker, so `Session.core` waits during that time.
- `eventHub.mutex` guards the subscriber sets and is held for the whole of `publish`.
- `Runtime.closed` is atomic. `closeGate` serializes `Close`.

## Main types and functions

| Name | What it is |
| --- | --- |
| `New`, `Runtime`, `Runtime.Close` | Construction and shutdown, described above. |
| `Options` | Every dependency and bound. `validate`, `withDefaults`, and `withContextBudget` in `options.go` check and fill it, and `runtimeOptions` in `runtime.go` maps it to `agent.RuntimeOptions`. |
| `ToolLimits`, `AgentLimits`, `HarnessLimits`, `EventLimits` | Bounds. The first three are converted to their internal types with a Go type conversion. `EventLimits` is copied field by field. |
| `Runtime.OpenSession`, `ResumeSession`, `Session`, `ListSessions` | Open or resume the session for a workspace, make a handle from an ID without touching storage, and list stored sessions. A virtual workspace opens by identity, a host workspace by canonical directory. |
| `Session.Send`, `Details`, `Cancel`, `Messages` | Run or queue a message, read metadata, stop the turn and its children, and read the transcript. |
| `Session.Turns`, `Events`, `Compactions`, `Compaction`, `ModelRuns`, `ModelRunCalls`, `Notices`, `ContextSnapshot`, `PromptSnapshot` | Durable replay reads in `replay.go`. |
| `Session.Jobs`, `Jobs` | List jobs, read output, signal a job, and read its signal history. |
| `Session.Agents`, `Agents` | List, read, cancel, and message child runs, and read their events, messages, and compactions. |
| `Session.PublishEvent`, `NoticeRequest` | Store an external notice and wake the session when a handler asks for it. |
| `Session.Subscribe`, `Subscription` | Live events with a drop counter. |
| `Tool`, `ToolInput`, `ToolResult` | A custom tool. `customTool` requires a self-contained object schema with no `$ref`, and checks each call's arguments against it before the handler runs. `sendMessage`, `waitMessages`, `stopAgent`, and `ask` cannot be replaced or disabled. |
| `HookHandler`, `HookInvocation`, `HookOutcome` | A Go hook keyed by hook event name. A non-empty `Deny` becomes a `hooks.DenialError`. |
| `ModelResolver`, `ModelClient` | Models resolved at turn time, or a fixed map. The adapter refuses a result with no client or no model ID. |
| `HarnessLayer`, `Runtime.Harness`, `HarnessSnapshot` and the `Harness*` types | In-memory harness files, and the snapshot the next turn would resolve. |
| `FS`, `FSReader`, `FSWriter`, `OSFS`, `RootFS`, `FromIOFS` | The workspace filesystem contract and its three backends. `filesystemAdapter` wraps a `workspacefs.FS` and adds context to each error. |
| `AuditLogOptions` | A daily JSON audit log next to `Options.Logger`. `fanoutHandler` sends each log record to both. |
| `ErrClosed`, `ErrTurnTimeout` | The two exported sentinels. Other failures match `commerr` sentinels. |
| The types in `records.go` and `enums.go` | Records and enum values owned by this package, mirroring the REST API's. |

## Files

| File | What is in it |
| --- | --- |
| `doc.go` | The package comment. |
| `runtime.go` | `Runtime`, `New`, `Close`, the mapping from `Options` to `agent.RuntimeOptions`, the methods for the initial session, and `translateTurnError`. |
| `assembly.go` | The steps `New` runs: workspace, directories, models, `configureEmbedding`, `embeddingAssembly`, and `prepareExtensions`. |
| `workflows.go` | `embeddedWorkflows`, one workflow worker per session, `Session.core`, startup abort, and shutdown. |
| `options.go` | Validation and defaults for `Options`. |
| `types.go` | `Options`, `ModelClient`, the message, event, transcript, and session types, and the root agent and compaction mode constants. |
| `limits.go` | The four limit structs. |
| `sessions.go` | `Session`, opening and listing sessions, `Send`, and the request conversion. |
| `replay.go` | `pageParameters`, `sessionRead`, and the replay reads. |
| `jobs.go`, `agents.go`, `notices.go` | Job control, child agent control, and `PublishEvent`. |
| `subscriptions.go` | `Subscription` and `eventHub`. |
| `extensions.go` | `ModelResolver`, `Tool`, and custom tool validation. |
| `hooks.go` | Go hooks and the command runner that refuses commands in a virtual workspace. |
| `harness.go`, `harnesshooks.go` | Harness layers, `Runtime.Harness`, and the snapshot types. |
| `filesystem.go` | The filesystem interfaces and backends. |
| `telemetry.go` | The audit log, metrics registration, and the fan-out log handler. |
| `convert.go` | The static model registry, transcript and session conversion, and `convertRecord`. |
| `records.go`, `enums.go` | The replay records and their enum values. |
| `errors.go` | `ErrClosed` and `ErrTurnTimeout`. |
| `runtime_test.go`, `sessions_test.go`, `options_test.go`, `extensions_test.go`, `filesystem_test.go`, `harness_test.go`, `jobs_test.go`, `replay_test.go`, `subscriptions_test.go`, `telemetry_test.go`, `example_test.go` | Tests in package `peen_test` that use only the exported API with a scripted model driver, plus the runnable examples. `runtime_test.go` holds the shared fixtures. |
| `workflows_test.go`, `assembly_test.go`, `turnsettings_test.go`, `compactiontarget_test.go` | Tests in package `peen` that reach unexported state: worker startup and abort, durable executions, the shared turn limit, temporary state removal, timeout mapping, and the compaction target mapping. |

## Rules for changing it

- This is the stable public API. Removing or renaming an exported name, or changing what a zero `Options` field means, is a breaking change and needs a `feat!:` commit and a CHANGELOG entry that starts with "Breaking:".
- Keep `internal/pkg/http/api` types behind the boundary. No exported signature may name a generated type. Change a public type and its conversion in the same change.
- `records.go` mirrors the API types by JSON tag. `TestPublicRecordsCarryEveryAPIField` fails when a record's JSON fields differ from its API type's, so a field added to an API record must be added here too. `TranscriptEvent.ParentToolCallID` is the one deprecated exception.
- `ToolLimits`, `AgentLimits`, and `HarnessLimits` must keep the same fields, in the same order and with the same types, as `tools.Limits`, `agent.AgentRunLimits`, and `harness.Limits`, or the type conversions stop compiling.
- `New` must not read the environment, start a listener, or touch global state. `TestRuntimeTelemetryStaysLocalAndUnregisters` checks that it leaves `slog.Default` alone.
- `HostFS` is not a directory jail and `RootedFS` is. A virtual workspace with no `CommandRunner` must keep the process tools disabled and hook commands refused. The state directory must stay outside the config directory. Read [`security.md`](../../.agents/rule-details/security.md) before changing any of these.
- Every public method must be admitted through `BeginOperation` and call its `finish` function, or `Close` cannot drain it.
- A change to the API updates [`docs/embedding.md`](../../docs/embedding.md), [`docs/embedding-options.md`](../../docs/embedding-options.md), and the CHANGELOG in the same change. Keep the top of this file a short pointer to those pages.
- The area rules that apply are [`go.md`](../../.agents/rule-details/go.md), [`go-tests.md`](../../.agents/rule-details/go-tests.md), [`constants.md`](../../.agents/rule-details/constants.md) for `types.go`, `errors.go`, and `enums.go`, [`naming.md`](../../.agents/rule-details/naming.md) for any new name, and [`docs-and-prose.md`](../../.agents/rule-details/docs-and-prose.md) for this file.
- `make test-unit` runs this package's tests, and `make lint` also compiles `examples/embedding`. `make test-coverage` is required before a release.
