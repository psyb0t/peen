# agent

Package `agent` is Peen's transport-independent agent runtime. It owns the `Runtime` type and everything one session's agent does: admitting a message, opening a durable turn, building the system prompt and the model request, running model rounds and tool calls, launching and recovering child agents, compacting and fitting the context, delivering skills, scoped rules, hooks and session events, talking to MCP servers, auditing every model call, and waking a session when an event arrives. It also holds the native workflow runtime that makes a turn durable: each model round and each tool phase is a checkpointed activity that survives a worker restart. The package does not serve HTTP or WebSocket, does not start worker processes or containers, does not own the SQLite schema, and does not implement the file, command and web tools themselves. Those live in `internal/pkg/http`, `internal/pkg/worker`, `internal/pkg/db` and `internal/pkg/session`, and `internal/pkg/tools`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/agent`.

Importers, found with grep:

| Importer | What it uses |
| --- | --- |
| `internal/pkg/services/control-core` | `NewRegistry`, `RuntimeOptionsFromConfig`, `HarnessOptions`, `HarnessLimits`, `Assemble`, `SetWakeRunner`. This is the controller. Its runtime runs no model loop. |
| `internal/pkg/worker/run` | `NewRegistry`, `RuntimeOptionsFromConfig`, `NewRuntime`, `NewWorkflowWorker`, `RunMessage`. This is the per-session worker. |
| `pkg/peen` | `Assemble`, `Assembled.NewSessionRuntime`, `NewWorkflowWorker`, `NewStaticRegistry`, `ValidateAgentRunLimits`, `WorkspaceToolNames`, `ResolveHarness`, the `API` methods and the request and event types. This is the public embedding API. |
| `internal/pkg/control`, `internal/pkg/control/client` | `API`, `MessageRequest`, `MessageRunResult`, `SessionToAPI`, event type constants. |
| `internal/pkg/http/server` | `API`, `MessageRequest`, `EventTypes`, `SessionNoticeModelToAPI`, `ValidateOutputSchema`, `MaxTurnTimeoutSeconds`. |
| `internal/pkg/openaicompat`, `internal/pkg/mcpserver`, `internal/pkg/telegrambot`, `internal/pkg/cronconfig`, `internal/pkg/cronscheduler`, `internal/pkg/oneshot` | `MessageRequest`, `MessageImage`, `MessageRunResult`, the sentinel errors and event type constants, to start turns and render their results. |
| `tests/api`, `tests/real` | Event types and the registry in end-to-end tests. |

Dependencies inside Peen (non-test code): `session` (the durable store interface and its types, used by almost every file), `db/models`, `db` (only `assemble.go` and the workflow client), `harness`, `hooks`, `events`, `tools`, `mcptools`, `config`, `http/api` (generated REST types the `API` methods return), `metrics`, `modeljson`, `publicerror`, `runtimecontext`, `workspacefs`. Outside Peen it builds on `elelem` (the model client and tool loop), `essessey` (the stream protocol), `go-workflows` (the durable workflow SDK), and `ctxerrors`.

## How it works

### Two execution paths

A `Runtime` runs a turn in one of two ways.

1. Native workflow path. `NewWorkflowWorker` binds a `nativeWorkflowRunner` to the runtime. `Run` then prepares the turn and hands it to the runner, which creates a root `Execution` row and a go-workflows instance. Every model round and tool phase is an activity with a durable record. Child agents are child executions.
2. In-process path. With no runner bound, `Run` calls `runLease`, which drives one `elelem` request with automatic tool calls, and `launchAgent` starts each child on a goroutine (`superviseChildAgent`).

Every production assembly that runs turns binds a runner: the worker calls `NewWorkflowWorker` in `internal/pkg/worker/run/workflow.go` right after `NewRuntime`, and `pkg/peen` sets `WorkflowManaged` and calls `NewWorkflowWorker` for each session in `pkg/peen/workflows.go` before it sends a message. The controller's runtime has no runner and never runs a model loop; it sends woken turns to the session's worker through `SetWakeRunner`. The in-process path therefore runs only for a `Runtime` that a caller built without a workflow worker, which today means this package's tests. It cannot run a turn that has an output schema or a deadline (`requiresNativeWorkflow`). Embedded child recovery (`childrecovery*.go`) belongs to the in-process path and returns at once when the runtime is workflow managed, has a worker generation, or has a runner. Both paths share admission, turn preparation, the directory scope, hooks, skills, the event sink, and model audit. Keep both working when you change shared code, because most tests of shared code use the in-process path.

### Assembly and startup

`Assemble` builds the harness resolver, checks the root agent exists before any database opens, opens SQLite and the workflow storage, runs crash recovery (`recoverCrashedWork`: interrupted turns, agent runs, jobs and model runs, then pausing unfinished executions unless `ResumeAfterCrash`), and calls `NewRuntime`. The caller owns `Assembled.Handle`. `Assembled.NewSessionRuntime` builds a second runtime over the same store that shares the first one's turn slots.

`NewRuntime` validates `RuntimeOptions`, resolves the base system prompt (`SYSTEM.md` and `APPEND_SYSTEM.md` from the config directory or, on a virtual filesystem, the workspace), resolves compaction settings, and opens the startup session in one of three forms: a worker resumes the session its controller created (`StartupSessionID`), an embedded runtime opens its `DefaultWorkspace`, and the control surface opens none. It then installs the file recovery observer, the idle wake re-check and the MCP elicitor.

`RuntimeOptionsFromConfig` is the one mapping from deployment configuration to `RuntimeOptions`. The controller and every worker use it, so a setting cannot be wired in one and forgotten in the other.

`NewWorkflowWorker` builds the workflow engine, the dispatch, and a go-workflows worker on the session's queue, registers the workflow and its activities, binds the runner, and runs `restoreWorkflowControls` (restore recovery admission, reconcile cancelled children, nudge admitted executions). It does not start the worker.

### Turn lifecycle from admission to finish

`Runtime.Run` (reached through `RunMessage`) does this in order:

1. `BeginOperation`: the lifecycle guard refuses new work once `Shutdown` started.
2. `validateTurnInput`: message, system prompt, output schema, images and size bounds. The runtime validates because an embedding caller never passes the HTTP validator.
3. `admitRequest`: reserve the session's admission ticket, pin the stop revision (a Stop that lands while the request waits refuses the opening), wait for the ticket, and expand a `/mcp:` prompt command.
4. `queueActiveUserMessage`: when a turn is running for the session, the message joins its queue and `Run` returns `TurnResult{Queued: true}`. See the user message queue below.
5. `withTurnDeadline`: set the deadline from the request's `TimeoutSeconds` or `RuntimeOptions.TurnTimeout`.
6. `acquireTurnSlot`: wait for a global concurrent-turn slot. Children take no slot, because they run inside a turn that holds one.
7. `prepareTurn`: resolve everything that can be refused before any record exists (`resolveTurnBasis`: session, model, MCP refresh, current directory, harness snapshot, skill references, system prompt, context and prompt snapshots), assemble the prompt from stored history (`openPrompt`, `promptFromHistory`, `pairToolResults`), then open the durable turn. `startTurn` calls `admitRootOpening`, which under `noticeGate` writes the turn, its start messages and events, and the consumed pending notices in one `AcquireTurn` call. After the lease exists it builds the executor, hook runtime and compactor and runs the opening hooks. Failures after the lease go through `finalizeFailedTurn`.
8. Hand off: with a runner, `nativeWorkflowRunner.run` registers the queue and cancellation, arms the deadline, publishes the initial events, submits the root execution and waits for the workflow result. Without one, `runLease` runs the provider loop and `completeLease` or `finalizeFailedTurn` ends the turn.

A turn ends completed (`turn.completed`), failed (`turn.failed`) or cancelled (`turn.cancelled`, also used for a timeout with reason `timeout`). On the workflow path the final event and the turn finalization are committed in the same transaction as the execution finish (`beforeFinish`), and published afterwards (`afterFinish`, `projectRootFinalEvent`). A failed workflow pauses its root so it stays inspectable and the session is free. Stop pauses the root too, so `turnCancelled` hooks do not run on the workflow path.

### Durable before live

`runtimeTurn` collects a turn's messages and events. `record` appends an event, checkpoints it with `store.AppendCheckpoint`, and only then hands it to the observer and the sink (`flushUnpublished`, `drainOutbox`). Stream deltas are batched for up to 100 ms before a checkpoint. A sink error stops the stream: later events stay stored but are not published. `recordToolResult` stores the tool row before it emits `tool.result`. The same rule holds for child runs (`agentRunSink.emit` persists, then publishes) and for notices (`persistAndPublishNotice` stores, then fans out). Finalization writes only the tail since the last checkpoint.

### The native workflow runtime

The workflow function is `workflowExecution.run`, registered as `agentExecution`. It is deterministic workflow code: it only schedules activities and combines recorded values. One run does this:

1. `openWorkflow`: for round 0 of a root, four opening hook activities in order (`preUserMessage`, `sessionStart`, `postUserMessage`, `turnStart`). A denial sets `Failure` and fails the workflow without a model call.
2. For each round: check the turn token budget in workflow code, then `compactingWorkflowModelRound` (prepare activity, compaction activity, model activity), then the tool calls of the round, then `MergeRound`.
3. A round with no tool calls and no continuation goes to `terminalWorkflowFinish`: structured output when the root has an output schema, the terminal hooks activity (`turnStop`), then the finish activity. A message that arrived in the meantime turns the finish into another round.
4. When the SDK history reaches 7/10 of the backend's limit, the workflow returns `ContinueAsNew` with `NextRound` and the current context.
5. A round failure goes through `finishFailedWorkflow`, which records the execution as failed with the public error text. Leaving the loop is a round limit failure.

Every activity runs through `runWorkflowCheckpoint`. It claims a durable `ExecutionActivity` row by step ID (`model:<round>`, `prepare:<round>`, `compact:<round>`, `tool:<round>:<index>:<phase>`, `opening:<event>`, `terminalHooks:<round>`, `structuredOutput:<round>`, `finish:<round>`) with `BeginExecutionActivity`, which returns a decision: `Execute`, `Reuse` (return the saved output), `Paused`, or `Reconcile` (the effect is unknown). On `Execute` it puts the activity lease in the context, runs the callback, and commits the output and the context after it with `CompleteExecutionActivity`. A step has a replay policy: `Retry` for effect-free steps (preparation, model, compaction, finish, waits, the read-only execution tools) and `Reconcile` for everything that may have had an effect. A completed step is never run twice, and an effectful step is never repeated without a resolution. A step that fails inside Peen is settled so the turn does not wait for an inspection nobody will make: a tool call becomes an error result for the model, a hook step a failed hook (`settleFailedPhase`, `settleFailedHook`). With `ResumeAfterCrash`, a tool call a crash cut off is settled the same way.

`awaitWorkflowActivityResult` is how workflow code calls an activity. While the decision is `Paused` or `Reconcile` it rechecks the durable decision and then waits on the `resumeGate` for the `resumeExecution` signal. The gate counts signals in an epoch so a resume that lands during the recheck is not missed, and one signal wakes every paused parallel step.

The saved context is `workflowConversation`: model reference, system prompt, messages, tool definitions, budgets, usage and cost, the root or child bootstrap, the frozen runtime state (`workflowRuntimeState`: directory marker, read observations, harness checkpoint, skills, hook state), compaction state, limits, repeat counts, tool starts, and stream slots. Image bytes are replaced by `peen-blob:` references before it is saved (`savedHistory`) and resolved right before a model call (`resolveImageReferences`). A restored root or child is rebuilt from this context alone, never from the files or configuration as they are now.

`workflowDispatch` routes every engine callback to the root or the child callback set by the execution's stored `Kind`, never by anything in the input.

### Callback scopes and commit, then project

`rootWorkflowCallbacks` and `childWorkflowCallbacks` hold one slot per execution. A slot caches the in-memory scope (the prepared turn or the child actor) for one control revision of the execution. Every callback goes through `acquire`: resolve the scope (reuse it, or rebuild it from the saved context after a restart, pause or resume), take the scope gate, then re-read the durable state and require that lease, owner generation and control revision still match. Callbacks that change the scope take the gate exclusively. Tool callbacks take it shared and work on a private restored scope, so parallel tool calls never share mutable state. A root scope belongs to one worker generation and never takes over a holder another generation owns. Root restoration validates everything before `RestoreExecutionTurn` claims the lease.

Nothing an activity produces is written before the activity commits. The activity runs against a buffer (`newRootPhaseTurn` for a root, `newChildPhaseSink` for a child). The buffered messages and events travel in the activity output as a projection (`RootProjection`, `ChildProjection`) with deterministic event IDs (`uuid.NewSHA1(activityID, index)`), and the store writes them in the same transaction as the activity result. The `After*` callback then verifies the committed activity byte for byte against what it holds and delivers the events to the observer and the sink, tracking progress per activity so a sink failure resumes where it stopped. The observer sees each event once, the sink at least once, and neither before the commit. The exception is stream deltas of a root model round, which are stored and published as they arrive; only the assistant message is buffered.

### The model round

A workflow model request is built from the saved context by `workflowSendRequest`: resolve the model (a child keeps its saved model), rebuild the tool set from saved definitions, add the round budget note when three rounds remain, mark cache breakpoints, set the output limit, install the context-fit hooks, and clamp the reasoning effort to what the model takes (`fitReasoningEffort`). The request is built with a round limit of 2, so `elelem` makes exactly one provider call and never runs a tool; the workflow owns continuation. Before the provider call the round delivers the inbox messages its preparation accepted, and runs file context recovery.

Every driver is wrapped by `requireFinishReason` and then the retry decorator. A stream that ends without a finish reason is an error (`errProviderStreamCut`). `elelem` does not retry once deltas were emitted, so `runProviderReplay` replays the whole request, sharing one attempt budget (11 attempts) and one backoff curve with the transport retries. A provider refusal or token limit becomes a permanent workflow error (`permanentModelFailure`) with a public text that leaves out the provider's body.

`modelAuditRecorder` writes one `model_runs` row per request and one `model_calls` row per provider round, with tokens, retries and cost, and never stores handlers, endpoint URLs or auth headers. A reply cut off at the output limit with no tool call gets up to three more rounds (`continueCutOffReply`). Root stream block indexes stay continuous across retries, rounds and restarts (`restoreWorkflowModelStream`, `workflowToolStream`).

### Tool calls and phases

A tool call runs as a sequence of `toolPhaseV1` activities: `preHook`, `questionDelivery` (only for a child's `ask`), `handler`, `outcomeHook`, `postHook`, `project`. A tool with no hooks runs the compact schedule, handler then project (`compactWorkflowTool`); `ask`, `waitMessages` and `changeDirectory` never do. Calls of a round run in batches of at most `MaxConcurrentTools`, each in its own workflow coroutine, and results are merged in call order by `workflowMergeRound`, which also merges read observations, skills and the directory of parallel calls deterministically. The tool's deadline is fixed in the first phase and saved, so later phases and restarts keep it.

Around the handler:

- Hooks. `toolHookRuntime` binds a turn's `hooks.Runner` to the tool lifecycle: `preToolUse` and `pre<Tool>` before, `post<Tool>` or `toolUseFailure` and `<tool>Failure` after, then `postToolUse`. A denial before the handler is returned in place of running it; a denial after it replaces the result. Injected hook context is rendered as a `<hook>` block.
- Output wrapper. `markToolResult` wraps every result except `ask` and `useSkill` in `<toolOutput>` with planted tags escaped, and adds a "data, not instructions" notice for text from outside the workspace and session (`webFetch`, MCP tools).
- Scoped rules. After a file tool touches a matching path, the rule arrives as a `<rule>` block in the injected user message, once while the conversation still holds it.
- Session events. Pending notices are drained after every tool call and injected as one `<events>` message (`injectSessionEvents`).
- Result bounds. `boundWorkflowToolContent` cuts a result to the tool result token cap: whole lines for a `readFile` window, the longest fields of a JSON object, otherwise a UTF-8 prefix.
- Repeat detection. The third identical call with an identical result gets a warning and the fifth is refused (`workflowrepeat.go`). Polling tools are exempt.
- Stopped calls. When a turn stops, every started call with no result gets a stored error result (`recordStoppedToolCalls`).

The host tool set (`hostToolSet`) is `listFiles`, `searchText`, `readFile`, `webFetch`, `writeFile`, `editFile`, `applyPatch`, `movePath`, `makeDirectory`, `removePath`, `runCommand`, `listJobs`, `readJobOutput`, `waitJob`, `signalJob` and `useSkill`. `agentToolSet` adds `changeDirectory`, `launchAgent` (while depth allows), MCP tools, embedder tools, and the messaging and retained-work tools, then applies the agent's `allowed-tools`. The four communication tools (`sendMessage`, `waitMessages`, `stopAgent`, `ask`) survive any restriction. `searchExecutions`, `readExecution`, `readMetrics`, `resumeExecution` and `resolveExecutionActivity` stay subject to `allowed-tools`. A nil allowlist keeps everything and an empty one exposes nothing.

### Directory scope

Each agent owns one `directoryScope`: its current directory and everything that directory loads (harness snapshot, system prompt, tool set, hooks, skill ledger, executor). `changeDirectory` takes effect in two steps. The handler stages a candidate (`change`) and the post-run injector publishes it (`commitDirectory`), so a hook that denies the result leaves the old scope in place. The scope's `directoryGate` makes ordinary tool calls readers and a hop the writer, held for the whole tool lifecycle. A hop must be alone in its round. On the workflow path the staged candidate is checkpointed in the phase state from the frozen harness, and the next round's preparation applies the new prompt and tools. On the in-process path `directoryScope.run` restarts the request with the new scope and the remaining round budget. The stored tool result row carries the new directory, and `GetDirectoryState` recovers it; the session row's workspace never changes.

### Child agents and recovery

`launchAgent` takes a task and either a stored agent name or an ad hoc definition, checks depth (`MaxDepth`, enforced in the handler as well as by tool visibility), builds the child's system prompt and skill messages, forks the executor, and returns at once with the run ID. `AgentRunRegistry` (one per session, outliving any turn) holds each `AgentRun` and enforces `MaxConcurrentRuns`. A child's context keeps the caller's values but not its cancellation; it stops only through the registry. A run is registered only after its sink, inbox and durable `agent_runs` row exist.

On the workflow path `nativeWorkflowRunner.launchChild` proves the caller is a live `launchAgent` tool activity, creates a child execution with a deterministic ID (`uuid.NewSHA1(run.ID, "childWorkflowV1")`), binds its callbacks and schedules the workflow instance. The child's saved context carries `workflowChildBootstrap`, the launch record. A restored child is checked against it and keeps its original round budget, model, prompt and tools whatever the configuration says now. Each child activity re-validates identity against the store (execution, run, root turn, lease generation, attempt, and byte-equal saved input).

A child talks through its inbox. `sendMessage` delivers a `<message>` block to a run or to `root`; `ask` sends a question and waits; `waitMessages` waits. A workflow child's inbox is durable (`workflowChildInbox`); an in-process child's is an in-memory queue with acceptance, delivery and undelivered events. A child of the root reports its outcome through an `agent.finished` or `agent.failed` notice, which can wake the root. A nested child reports as a message of kind `result`, `failed` or `cancelled` in its parent's inbox. Ending a child cancels its descendants. Waits (`ask`, `waitMessages`) are durable passive waits with a saved deadline on the workflow path.

A message to a paused child resumes it and settles the tool calls the pause interrupted as error results (`settleInterruptedTools`). A tool call with an unknown outcome is never repeated: it reaches the model as an error. The model can inspect and control retained work with `searchExecutions`, `readExecution`, `resumeExecution` and `resolveExecutionActivity`; the last two work only from inside a live tool activity, whose lease the store ties the change to.

Cancelling a child (`CancelSessionAgentRun`, `stopAgent`) records the request durably, then cancels the execution subtree on the workflow path (`cancelChildTree`) or signals the registry. `reconcileCancelledChildren` repeats the cancellation at worker start.

Embedded recovery (in-process path only) rebuilds interrupted children from stored rows once per session: it validates the whole batch, claims each run with a compare-and-set, registers every inbox before any supervisor goroutine starts, rebuilds each prompt from the child's transcript, answers unanswered tool calls with an interrupted error (resuming `waitMessages` and `ask` waits), and lowers the round budget by the rounds already spent.

### Compaction and context fitting

Two modes exist. Under `drop-oldest` no summary is made. Under `summarize` a `compactor` replaces the oldest ended turns with a stored summary.

- The `reconstructionPlan` maps prompt messages back to database rows, so a compaction boundary is a row range and never splits an assistant message from its tool results.
- Selection (`selectWorkflowCompactionPrefix`, `compactor.selectPrefix`) tries the configured summary room and its halves, and picks the fewest units whose replacement fits. The newest ended turn stays raw while older turns can free the room.
- The summary call (`runCompactionRequest`) has no tools, minimal reasoning, and an output limit equal to the room. It reads tool results in full, then cut to 4000 bytes, 1000 bytes, and none when the compaction model refuses the size. Its own request never drops input silently (`rejectCompactionBudget`).
- A compaction only adds a row (`compactions` or `agent_run_compactions`). Transcript rows are never changed or deleted. A superseding compaction starts at the same first message as the one it supersedes. The summary reaches the model as a user-role `<summary>` message, never system, with `</summary` escaped.
- On the workflow path compaction is its own activity. With hooks it is prepared first (`compactPrepare:<round>`), the `preCompact` hook runs as a step and can refuse it, then it is committed with the activity lease ID as the compaction row ID, then `postCompact` runs. A failed or empty summary leaves history raw and the next request drops the oldest history (`leaveHistoryAfterSummaryFailure`). When no ended turn can free the room, the oldest rounds of the running turn are summarized in the context only (`compactWorkflowCurrentTurn`); nothing is stored for that.
- A child compacts only its own transcript and rows.

Request-time fitting runs in the `elelem` token limit hooks and changes only the outgoing request. The pre hook ladder (`fitRequestContext`) leaves out whole ended turns, masks old tool results of the running turn into stubs, then leaves out old model history and, last, older user messages, inserting one notice that names what left. The post hook (`fitInFlightToolResults`) handles a round whose results do not fit: it cuts the trailing results fairly, leaves out older history, stubs whole results newest first, and drops old reasoning.

File context recovery (`filerecovery*.go`) runs before each workflow model request. It keeps a per-actor inventory of `readFile` ranges rebuilt from the transcript, adds a note listing which ranges are still present, and re-attaches missing ranges whose file is unchanged within a token budget. Recovery messages exist only in request copies, never in the stored transcript or the saved context.

### Skills

`:name` in a user message becomes a user-role `<skill>` message after it, and the `useSkill` tool returns a skill's content. Both record what they delivered in a `skillLedger`, so a skill the conversation already holds becomes a one-line note. A compaction forgets history-held skills it covered. An unknown `:name` refuses the message before anything is stored. A deferred root reuses the skills frozen when its message was accepted.

### The user message queue

A message sent while a session's turn runs joins that turn. `activeUserMessageQueue` is registered per running root turn. `queueActiveUserMessage` refuses a message that needs its own turn (output schema, timeout, origin, `RequireNewTurn`) with `session.ErrSessionBusy`, and one that would change the running turn's model, reasoning level or system prompt. A message sent after a Stop waits for the stopped turn's cleanup and starts the next turn. On the workflow path the message is stored in the execution's durable inbox (`enqueueWorkflowMessage`), the next round's preparation adds it to the conversation, and the model activity marks it delivered with its lease, so a retried model activity sends the identical request. A message accepted after the final model result continues the turn while rounds remain. A message an execution accepted but did not deliver before it stopped becomes a deferred root: `scheduleDeferredRoot` later starts a new root turn from the source execution's saved identity, model and skills.

### Session events and wakes

`PublishEvent` stores a notice under `noticeGate`, fans it out on the event bus, then runs `considerWake`. A wake needs an idle session, a handler for the event type (a workspace event handler, or the built-in one for a child agent's report), a delivery mode of `wake`, and room in the hourly wake bound. Anything else leaves the event queued for the next turn's opening, which consumes all pending notices in the same write as the turn. A woken turn's first message is a `<handler>` block; the event itself arrives as quoted `<events>` data. One wake decision is in flight per session (`wakeLimiter`). A notice published while a turn is finishing degrades to queued, so `handleSessionIdle` (controller store) and `recheckIdleWake` (worker handoff) offer pending notices again after a turn ends completed or failed. A cancelled turn is never followed by a wake.

### MCP

`mcptools.Manager` owns the server connections; this package adapts them. Server tools are wrapped with a capped description and their results routed through `mcpShowResult` (images shown through the same path as `readFile` images, with a note per image that is not). Server instructions become `<mcpInstructions>` blocks in the system prompt. `listMcpResources`, `readMcpResource`, `listMcpPrompts` and `getMcpPrompt` exist only while a running server offers the feature. A user message starting with `/mcp:<server>:<prompt>` is expanded during admission into an `<mcpPrompt>` block, and the expanded text is what the turn stores. An elicitation from a server becomes a question to the user on an interactive turn (`elicitMCP`), validated against the server's schema for up to three attempts. All server-written text is untrusted and passes through `mcpTextEscaper` or the template `attr` function.

### Locking order

- Admission: the session's admission ticket (`Runtime.admissions`) comes first and orders every message decision for a session.
- `Runtime` maps each have their own mutex (`jobsMutex`, `agentRunsMutex`, `userMessageQueuesMutex`, `workflowMutex`, `wakeRunnerMutex`, `fileRecoveryMutex`, `childRecoveryMutex`). None is held across another.
- `noticeGate` serializes notice publication with consumption. It is held across turn admission in `admitRootOpening`.
- Callback slots: `callbacks.mutex` (the slots map only), then `slot.gate`, then `scope.gate`. A callback never takes `slot.gate` while holding `scope.gate`. For children: `slot.gate`, then `Runtime.childMessageMutex`.
- `runtimeTurn`: `sinkMutex`, then `mutex`. `checkpointMutex` serializes database writes and is taken before `mutex` (`retainStoredInbox`). The observer and sink run with no lock held.
- Directory scope: the user message queue's mutex, then `directoryScope.mutex` (`publishContext`). `directoryGate` is held for a whole tool lifecycle.
- Inboxes: `agentInbox.mutex`, then `workflowChildInbox.mutex`.
- `AgentRunRegistry.mu`, then an `AgentRun`'s own `mu`.
- `agentRunSink.mu` serializes persist, append and publish for one child. `refreshChildPhaseEvents` holds it across store reads on purpose.

### Persistence

The package writes only through `session.Storage` and its optional extensions (`session.ExecutionStorage`, `ExecutionAgentControls`, `ChildExecutionInboxStorage`, `IdleNotifier`). The controller's `*session.Store` and the worker's protocol store both implement `session.Storage`; some features exist only where the store implements the extension (the feed reader and the idle callback on the controller, metrics on the worker connection). What is stored: sessions and turns with their leases, messages and transcript events, context and prompt snapshots, compactions, session notices, agent runs with their own messages, events and compactions, jobs with output and signal records, model runs and calls, executions with activities, inbox messages and turn holders, and image bytes as content blobs. Cleanup that must outlive a cancelled caller uses `context.WithoutCancel`. All API reads come from SQLite, never from in-memory state.

## Main types and functions

Exported:

- `Runtime`: the long-lived object. `NewRuntime`, `Run`, `RunMessage`, `Shutdown`, `BeginOperation`, `PublishEvent`, `InterruptTurn`, `PauseSessionWorkflows`, `CancelSession`, `SetWakeRunner`, `ResolveHarness`, and the read methods behind REST.
- `API`: the transport-neutral interface HTTP, the control surface and `pkg/peen` depend on (`MessageAPI`, `ModelAPI`, `SessionAPI`, `SessionReplayAPI`, `SessionNoticeAPI`, `ProcessJobAPI`, `RunAPI`). `*Runtime` implements it.
- `RuntimeOptions`, `RuntimeOptionsFromConfig`, `EventBusOptions`, `ConfiguredAgentRunLimits`, `ConfiguredToolLimits`, `HarnessLimits`, `HarnessOptions`.
- `Assemble`, `AssembleOptions`, `Assembled`, `Assembled.NewSessionRuntime`.
- `NewWorkflowWorker`: builds and binds the native workflow worker for one session.
- `MessageRequest`, `MessageSystemPrompt`, `MessageImage`, `PromptMode`, `TurnRequest`, `TurnResult`, `MessageRunResult`, `TurnOrigin`, `Event`, `EventSink`. The transport-only fields of `MessageRequest` are `json:"-"`, so a message body cannot redirect itself or pose as a woken turn.
- `EventType*` constants and `EventTypes()`: every transcript event type the runtime emits.
- Models: `ModelClient`, `ModelResolver`, `ModelCatalog`, `Registry`, `RegistryOptions`, `NewRegistry`, `NewStaticRegistry`, `NewDriver`, `DriverFactory`, `ResolveContextBudget`, `ModelLimits`.
- Child runs: `AgentRun`, `AgentRunRegistry`, `AgentRunLimits`, `AgentRunState`, `AgentRunDefinition`, `AgentRunSnapshot`, `AgentRunEvent`, `AgentRunResult`, `StartAgentRunInput`, `DefaultAgentRunLimits`, `ValidateAgentRunLimits`.
- `HarnessResolver`, `WakeRunner`, `SessionToAPI`, `SessionNoticeModelToAPI`, `ValidateOutputSchema`, `MaxTurnTimeoutSeconds`, `LoadCompactionPrompt`, `WorkspaceToolNames`, `SystemAgentScopeKey` (the log scope key that turns on the per-tool audit line).
- Sentinel errors in `errors.go`, including `ErrTurnTimeout`, `ErrTurnTokenLimit`, `ErrOutputSchemaInvalid`, `ErrModelUnavailable`, `ErrInvalidModelReference`, `ErrContextBudgetTooLarge`, `ErrEventsUnavailable`, `ErrTooManyAgentRuns`, `ErrAgentDepthExceeded`, and the compaction errors.

Unexported pieces a maintainer must know:

- `preparedTurn`: the full state of one turn about to run (lease, model, prompt, compactor, publisher, `runtimeTurn`, executor, hooks, queue, skill ledger, deadline).
- `runtimeTurn`: a turn's messages and events with the checkpoint marks and the stream outbox.
- `nativeWorkflowRunner`, `workflowExecution` (the engine), `workflowExecutionOptions` (the callback table), `workflowDispatch`, `runWorkflowCheckpoint`.
- `workflowConversation`, `workflowExecutionInput`, `workflowRoundInput`, `workflowRoundResult`, `workflowToolPhaseInput`, `workflowToolPhaseState`, `workflowRuntimeState`, `workflowRootBootstrap`, `workflowChildBootstrap`, `workflowCompactionState`, `workflowPassiveWait`: persisted JSON.
- `rootWorkflowCallbacks`, `rootCallbackScope`, `childWorkflowCallbacks`, `childCallbackScope`, `childWorkflowActor`, `rootCallbackGate`.
- `directoryScope`, `directoryContext`, `directoryGate`.
- `launchAgentDeps`: the per-turn dependency bundle every tool that needs the runtime receives. `agentRunSink`, `agentInbox`, `workflowChildInbox`.
- `compactor`, `reconstructionPlan`, `fitRequestContext`, `fitInFlightToolResults`, `fileRecovery`.
- `toolHookRuntime`, `skillLedger`, `activeUserMessageQueue`, `wakeLimiter`, `turnDeadline`, `runtimeLifecycle`, `modelAuditRecorder`, `durableJobObserver`.
- `renderTemplate` and the escapers in `injectedtags.go`, `markToolResult`, `toolErrorMessage`.

## Files

Source files and the embedded asset:

| File | What is in it |
| --- | --- |
| `types.go` | The embedded base system prompt, event type constants and `EventTypes`, defaults, `MessageRequest`, `TurnRequest`, `TurnResult`, `RuntimeOptions` and its validation, `runtimeTurn`, event payload structs. |
| `errors.go`, `constants.go`, `toolnames.go`, `metrics.go` | Sentinel errors, file recovery and retry constants with the file inventory note template, tool name constants, metric label constants. |
| `runtime.go` | `Runtime`, `NewRuntime`, `Run`, `prepareTurn` and its steps, the in-process `runLease` and `runProvider`, turn finalization, `runtimeTurn` recording and checkpointing, history conversion, system prompt assembly, job and agent run registries. |
| `runtimeconfig.go`, `assemble.go`, `assemblesession.go`, `lifecycle.go`, `filesystem.go` | Configuration mapping, `Assemble` and crash recovery, the per-session runtime, admission of operations and `Shutdown`, the virtual workspace root and `ResolveHarness`. |
| `api.go`, `converters.go`, `durablereadsapi.go`, `eventsapi.go`, `jobsapi.go`, `agentrunsapi.go`, `agentruntranscriptapi.go` | The `API` interface, `RunMessage`, and the read, cancel, signal and notice methods behind REST, with the converters from durable rows to generated API types. |
| `stopadmission.go`, `userqueue.go`, `userqueueadmission.go`, `openingnotices.go`, `turncancel.go`, `turndeadline.go`, `turnlimits.go`, `turnendnotices.go`, `turnstream.go`, `stoppedtools.go`, `structuredoutput.go` | Admission with the stop revision, the active-turn user message queue, opening notices, exact-turn interruption, the turn deadline, round and token limit errors, history repair for unfinished turns, the batched live stream, closing stopped tool calls, output schema validation. |
| `systemprompt.go`, `promptbudget.go`, `autoevolve.go`, `cachebreakpoints.go`, `injectedtags.go`, `roundbudget.go` | Prompt files, the system prompt budget, the Learning section, cache hints, the templates and escapers for injected blocks, the round budget note. |
| `providers.go`, `providerfinish.go`, `providerreplay.go`, `providerrefusal.go`, `reasoning.go`, `contextbudget.go`, `modelaudit.go` | The model registry and drivers, cut-stream detection and replay, refusal classification, reasoning effort clamping, context budget resolution, model run and call audit with cost. |
| `tools.go`, `toolschemas.go`, `toolarguments.go`, `tooloutput.go`, `toolhooks.go`, `scopedrules.go`, `sessionevents.go`, `jobschemas.go`, `durablejobobserver.go`, `metricstool.go` | The host tool set and its error contract, model-facing tool text, argument repair, the untrusted-output wrapper, hooks on the tool and turn lifecycle, scoped rules, notice injection, job tool text, the durable job observer, `readMetrics`. |
| `numberedresults.go`, `objectresults.go`, `maskedcall.go`, `imageinput.go`, `imageread.go`, `messageimages.go` | Result shaping for `readFile` windows and JSON objects, masked call descriptions, image validation, images read by tools, image blob references in saved history. |
| `skillmessages.go`, `skills.go`, `skillschemas.go`, `skillactivation.go` | Skill messages, the skill ledger, the `useSkill` tool, unknown skill refusal. |
| `directoryharness.go`, `directorytools.go`, `directorygate.go`, `directorycontinuation.go`, `directoryphase.go`, `directoryworkflow.go`, `directoryreplay.go` | The directory scope: `changeDirectory`, staging and publishing a hop, the gate, the in-process restart loop, phase execution against a restored scope, checkpointing a staged hop, recovering the current directory. |
| `compaction.go`, `compactionprompt.go`, `compaction_prompt.md`, `compactionsummary.go`, `compactionhookcallbacks.go`, `reconstruction.go`, `contextfit.go`, `inflightresults.go`, `agentruncompaction.go` | The compactor, the summarizer prompt loader and its embedded default text, the summary block, the workflow compaction hook callbacks, the boundary plan, the pre and post context-fit ladders, the in-process child compactor. |
| `filerecovery.go`, `filerecoveryrequest.go`, `filerecoverystore.go` | File context recovery: the inventory and re-attachment, wiring into a model request, the per-actor cache. |
| `mcp.go`, `mcpinstructions.go`, `mcpresources.go`, `mcpprompts.go`, `mcppromptmessage.go`, `mcpelicitation.go` | MCP tool wrapping and images, instructions blocks, resource and prompt tools, the `/mcp:` user command, elicitation. |
| `wake.go`, `idlewake.go` | `PublishEvent`, the wake decision and limiter, the idle re-check. |
| `launchagent.go`, `agentrun.go`, `agentinbox.go`, `agentmessages.go`, `agentschemas.go`, `nativechildmessages.go` | `launchAgent`, the in-process child run, `agentRunSink`, tool set assembly, the run registry, the inbox, the messaging tools and their model-facing text, messages to workflow children. |
| `executiontools.go`, `executioncontroltools.go`, `executionresolutiontools.go` | `searchExecutions`, `readExecution`, `resumeExecution`, `resolveExecutionActivity`. |
| `deferredroot.go`, `deferredevents.go`, `inboxprojection.go` | Deferred root turns and their start events, projecting store-written inbox rows into a running turn. |
| `childbootstrap.go`, `childconversation.go`, `childfactory.go`, `childpreparation.go`, `childsubmission.go`, `childphaseparent.go`, `childregistry.go`, `childrestoration.go` | The workflow child: launch record, initial context, actor restoration, shared preparation, submission, parent claim decoding, registry and scope restoration. |
| `childcallbacks.go`, `childcallbackscope.go`, `childcallbackphases.go`, `childcallbackfinish.go`, `childfinish.go` | Child callback slots, admission, pause, finish and terminal event projection. |
| `childworkflowpreparation.go`, `childinbox.go`, `childworkflowinbox.go`, `childmodel.go`, `childmodelprojection.go`, `childtool.go`, `childtoolphase.go`, `childworkflowquestion.go`, `childcompaction.go`, `childresumetools.go` | Child round preparation, inbox validation and the durable inbox, the model round, tool calls and phases, `ask` to the parent, child compaction, settling interrupted tool calls. |
| `childphasebuffer.go`, `childphaseevents.go`, `childphaseprojection.go` | Buffering a child activity's transcript and events, refreshing the in-memory event window, delivering committed events. |
| `childrecovery.go`, `childrecoveryinbox.go`, `childrecoveryprompt.go`, `childrecoverytools.go` | Embedded child recovery on the in-process path. |
| `rootbootstrap.go`, `rootconversation.go`, `rootfactory.go`, `rootrestoration.go`, `rootsubmission.go`, `rootsubmissionfailure.go` | The root execution: bootstrap record, initial context, restoration from durable state, submission and cleanup of a failed submission. |
| `rootcallbacks.go`, `rootcallbackscope.go`, `rootcallbackgate.go`, `rootcallbackpause.go`, `rootcallbackfinish.go`, `rootfinalprojection.go` | Root callback slots, scope refresh, the gate, pause, finish, and final event delivery. |
| `rootopening.go`, `rootpreparation.go`, `rootinbox.go`, `rootmodelrequest.go`, `rootmodelstream.go`, `rootmodelprojection.go`, `rootstream.go`, `rootstreamtools.go`, `roottoolactivity.go`, `roottoolphase.go`, `rootworkflowquestion.go`, `rootcompaction.go`, `rootterminalhooks.go` | Root activity bodies: opening hooks, round preparation, inbox delivery, the model round and its stream, tool calls and phases, the durable `ask`, compaction, terminal hooks. |
| `rootphasebuffer.go`, `rootphaseprojection.go`, `streamoffset.go` | The root buffer turn, committed projection delivery, content block index shifting. |
| `workflowtypes.go`, `workflow.go`, `workflowphased.go`, `workflowresume.go`, `workflowactivities.go`, `workflowworker.go`, `workflowrunner.go`, `workflowclient.go`, `workflowdispatch.go`, `workflowsubmission.go`, `workflowsentinels.go` | Engine names and types, activity registration and the await helper, the workflow function, the resume gate, the checkpoint wrapper, worker assembly, the root runner, the idempotent submission client, dispatch by kind, saved limits and retained submission, restoring typed errors from workflow history. |
| `workflowopening.go`, `workflowpreparation.go`, `workflowmodel.go`, `workflowmodeldelivery.go`, `workflowmodelprojection.go`, `workflowstructured.go`, `workflowterminal.go`, `workflowfinish.go`, `workflowcontinuation.go`, `workflowdelivery.go`, `workflowfailedhooks.go` | The opening, preparation, model, structured output, terminal hook and finish activities, the saved context type and request builder, round merging, post-commit delivery, failed workflow finish, settling failed hooks. |
| `workflowtoolphases.go`, `workflowphaseexecution.go`, `workflowphasehooks.go`, `workflowphasedelivery.go`, `workflowphasestream.go`, `workflowphasevalidation.go`, `workflowtool.go`, `workflowtoollimits.go`, `workflowrepeat.go`, `workflowpassivewait.go`, `workflowcompacttools.go`, `workflowcompactstarts.go`, `workflowcompactprojection.go` | Tool phases and their execution, the single-activity tool lifecycle, result bounds, repeat detection, durable waits, the compact tool schedule. |
| `workflowcompactingmodel.go`, `workflowcompaction.go`, `workflowcompactionprepare.go`, `workflowcompactionhooks.go`, `workflowcompactionprefix.go`, `workflowcompactionrestore.go`, `workflowcompactionstate.go`, `workflowturncompaction.go` | Compaction as activities: the prepare, hook and commit steps, prefix selection, the frozen compaction state, summarizing the running turn. |
| `workflowstate.go`, `workflowskills.go`, `workflowskillmerge.go`, `workflowhookstate.go` | Merging the runtime state parallel tools return, the saved forms of the skill ledger and hook state. |
| `workflowcontrol.go`, `workflownativestop.go`, `workflowhandoff.go`, `workflowdeferred.go`, `workflowinboxacceptance.go`, `workflowinboxqueue.go`, `workflownotification.go`, `workflowquestiondelivery.go`, `workflowquestionwake.go` | Pause and child cancellation, session stop, the handoff after a turn ends, deferred root scheduling, the root's durable inbox, notifying a cached parent, retained question notices and their wake. |

Tests (208 files, all in package `agent`):

| Files | What they cover |
| --- | --- |
| `runtime_test.go`, `runtime_edge_test.go`, `runtime_tools_test.go`, `checkpoint_test.go`, `limits_test.go`, `types_test.go`, `sessionstart_test.go`, `workspaceswitch_test.go`, `turnslots_test.go` | A full in-process turn, option validation, failure persistence, forged session IDs, checkpoint before publish, size bounds, event type names. `runtime_test.go` defines the shared `newRuntimeFixture`. |
| `api_test.go`, `activeturnfeed_test.go`, `converters_test.go`, `durablereadsapi_test.go`, `eventsapi_test.go`, `jobsapi_test.go`, `durablejobobserver_test.go`, `assemble_test.go` | The REST-facing methods, converters, job history, and assembly ownership. |
| `stopadmission_test.go`, `stoppedtools_test.go`, `userqueue_test.go`, `openingnotices_test.go`, `turn*_test.go`, `structuredoutput_test.go`, `recoveryadmission_test.go` | Admission, Stop, the user queue, opening notices, deadlines, limits, history repair, the live stream, output schemas. |
| `systemprompt_test.go`, `promptbudget_test.go`, `autoevolve_test.go`, `cachebreakpoints_test.go`, `injectedtags_test.go`, `roundbudget_test.go` | Prompt files and assembly, the budget, injected block rendering and escaping. |
| `provider*_test.go`, `reasoning_test.go`, `contextbudget_test.go`, `model*_test.go`, `metrics*_test.go` | The registry, retries, cut streams, refusals, reasoning clamping, audit rows and cost, metrics. |
| `tool*_test.go`, `scopedrules_test.go`, `sessionevents_test.go`, `rulehook_test.go`, `numberedresults_test.go`, `maskedcall_test.go`, `streamoffset_test.go`, `imageinput_test.go`, `inboximages_test.go`, `skill*_test.go` | Tool registration, schemas and wording rules, hooks, rules, notices, result shaping, stream index shifting, images, skills. `rulehook_test.go` needs `jq` and `sh`. |
| `directory*_test.go` | The directory scope, gate, hop lifecycle, and checkpointed hops. |
| `compaction*_test.go`, `reconstruction_test.go`, `contextfit_test.go`, `inflightresults_test.go`, `filerecovery*_test.go`, `agentruncompaction_test.go` | Compaction on the in-process path, the plan, both fit ladders, file recovery, child compaction. |
| `mcp_test.go`, `mcpfeatures_test.go` | MCP tools, images, instructions, resources, prompts, the `/mcp:` command, elicitation, with a bash and `jq` stdio server fixture. |
| `wake_test.go`, `idlewake_test.go` | Wake rules, the rate limit, the idle re-check. |
| `launchagent*_test.go`, `agentask_test.go`, `agentinbox_test.go`, `agentmessages_test.go`, `agentreport_test.go`, `agentrun_test.go`, `agentrunpayload_test.go`, `agentrunsapi_test.go`, `agentruntranscriptapi_test.go`, `nativechildmessages_test.go`, `execution*_test.go`, `deferred*_test.go`, `inboxprojection_test.go` | Child launch on the in-process path, the registry, inbox and messaging tools, run APIs, messages to workflow children, the execution tools, deferred roots. `launchagentdriver_test.go` is test support. |
| `child*_test.go` | The workflow child (bootstrap, submission, callbacks, model, tools, phases, questions, projection, restoration) and embedded recovery. |
| `root*_test.go` | Root callbacks, restoration, submission, model rounds, streams, tool phases, the durable `ask`, compaction, and final projection. |
| `workflow*_test.go` | The engine: checkpoints, phases, repeat detection, waits, compaction activities, control, handoff, rollover, the runner, and the worker. |

## Rules for changing it

Area rules under `.agents/rule-details/`: `go.md` and `go-tests.md` for every file; `model-facing-text.md` for the base prompt in `types.go`, `compaction_prompt.md`, every `*Description` and `*Schema` constant, the templates in `injectedtags.go`, and every note or tool result text a model reads; `naming.md` and `constants.md` for tool names, event types and JSON keys (all camelCase) and for `errors.go`, `types.go`, `constants.go`; `security.md` for directories, hooks, workers and untrusted input (MCP text, tool output, event text, file names); `http-api.md` for the API files; `database.md` when a change needs a new store call; `config.md` when `runtimeconfig.go` gains a `PEEN_` setting.

Tests: `make test-unit` runs this package's tests. A change to HTTP or WebSocket wiring also needs `make test-api`. Run one Make target at a time.

Invariants:

- Persist before publish. No event, child event or notice reaches a sink, observer or bus before the write that stores it.
- Everything that can refuse a request is resolved before the lease, so a refused request leaves no turn row. The load in `resolveTurnSession` is the authorization; the request's workspace never redirects a session.
- Workflow code (`run`, `runPhasedRound`, `runPhasedWorkflowTools`, `runPhasedWorkflowTool`, `openWorkflow`, `terminalWorkflowFinish`, `resumeGate`) must stay deterministic: no clocks, I/O or randomness. Changing activity order or step IDs breaks replay of saved histories.
- Activity names carry a version suffix and step IDs are durable keys. The same step with a different input is a conflict.
- `workflowConversation`, the phase state, the bootstraps, `reconstructionPlan`, `workflowRuntimeState` and the audit settings are saved JSON. A new field needs `omitempty` or a safe zero value. `After*` callbacks compare re-encoded JSON with the stored activity byte for byte, so changing a field or its order changes what an in-flight execution compares against. Values in tool result metadata must encode identically after a JSON round trip.
- Nothing an activity produces is written before the activity commits. Use the buffer and the projection, and deliver in the `After*` callback.
- An effectful step uses the reconcile policy and is never repeated blindly. A tool call with an unknown outcome reaches the model as an error.
- Validate everything before `RestoreExecutionTurn`. A scope belongs to one generation and never acts on another generation's holder.
- Keep the lock orders above. Mutating a shared scope needs the exclusive scope gate.
- A restored root or child is built from its saved context only. Current configuration must not change its prompt, tools, limits, round budget or compaction model.
- A child's context must not inherit the launching call's cancellation. A run is registered only after its sink, inbox and durable row exist, always reaches a terminal state, and closes `done` once.
- Depth is enforced in the `launchAgent` handler as well as by tool visibility, because a stale provider response can call a tool that is no longer advertised. The communication tools survive `allowed-tools`; every other tool stays subject to it.
- A directory hop stays two-step, and every bound call reaches `finishTool`, or the gate blocks later hops.
- Compaction only adds rows, a boundary never splits a tool call unit, a summary is user-role content, and a child compactor touches only its own tables.
- Recovery messages, round budget notes and cache hints never reach the stored transcript or the saved context.
- Server-written MCP text, tool output and message bodies are escaped before they enter a wrapper. `harness.SkillReferences` trusts the `<mcpPrompt>` wrapper.
- Model-visible errors carry no source locations (`toolErrorMessage`, `hookFailureMessage`, `publicerror`). Logs carry sizes and hashes of messages, arguments and results, never their content. Audit JSON never holds handlers, endpoint URLs or auth headers.
- Do not store `elelem` structs in events; add a Peen-owned payload type.
- API reads come from SQLite. The converters are shared with the control surface and the live feed renderer on purpose; do not add a second mapping. A read path must not create a job registry.
- The provider attempt budget is shared between `elelem` retries and cut-stream replays. Keep `providerRetryDelay` in step with `elelem`'s delay curve and `modelUsageCostAmount` in step with `elelem.Model.Cost` when `elelem` is upgraded.
