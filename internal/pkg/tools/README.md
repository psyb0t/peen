# tools

Package `tools` implements the host tools an agent calls during a turn: listing, searching, reading, writing, editing, patching, moving, and removing files, creating directories, fetching a web page, and running shell commands as supervised jobs. It holds the behavior and the bounds of those tools. It does not hold their names, JSON schemas, or model-facing descriptions, it does not wrap or truncate results for the model, and it does not persist anything itself. Those live in `internal/pkg/agent`, which adapts each method here into a registered tool.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/tools`.

Callers:

- `internal/pkg/agent` is the main caller. `runtime.go` builds one `Executor` and `JobExecutor` per turn and one `JobRegistry` per session, and shuts the registries down. `tools.go` registers each method as a tool and attaches the tool call ID with `ContextWithToolCallID`. `toolhooks.go` uses `ResolvePath` and `ApplyPatchPaths` to tell hooks which paths a call touches. `runtimeconfig.go` maps `PEEN_` settings onto `Limits`. `durablejobobserver.go` implements `JobObserver` over the session store. `jobsapi.go` signals a live job through `SignalContext` for the runtime's job API. `launchagent.go`, `directoryharness.go`, `childrecovery.go`, `rootrestoration.go`, `directoryworkflow.go`, and `roottoolactivity.go` use `Fork`, `ForAgentRun`, `AtCanonicalDirectory`, `SnapshotObservations`, and `RestoreObservations`.
- `pkg/peen` converts its public `ToolLimits` to `Limits` with a direct struct conversion (`options.go`, `runtime.go`) and validates it with `ValidateLimits`.
- `tests/api/childagents_test.go` decodes a `RunCommandOutput`.

Inside Peen it depends on `internal/pkg/workspacefs` (the filesystem interface and the host and virtual adapters), `internal/pkg/events` (job completion notices), `internal/pkg/metrics` (job counters), and `internal/pkg/runtimecontext` (the logger). Outside Peen it uses `github.com/psyb0t/commander` to run processes, `github.com/ledongthuc/pdf` for PDF text, `golang.org/x/net/html` for web pages, and `golang.org/x/sys/unix` for `renameat2`.

## How it works

### The executor and paths

`NewExecutor` builds an `Executor` for one turn from `Options`: a filesystem, a workspace directory, a protected directory, limits, and the base environment for commands. Zero limits take their defaults and the result is validated.

Every tool argument goes through `resolvePath`. On a host filesystem an empty path is the workspace, `~` and `~/...` expand to the worker user's home, a relative path joins the workspace, and an absolute path is cleaned and used as given. The workspace is a default directory, not a boundary: `..`, absolute paths, and symlink targets all resolve and are used. On a virtual filesystem (`Options.Virtual`) absolute paths are refused and the joined path must pass `workspacefs.ValidPath`, so a path cannot leave the adapter's root.

### The observation ledger

The executor keeps a ledger of the paths this turn has seen, keyed by the path's real path so a read through a symlink satisfies a later change through another spelling. An entry is either a bare sighting (`observe`, from `listFiles`, `searchText`, `makeDirectory`) or a sighting with the SHA-256 of the file's whole content (`observeContent`, from `readFile` and from every successful write). A bare sighting never replaces a hashed one.

Mutations check the ledger before they touch the disk:

- `writeFile` on an existing file, `editFile`, `applyPatch` update, move, and delete, `movePath` on a regular file, and `removePath` on a regular file call `requireObservedContent`. It fails with `ErrNotObserved` when the path was never seen, `ErrHashRequired` when it was only listed, and `ErrStaleHash` when the file's current bytes no longer hash to the recorded value.
- `writeFile` and `removePath` also compare the caller's `expectedSha256` to the current bytes.
- `movePath` and `removePath` on a directory, symlink, or other node need only a bare sighting.

`SnapshotObservations` and `RestoreObservations` carry the ledger across a worker restart. Restore validates every entry and replaces the ledger only when all of them pass.

### Locking

Every mutating method takes `Executor.mutation` for its whole read, check, and write sequence, so two tool calls in one parallel round cannot both pass a stale-content check. `AtDirectory` forks share that same mutex. The ledger has its own `observedMutex`. Reads (`readFile`, `listFiles`, `searchText`, `webFetch`) take no mutation lock.

### Reading

`ReadFile` picks a reader by extension. An image extension (`.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`) reads the file whole up to `MaxImageBytes`, checks that the bytes are that format, and returns them in `Image`. A `.pdf` reads the file whole up to `MaxPDFBytes`, extracts text page by page with a marker line before each page, and windows that text. Anything else is streamed once: the first 8000 bytes are sniffed for binary content, every byte is hashed, every line is counted, and only the requested window is kept. A window ends at `Limit` lines or before the line that would pass `MaxReadBytes`. A window whose first line is itself longer than `MaxReadBytes` is refused. `Content` carries a six-column line number and a tab before each line and a final range note.

### Writing

Host writes go through a temporary file in the destination directory, `fsync`, `chmod`, and a rename, then a best-effort directory sync. Replacing a file follows a symlink to its target and keeps the file's permission bits. Creating a file uses `renameat2` with `RENAME_NOREPLACE`, so a file that appeared after the existence check is never overwritten. Because a replacement is a new inode, hard links to the old file are not updated and the file's owner becomes the worker user. Virtual filesystems use the adapter's `WriteFileAtomic` and `CreateExclusive` instead.

`EditFile` matches every `old` text against the original content, requires exactly one match each, refuses overlapping ranges, and writes once. `ApplyPatch` parses the `*** Begin Patch` envelope, prepares every action against the current disk state (path conflicts, observations, hunk matches, byte limits) before the first write, then applies the actions in order. Each file write is atomic. The patch as a whole is not: a failure partway returns the completed files, their diff, and the error. Diffs print every line of a hunk's old range with `-` and every line of its new range with `+`. Context lines are not marked with a leading space.

### Commands and jobs

`JobExecutor` embeds `*Executor` and adds a session-scoped `JobRegistry`. `RunCommand` validates its input, then `JobRegistry.Start` runs `/bin/sh -c <command>` through commander in its own process group, with a context detached from the caller. The order in `Start` matters:

1. Commander subscribes the stdout and stderr channels before the process starts.
2. Two relay goroutines start. Each has a reader that drains its channel into an unbounded in-memory queue, so commander never drops a line because the store is slow.
3. `JobObserver.JobStarted` persists the job. If that fails the job is killed and never registered.
4. The relays are released and record queued lines in batches of at most 10000 lines or 1 MiB: first `JobObserver.JobOutput`, then the in-memory ring buffers. A failed output write marks the job failed and kills it.
5. The job is registered and a monitor goroutine waits for the process and both relays, then `finalize` sets the terminal state, calls `JobObserver.JobFinished`, publishes the completion event, records metrics, and closes `Done`.

A foreground `RunCommand` waits up to its timeout. When the command finishes inside the wait, the result carries the outcome and no event is published. When the wait ends first, `Release` hands the job over to the event path and the result is a running job handle. When the caller's context is cancelled during the wait, the job is killed and the call returns the cancellation error. A background call returns the handle at once. A returned handle survives the turn.

Each stream has a `jobBuffer`, a ring bounded by `MaxJobOutputLines` and `MaxCommandOutputBytes`. Lines get permanent sequence numbers starting at 0, so a cursor stays valid after eviction and a read reports how many lines were lost before it. `ReadJobOutput` reads forward from a cursor. `RunCommand` and `WaitJob` return the newest `MaxReadJobOutputLines` lines and report how many buffered lines they skipped.

`SignalJob` persists the request through the observer, then sends SIGTERM with escalation to SIGKILL after `JobStopGracePeriod` (`stop`) or SIGKILL at once (`kill`) from a goroutine. It reports the state at the time of the call. `JobRegistry.Shutdown` stops every running job the same way and waits for each to finalize, or for its context.

The registry keeps every job it started for the life of the session's worker. Nothing removes a finished job.

### Forks

`Executor.AtDirectory` returns a new executor at another directory with a copy of the ledger, the same mutation lock, and the original protected directory. `JobExecutor.Fork` does the same with an empty ledger, for a child agent. `JobExecutor.ForAgentRun` returns a shallow copy that attributes its jobs to another agent run. All of them share the one `JobRegistry`.

### Web fetch

`WebFetch` sends one GET from the worker's network, follows redirects that stay on `http` or `https` and fails at the tenth, reads at most `MaxFetchBytes`, and returns HTML reduced to text with link targets, other text formats as they are, and an error for any other content type. It sets no timeout of its own. The caller's context bounds it.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Options`, `NewExecutor` | Construction of the per-turn executor. `ProtectedDirectory` defaults to `Workspace`. A nil `Environment` means the process environment. |
| `Executor` | The file tools: `ListFiles`, `SearchText`, `ReadFile`, `WebFetch`, `WriteFile`, `EditFile`, `ApplyPatch`, `MovePath`, `MakeDirectory`, `RemovePath`. Also `Workspace`, `Limits`, `ResolvePath`, `Observed`, `AtDirectory`, `SnapshotObservations`, `RestoreObservations`. |
| `JobExecutor`, `NewJobExecutor` | The executor plus `RunCommand`, `ListJobs`, `ReadJobOutput`, `WaitJob`, `SignalJob`, `AtDirectory`, `AtCanonicalDirectory`, `Fork`, `ForAgentRun`. |
| `JobRegistry`, `NewJobRegistry` | Owns a session's jobs: `Start`, `Get`, `List`, `Signal`, `SignalContext`, `Shutdown`, `SetObserver`, `SetCommandRunner`. |
| `Job`, `JobSnapshot` | One supervised process and a race-free copy of its fields. `Done` closes when the job is final. `Release` ends a foreground wait. |
| `JobObserver`, `JobOutputRecord` | The persistence hook the registry calls before it exposes a start, output, signal, or finish. |
| `EventPublisher` | Alias of `events.Publisher`, used for `job.exited`, `job.signalled`, and `job.failed` notices. |
| `Limits`, `DefaultLimits`, `ValidateLimits` | Every bound. A zero field takes the default and a negative one is refused. |
| `ApplyPatchPaths` | Parses a patch and returns its source and destination paths without touching the filesystem. |
| `ContextWithToolCallID` | Attaches the tool call ID that `RunCommand` records on the job. |
| `ObservedPath` | One ledger entry in a snapshot. |
| Input and output structs in `types.go` | The JSON shapes of every tool. The job results keep `stderr` and `stdout` as their last fields so a result cut by the tool result cap loses output, not status. |
| Errors in `errors.go` | The package sentinels. `wrapPathError` also joins `commerr.ErrNotFound`, `ErrAlreadyExists`, or `ErrPermissionDenied` and keeps the operating system's error text. |

