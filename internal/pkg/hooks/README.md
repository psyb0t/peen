# hooks

Package `hooks` runs the hook groups of one resolved harness snapshot at an agent lifecycle point. Given an `Invocation` (the event, the tool, the affected paths, the input), it selects the groups and actions that match, runs them in order, and returns the text to inject or an error that denies the operation. It does not parse or validate `hooks.yaml` (that is `internal/pkg/harness`), decide when an event fires, or turn injections into model messages (both are `internal/pkg/agent`).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/hooks`.

Importers, found with grep at this revision:

- `internal/pkg/agent` builds a `Runner` per turn and per directory scope (`toolhooks.go`, `directoryharness.go`), runs lifecycle and tool events through it, and reads `Outcome`, `ErrDenied`, and `DenialError`.
- `internal/pkg/worker/run` calls `DefaultStateRoot` to place hook state next to the worker's socket.
- `pkg/peen` wires an embedder's command runner through `WithCommander`, passes its Go callback, and calls `DefaultStateRoot`.

Inside Peen it depends on `internal/pkg/harness` (the hook types and the snapshot), `internal/pkg/events` (publishing and validating session events), `internal/pkg/pathglob` (path matchers), `internal/pkg/config` (`OperatorBinDirectory`), `internal/pkg/metrics`, and `internal/pkg/runtimecontext` (the logger). The optional process backend is `github.com/psyb0t/commander`.

## How it works

`New(Options)` copies the snapshot's hook list and fixes the execution policy: the workspace, the default command timeout (30 seconds when unset), the output bound (64 KiB when unset), the command runner (the package's own `runCommand` when unset), the event publisher, and the state root. Without `StateRoot` the state root is `<config root>/hook-state`. `New` fails when the workspace is empty or no state root can be derived.

`Runner.Run(ctx, invocation)` is serial:

1. It overwrites `invocation.Workspace` with the runner's workspace.
2. For each hook group in snapshot order whose event equals the invocation's event and whose `match` passes, it runs the group's actions in order. An action with a `when` matcher that does not pass is skipped.
3. After all groups, it calls the Go callback when one is set, appends its injections, and publishes the events it returned.

Every group from every layer runs. The runner does not read `harness.Hook.ConfigLayer`, and there is no switch that turns off workspace hooks.

Matching (`matches`): `tool` is an exact name. `path`, `extensions`, and `root` pass when at least one affected path lies inside the base (the workspace, or `root` resolved against it), has one of the extensions, and matches the glob on its slash-separated relative path. `input` maps JSON Pointers to checks on the invocation input: `exists`, `equals` (both sides compared as encoded JSON, so `true` and `"true"` differ), and `regex` (matched against the value formatted with `fmt.Sprint`). A pointer walks objects only.

Actions (`runAction`):

- `inject` returns the action's message.
- `deny` returns a `DenialError` with the action's reason.
- `emitEvent` publishes a session event. It needs a publisher and a session ID, validates the delivery, refuses event types Peen reserves, and enforces the publisher's size limits before publishing.
- `command` runs an executable. The runner estimates context tokens when the caller did not, creates the session's private state directory (mode 0700) under the state root, and sends the invocation as one JSON object on stdin. The executable is started from an argument list, never a shell. Its working directory is the workspace or the action's `workingDir`. Its environment is `PATH` plus the action's `environment`, with the configuration directory's operator bin directory prepended to `PATH` when that directory exists. The process environment is not inherited. Output over the bound, a non-zero exit, or the timeout fails the action. Empty or non-JSON stdout has no effect. JSON stdout is decoded strictly into `decision`, `reason`, `message`, and `events`: the events are published first, then `deny` returns a `DenialError`, and otherwise `message` is injected.

Failure policy (`runHookActions`): an error that matches `ErrDenied` always stops the run and is returned. Any other action error is governed by `onFailure`: `continue` records it and moves on, `deny` stops. Without `onFailure`, a failure stops the run for events that precede their operation (`pre...`, `sessionStart`, `turnStart`) and is recorded for every other event. A recorded failure logs a warning and publishes a `hook.action.failed` event.

Concurrency and state: a `Runner` is a value with no locks and no mutable fields. `Run` executes groups and actions one after another. The only persistent state is the per-session directory under the state root, which the runner creates and the hook commands own. Each `Run` logs its lifecycle at debug level and records one metric when at least one group matched.

`WithCommander` adapts a `commander.Commander` as the command runner. It streams stdout and stderr through bounded buffers while a goroutine waits for the process, and reports the context error when the context ended.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Options` | Input to `New`: snapshot, workspace, timeout, output bound, publisher, command runner, state root, Go callback, context token counter, metrics. |
| `New(Options) (Runner, error)` | Builds the runner for one snapshot. |
| `Runner.Run(ctx, Invocation) (Outcome, error)` | Runs every matching group and action for one event. |
| `Invocation` | One lifecycle occurrence: event, IDs, tool, call ID, workspace, affected paths, input, result, error, state directory, context tokens. It is the JSON a command receives on stdin. Zero IDs are omitted. |
| `Outcome` | `Injections` to make model-visible. `Events` is read only from a callback's outcome. |
| `Callback` | A Go function that runs after the file actions at every event. |
| `CommandRunner`, `CommandInput` | The seam for starting an executable, and its arguments. |
| `WithCommander(commander.Commander) CommandRunner` | A command runner on the embedder's process backend. |
| `ContextTokenCounter` | Estimates the active request's input tokens for a command's stdin. |
| `EventPublisher` | Alias of `events.Publisher`. |
| `DefaultStateRoot(root)` | `<root>/hook-state`, or empty for an empty root. |
| `ErrDenied`, `DenialError` | The denial sentinel, and the error that carries the exact model-facing reason. Read the reason with `errors.As`. |
| `ErrCommandOutputLimit`, `ErrEventUnavailable`, `ErrInvalidContextTokens` | Other sentinels. |

