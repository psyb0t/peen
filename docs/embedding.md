---
title: "Embedding Peen"
description: "Run the Peen agent engine inside a Go process with pkg/peen: sessions, replay, subscriptions, custom tools, hooks, and filesystems."
nav_order: 15
---

# Embedding Peen

[`pkg/peen`](https://github.com/psyb0t/peen/tree/main/pkg/peen) runs the durable agent engine inside a Go process. A `Runtime` owns SQLite, in-process workflow workers, jobs, child agents, event delivery and harness resolution. A `Session` addresses one conversation. The engine starts no HTTP listener or Servicepack services and reads no `PEEN_` environment variables.

## Quick start

[`examples/embedding`](https://github.com/psyb0t/peen/blob/main/examples/embedding/main.go) is a complete program that runs one turn against any OpenAI-compatible endpoint:

```sh
OPENAI_API_KEY=... go run ./examples/embedding -model gpt-5-mini -message "What is this project?"
```

The core of it is an Elelem client under a qualified model reference, one `New`, and one `Message`:

```go
client := elelem.New(openai.NewDriver(openai.WithAPIKey(key)))

runtime, err := peen.New(peen.Options{
    ConfigDirectory: "/srv/peen/config",
    Workspace:       "/srv/project",
    Models: map[string]peen.ModelClient{
        "openai/gpt-5-mini": {Client: client, Model: elelem.Model{ID: "gpt-5-mini"}},
    },
    DefaultModel: "openai/gpt-5-mini",
})
if err != nil {
    return err
}
defer runtime.Close(ctx)

result, err := runtime.Message(ctx, peen.MessageRequest{Message: "inspect the project"})
```

The agent runs with Peen's full tool set and your account's access in the workspace. RootAgent defaults to `DefaultRootAgent`, Peen's general-purpose agent.

## Construct and close

The config directory must exist. SQLite and hook state live in StateDirectory; leaving it empty uses ConfigDirectory with a `-state` suffix. Equal, nested or symlink-overlapping config and state directories fail validation. Workspace selects the initial session; leaving it empty captures the working directory once.

Call `runtime.Close(ctx)` after the last operation. Close refuses new work, waits for active calls, pauses unfinished workflows, stops jobs, drains its workflow workers, stops the retention runner, and closes SQLite, subscriptions and the private audit sink. If the context expires, Close cancels admitted calls and leaves resources available for a later Close to finish cleanup. Repeated successful calls are harmless. Each concurrent caller observes its own deadline. A synchronous event sink must return before its turn can finish; call Close outside a sink.

If `New` fails during workflow startup, it cancels admitted work, drains started workers and releases owned storage and telemetry before returning the error. Cleanup still runs when durable recovery or pausing fails.

A runtime with a file-backed store also starts a retention runner that prunes finished executions older than 30 days and keeps the SQLite files from growing without limit. `ExecutionRetention`, `RetentionInterval` and `DisableRetention` change or turn it off. See [retention in the option mapping](embedding-options.md#retention).

`InMemoryStore: true` uses the production SQLite schema in memory. Hook state uses a private temporary directory removed on Close. Runtime does not close caller-owned model clients, command runners or filesystems.

## Sessions and messages

`runtime.OpenSession(ctx, peen.OpenSessionOptions{Workspace: path})` creates or resumes the session keyed by the canonical workspace. `runtime.ResumeSession(ctx, id)` requires an existing record. `runtime.Session(id)` creates a handle; the next operation validates its ID and existence. `runtime.ListSessions(ctx, peen.PageRequest{Limit: 50})` lists durable session metadata.

```go
session, err := runtime.OpenSession(ctx, peen.OpenSessionOptions{
    Workspace: "/srv/another-project",
})
if err != nil {
    return err
}
result, err := session.Send(ctx, peen.MessageRequest{
    Message:         "inspect the project",
    Model:           "provider/model",
    ReasoningEffort: "low",
}, nil)
```

Send accepts an optional model, reasoning effort, system prompt, output schema, timeout, UUID request ID and To child run ID. Settings apply to a new root turn. A message delivered to an active turn or child's inbox returns `Queued: true` and an empty answer. Queued input cannot override turn settings. `Images` attaches PNG, JPEG, GIF, or WebP bytes to a message that starts a turn, up to `MaxImagesPerMessage` of at most `MaxImageBytes` each. Send refuses images on queued input, on a message to a child, and for a model that does not take images. Roots, children and grandchildren use the same durable workflow schedule. Startup restores unfinished work from saved context and accepted inbox messages. Stop preserves its pause until explicit continuation; an unrelated new request can start another turn. See [child recovery](agents.md#recovery-after-a-crash).

`MessageRequest.OutputSchema` accepts a JSON Schema as `json.RawMessage`. `MessageResult.Output` carries the validated JSON value, and `OutputError` explains exhausted validation attempts; the turn still completes and `Message` holds the final text. `MessageRequest.Timeout` sets an overall duration for the turn and its child work, rounded up to whole seconds, with a maximum of 24 hours. Zero sets no deadline, because an embedded runtime has no deployment-wide turn timeout. Both settings require a new root turn and are refused on messages to a child. While a turn is active, a message that carries either one is not queued: Send returns an error matching `commerr.ErrConflict`. When the deadline passes, the turn stops and Send returns an error matching `peen.ErrTurnTimeout`. The absolute deadline survives continuation and recovery. [Structured output and turn deadlines](websocket-api.md#structured-output-and-turn-deadlines) describes the same rules over the wire protocol.

SystemPrompt uses PromptModeAppend or PromptModeReplace for one message. BaseSystemPrompt and AppendSystemPrompt configure the runtime; absent values retain the deployment prompt files and embedded default. An explicit AppendSystemPrompt replaces file-based append text while preserving the selected base. CompactionPrompt configures the summarizer.

A sink passed to Send receives ordered events for that turn. Returning an error aborts the turn. Legacy Runtime.Message, Stream, ListMessages, Details and Cancel address the initial session.

## Replay and control

All record types belong to `pkg/peen`. Reads return bounded pages with HasMore; increment Offset by the returned page size until it is false. Zero limit takes the default. Negative limits, offsets and cursors fail validation.

| Surface | Methods |
| --- | --- |
| Session state | Details, Cancel, Messages, Turns, Events |
| Compaction and prompts | Compactions, Compaction, ContextSnapshot, PromptSnapshot |
| Provider work | ModelRuns, ModelRunCalls |
| Notices | PublishEvent, Notices |
| `session.Jobs()` | List, Output, Signals, Signal |
| `session.Agents()` | List, Get, Events, Messages, Compactions, Compaction, Cancel, Send |

Job output and child events use sequence cursors; continue from NextCursor. Job signals accept `stop` or `kill`. Agent filters include `waiting`, `interrupted` and a direct parent run ID or `root`. Every record lookup checks the owning session. Cancel pauses unfinished session workflows and interrupts their activities. Paused work stays stopped until explicit continuation, while unrelated messages may start another turn. Cancelling an active foreground command kills its process group; commands whose running job handles already returned stay detached until signalled or the runtime closes.

Filters and controls accept the owned constants directly, including JobStateExited, JobStreamStdout, JobSignalStop, AgentRunStateCompleted and DeliveryQueue. AgentRunStateWaiting selects waiting children; their stored state remains AgentRunStateRunning.

PublishEvent validates the external event type, delivery mode, summary and data bounds. External events cannot impersonate reserved job or agent notices. Model cost amounts are decimal strings; optional timestamps and IDs remain optional in replay records.

## Live subscriptions

`session.Subscribe(ctx)` validates the session and returns a Subscription whose Events channel receives subsequent root, wake and child events, including children that outlive their launching turn. Each event carries its session and request IDs. Subscriptions are independent of a Send sink.

Call `subscription.Close()` when finished. Slow readers lose events once the configured buffer fills; Dropped counts the loss. Recover persisted records through Events and the child replay methods. Runtime.Close closes all subscription channels without waiting for readers. Cancelling the context used to create a subscription does not close it.

The root's ask tool publishes `question.asked`. Read it through Subscribe and answer with a later Send. Child questions appear in agent records and events; use To or Agents.Send to answer the child. See [agent messaging](agents.md).

## Extension points

Options.Tools supplies custom Go handlers with a name, description and self-contained JSON object schema. Peen validates the schema at construction and each call's arguments before the handler runs. A custom tool with a built-in name replaces it. Hooks, tool timeouts, metrics, result bounds and agent allowed-tools apply to custom tools too. Session tools `sendMessage`, `waitMessages`, `stopAgent`, `ask`, `searchExecutions`, `readExecution`, `resumeExecution` and `resolveExecutionActivity` remain reserved and available independently of workspace tool restrictions. DisableTools removes selected workspace tools.

Options.Hooks maps a lifecycle event to a Go callback. File actions execute first, then the callback. Return HookOutcome with a denial, injected messages or external notices. A callback error denies the operation. Inputs contain the same lifecycle IDs, paths and JSON payloads as file hooks. See [hook events and actions](hooks.md).

Options.ModelResolver resolves qualified model references at turn time. It replaces the static map and must return a non-nil client and a model ID. Default and compaction references are validated during construction.

Options.Harness supplies immutable maps of relative filenames to content. Each layer may contain AGENTS.md, `.agents/rules/`, skills, agents, event handlers and hooks.yaml; later layers override earlier names. `runtime.Harness(ctx, workspace)` returns the resolved instructions, catalogue, hooks, manifest and warnings. Memory layers follow filesystem discovery. Runtime turns and `changeDirectory` resolve only the current directory and its ancestors. `runtime.Harness` keeps its explicit inspection behavior, including scoped descendant AGENTS.md files. See [directory changes](harness.md#when-it-is-read). Skill content is retained in the resolved snapshot; sibling resources must also be available through the workspace filesystem if a tool needs them.

Options.CommandRunner supplies a `commander.Commander` used for commands, supervised jobs and executable hook actions. The implementation owns execution isolation, honours cancellation for hook commands, and closes its output streams after completion. Hook output is collected with bounded buffers. Jobs retain the normal lifecycle, durable output and signal handling.

## Filesystems

| Adapter | Behavior |
| --- | --- |
| `peen.OSFS(directory)` | Full host filesystem access, with directory as the default workspace. Ancestor harness layers apply. |
| `peen.RootFS(directory)` | os.Root confines reads and atomic mutations to the directory. Absolute paths and root escapes fail. The caller closes the adapter after the runtime. |
| `peen.FromIOFS(files)` | Read-only adapter for io/fs.FS. The underlying filesystem defines its own containment. os.DirFS alone does not prevent symlink escapes. |

Supply an adapter as Options.Filesystem. A virtual filesystem also requires a stable WorkspaceID for durable session identity. File tools and harness discovery use relative paths under its root. Configuration, SQLite, hook state and audit files stay in host directories. No ancestor above a virtual root enters the harness. Opening another logical workspace ID with the same runtime addresses the same supplied filesystem with an independent transcript.

Virtual workspace SYSTEM.md, APPEND_SYSTEM.md and COMPACTION.md are read through the adapter. Explicit prompt values take precedence. Process and job tools and executable hook actions are disabled for a virtual workspace unless CommandRunner is supplied. A custom runner is responsible for mapping relative paths to its own execution environment.

Custom writable adapters must implement atomic replacement and exclusive creation or rename, preserve file modes, return standard io/fs errors, and provide a stable RealPath for aliases. File tools retain their read-before-change ledger and stale-content hashes.

## Limits and telemetry

The [option mapping](embedding-options.md) lists deployment equivalents and defaults. ToolLimits, AgentLimits, HarnessLimits and EventLimits expose the corresponding in-process bounds. Zero values use their runtime defaults. Individual options cover concurrency, queue sizes, model request and tool timeouts, stored messages, prompt size, compaction and wake rates. `AskTimeout: 0` has no independent timeout. MaxConcurrentTurns and MaxEventWakesPerHour accept a negative value to disable their bound. A submitted root retains its turn slot if its caller cancels without Stop. Restored roots acquire the same shared capacity before preparing work. Completion and explicit pause release that capacity; children keep their separate run limit.

DisabledCoreSkills and DisabledCoreAgents remove selected embedded definitions. DisableCoreInstructions leaves out Peen's embedded AGENTS.md, DisableBaseSystemPrompt leaves out the embedded base prompt, and RootAgent set to NoRootAgent runs the root with no agent instructions, so a runtime can start from a blank agent. AutoEvolve tells the agent to save the rules and skills it learns in the workspace's `.agents/learned`. LearnedDirectory, which defaults to `.agents/learned` in ConfigDirectory, is the global learned directory every session reads while AutoEvolve is on, and WritableLearnedDirectory tells the agent it may save there too. MaxSystemPromptPercent refuses a turn whose system prompt is estimated at more than that share of MaxContextTokens, 25 percent when zero, and a negative value turns the check off. CompactionMode is summarize when empty, and CompactionTargetPercent is 50 when zero and off when negative. Logger selects a runtime-local slog sink while preserving request and session scope. AuditLog enables a private daily JSON sink with a whole-day retention duration. MetricsRegisterer receives an owned Peen collector which Close unregisters. Separate runtimes need separate registries, or registerers with distinct constant labels, to avoid duplicate descriptors.

See the executable examples in [`example_test.go`](https://github.com/psyb0t/peen/blob/main/pkg/peen/example_test.go) and [development checks](development.md).