Unexported pieces worth knowing:

- `resolvePath`, `observationKey`, `requireObserved`, `requireObservedContent` in `executor.go` are the path and ledger rules every tool shares.
- `readRegularFile` in `filesystem.go` is the bounded whole-file read used before every mutation. `lineWindow` in `read.go` is the streamed reader.
- `writeFileAtomic`, `writeNewFileAtomic`, `renameNoReplace`, `isBinaryPrefix`, and `wrapPathError` in `fsutil.go` and `rename_noreplace_linux.go`.
- `parseApplyPatch` in `applypatch_parser.go`, `applyPatchHunks` in `applypatch_lines.go`, and `preparePatch` and `applyPreparedPatch` in `applypatch.go`.
- `unifiedDiff` and `boundDiff` in `diff.go`.
- `relayJobStream`, `jobOutputQueue`, `recordOutputBatch`, `monitor`, `finalize`, `classifyJobResult`, and `exitCodeFromWaitError` in `job.go`. The last one reads the exit code out of commander's error text, because commander does not return it as a value.
- `jobBuffer` in `jobbuffer.go`, and `waitForJob` in `command.go`.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | Tool input and output structs, entry types, patch operations, job states, streams, and signals. |
| `errors.go` | Sentinel errors. |
| `limits.go` | `Limits`, the defaults, validation, and the two still-running notes the model reads. |
| `executor.go` | `Executor`, `NewExecutor`, path resolution, and the observation ledger. |
| `observations.go` | Ledger snapshot and restore. |
| `workingdirectory.go` | `AtDirectory`, `AtCanonicalDirectory`, and `Fork`. |
| `filesystem.go` | Bounded whole-file read and the host or virtual write dispatch. |
| `fsutil.go` | Hashing, binary sniffing, atomic writes, and filesystem error mapping. |
| `rename_noreplace_linux.go` | `renameat2` with `RENAME_NOREPLACE`. The only implementation, so the package builds on Linux only. |
| `list.go`, `search.go` | `listFiles` and `searchText`. |
| `read.go`, `readimage.go`, `readpdf.go` | `readFile` for text, images, and PDFs. |
| `write.go`, `edit.go`, `matchlines.go`, `diff.go` | `writeFile`, `editFile`, the line hints in match errors, and the diff renderer. |
| `applypatch.go`, `applypatch_parser.go`, `applypatch_lines.go` | `applyPatch`: prepare and apply, the envelope parser, and hunk matching. |
| `move.go`, `remove.go`, `directory.go` | `movePath`, `removePath`, and `makeDirectory`. |
| `webfetch.go`, `htmltext.go` | `webFetch` and the HTML to text reduction. |
| `command.go` | `runCommand`, the foreground wait, timeouts, and the command environment. |
| `job.go` | `Job`, `JobRegistry`, output relays, finalization, completion events, and `JobExecutor`. |
| `jobbuffer.go` | The per-stream output ring. |
| `jobtools.go` | `listJobs`, `readJobOutput`, `waitJob`, and `signalJob`. |
| `jobowner.go`, `jobshutdown.go` | `ForAgentRun` and `JobRegistry.Shutdown`. |
| `*_test.go` for the file tools | `applypatch_test.go`, `directory_test.go`, `edit_test.go`, `list_test.go`, `move_test.go`, `observations_test.go`, `read_test.go`, `readimage_test.go`, `readpdf_test.go`, `remove_test.go`, `search_test.go`, `webfetch_test.go`, `workingdirectory_test.go`, `write_test.go`. They run against temporary directories, `fstest.MapFS`, and `httptest`. |
| `*_test.go` for commands and jobs | `command_test.go`, `job_test.go`, `jobbuffer_test.go`, `jobowner_test.go`, `jobshutdown_test.go`, `jobtools_test.go`. They start real `/bin/sh` processes and read `/proc`. `command_test.go` also holds the shared test constructors. |