Unexported pieces a maintainer needs to know:

- `runCommand` is the default command runner, built on `os/exec` with `limitedBuffer` for stdout and stderr. It runs unless `Options.RunCommand` is set, and at this revision only `pkg/peen` sets one.
- `commandEnvironment` builds the child environment from `PATH` and the declared variables only.
- `operatorCommand` and `operatorExecutable` put the operator bin directory first and resolve a bare command name there, because `exec` looks a name up before it applies the child's environment.
- `decodeCommandDecision` implements the command output protocol.
- `publishEvent` is the one path for hook-emitted events. `recordActionFailure` publishes `hook.action.failed` directly.
- `isPreEvent` derives the default failure policy from the event name.
- `sessionStateDirectory` creates and re-protects the state directories on every command.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | The package comment, defaults, `Options`, `Invocation`, `Outcome`, `CommandInput`, the function types, and the command decision shapes. |
| `runner.go` | `Runner`, `New`, `Run`, action execution, the failure policy, event publishing, the default `runCommand`, and all matching. |
| `operatorbin.go` | Per-action timeout resolution and the operator bin lookup. |
| `commander.go` | `WithCommander` and bounded output draining. |
| `errors.go` | Sentinels and `DenialError`. |
| `runner_test.go` | Runner behavior: layer order, command stdin and decisions, state directories, event validation and limits, failure policy, the native command runner's output cap, environment, and timeout, `isPreEvent`. |
| `types_test.go`, `operatorbin_test.go`, `commander_test.go` | Invocation JSON, the operator bin lookup on both backends, and the commander backend's output, limit, and cancellation. |

## Rules for changing it

- Hook commands start from an argument list. Never route a hook command through a shell.
- Keep the child environment to `PATH` plus the declared variables. `TestRunCommandDoesNotInheritProcessSecrets` holds this. A hook command must never receive `PEEN_API_TOKEN` or a provider key from the process environment.
- A denial must stay a denial. Anything wrapping `ErrDenied` skips the `onFailure` policy, so wrap `ErrDenied` only for a real refusal, and return deny reasons through `DenialError` so callers do not parse them out of a formatted chain.
- Hook-emitted events are outside input. Keep `events.ValidateExternalType`, `ValidateData`, and the size check in `publishEvent`, so a hook cannot publish Peen's own `job.` and `agent.` events or an event the bus would cut.
- The default failure policy comes from the event name in `isPreEvent`. A new hook event in `harness.HookEvents()` is covered by `TestIsPreEventCoversEveryHookEvent`; check that its default is the one you want.
- The stdin object and the stdout protocol are a public contract described in `docs/hooks.md`. Change `Invocation`'s JSON tags, `commandDecision`, or `decodeCommandDecision` together with that page. JSON keys are camelCase names Peen owns; see `.agents/rule-details/naming.md`.
- State directories stay mode 0700 and one per session. Workers pass their own `StateRoot`, because a Docker worker's configuration directory is mounted read-only.
- Validation of `hooks.yaml` belongs in `internal/pkg/harness`. The runner trusts the snapshot and treats an unknown action type as a denial.
- `.agents/rule-details/security.md` applies to this package. `.agents/rule-details/go.md` and `.agents/rule-details/go-tests.md` apply to the code and tests.
- `make test-unit` runs this package's tests, and `make lint` must be clean.