## Rules for changing it

- The tools are deliberately unconfined on a host filesystem. Do not add a path allowlist here and do not describe a tool as confined. The agent space is the isolation boundary. Read `.agents/rule-details/security.md` first.
- On a virtual filesystem the confinement is real and comes from `resolvePath` and `workspacefs.ValidPath`. Every new path argument goes through `resolvePath`, and every new filesystem call goes through `e.filesystem` or the `e.writeFileAtomic` and `e.writeNewFileAtomic` wrappers, never straight to `os`.
- Every mutation holds `e.mutation` across its read, check, and write, checks the ledger before writing, and records the new content hash after writing. A new mutating tool does all three.
- Creation never overwrites. Keep `renameNoReplace` and `CreateExclusive` on every create and move path.
- `RemovePath` refuses the workspace, the protected directory, and `/`. `AtDirectory` must keep passing the protected directory on, or a directory hop loses the guard on the session workspace.
- Only `JobRegistry.Start` runs a shell, and it takes the command as one argument to `/bin/sh -c`. The command's base environment is `Options.Environment`, which the runtime passes with secrets removed. Do not fall back to `os.Environ()` when a base environment was supplied.
- Never log command text, output, or environment. `logJobStarted` and the job events carry the purpose and identifiers only.
- A job's process context is detached from the caller on purpose. Only an explicit signal, `Shutdown`, a persistence failure, or a cancelled foreground wait ends a job.
- The observer is called before the in-memory state changes: start before registration, output before the ring buffer, signal before the signal is sent. Keep that order so live readers never see something the store does not have.
- `finalize` publishes the completion event before it closes `Done`. A waiter that wakes on `Done` relies on that.
- `exitCodeFromWaitError` and `classifyJobResult` depend on commander's error text and sentinels. Recheck them when commander is updated, and run `make test-stress`.
- `pkg/peen` converts its `ToolLimits` struct to `Limits` directly, so the two must keep identical fields in the same order. A new limit also needs a default, a zero check in `withDefaults`, an entry in `validate`, and, when it is configurable, a mapping in `internal/pkg/agent/runtimeconfig.go`.
- JSON keys in `types.go` are tool arguments and results the model and the API see. Read `.agents/rule-details/naming.md` and `constants.md` before adding or renaming one, and update `docs/tools.md` and the schemas in `internal/pkg/agent` in the same change.
- Error text and the notes in `limits.go` and `readpdf.go` reach the model. Read `.agents/rule-details/model-facing-text.md` before changing them.
- Go and test rules are in `.agents/rule-details/go.md` and `go-tests.md`.
- Test with `make test-unit`. After changing job or command code or updating commander, also run `make test-stress`, which repeats the fast command and job tests 200 times. `make test-coverage` runs before a release.

Two limits come from the `commander` library, not this package: a command's output stops after one line longer than 64 KiB, and every stderr line a job writes stays in memory until the job exits.
