# retention

Package `retention` keeps Peen's SQLite files from growing without limit. It prunes the step data of old terminal executions, rewrites older rows into the current compact form, deletes content blobs nothing references, returns free pages to the file system, and converts an old file to incremental auto vacuum. A `Runner` calls those pieces on a timer, one bounded step after another.

## Contents

- [Where it sits](#where-it-sits)
- [How it works](#how-it-works)
- [Main types and functions](#main-types-and-functions)
- [Files](#files)
- [Rules for changing it](#rules-for-changing-it)

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/retention`.

Callers:

- `internal/pkg/services/control-core/retention.go` builds the production operations with `NewOperations`, starts a `Runner` over the service context, stops it in `closeCore` before SQLite closes, and calls `ConvertOnStart` when `PEEN_VACUUM_ON_START` is set.
- `pkg/peen/retention.go` starts the same `Runner` for a runtime with a file-backed store, and stops it in `Runtime.Close` before the handle closes. `peen exec` and a runtime with `InMemoryStore` start none: a one-shot run lives for seconds and an in-memory store has no file to shrink.

It imports `internal/pkg/db` (the handle, `WorkflowStorage`, the content blob store, `FollowWorkflowChain`), `internal/pkg/db/models` and `repositories`, `internal/pkg/session` (`PruneEndedTurnDeltas`, `PruneAgentRunDeltas`), `internal/pkg/contentblob`, `internal/pkg/metrics`, and `internal/pkg/runtimecontext`. It uses `github.com/psyb0t/go-workflows` for `RemoveWorkflowInstance`.

## How it works

### The runner

`NewRunner` validates its options and builds a `Runner`. `Start` launches one goroutine. It waits `FirstPassDelay`, which is 10 minutes or one interval when that is shorter, runs a pass, then waits `PEEN_RETENTION_INTERVAL` after each pass ends. `Stop` cancels the goroutine's context and waits, so no pass is running when it returns and none starts afterwards. A `Runner` stopped before it started never starts. The time source is a `Clock`, so tests drive the timer.

`Pass` runs the steps in this order and logs one `retention pass` record at the end with the counts and the duration:

1. `pruneTurnDeltas` calls `session.Store.PruneEndedTurnDeltas` in calls of 10,000 rows. A call that deletes nothing may only have walked part of the ended turns, so the step stops after 20 empty calls in a row. The same step then does the same with `PruneAgentRunDeltas` for the delta events of ended child agent runs, from the same budget. A failure in one does not stop the other.
2. `pruneExecutions` calls `PruneExecutions` with a cutoff of now minus `Retention`, 50 executions per call, while a call prunes a full batch. It is skipped when `Retention` is zero.
3. `recompact` calls `Recompact` in calls of 200 rows per column. It stops when a call examined nothing and had nothing left, which also sets the flag that lets the sweep run. A call that ended the last column but examined rows is followed by one more call.
4. `sweepBlobs` calls `SweepBlobs`, 2,000 blobs per call, while it reports more. It does not run until recompaction has finished, and `ErrSweepNotReady` during the startup grace is not a failure: the pass notes it and tries again later.
5. `vacuum` calls `IncrementalVacuum` for each target, 2,000 pages per call, while a call releases a full batch.

Every looping step also stops after `DefaultStepBudget`, 30 seconds. A step that returns an error is logged as `retention step failed` with `step` and `err`, the pass counts it in `FailedSteps`, and the next step still runs. An error that only says the context ended is a clean stop and is not logged. The pass counts go to `peen_retention_removed_total` through `metrics.RetentionRemoved`.

The pieces batch their own writes, so the runner never holds the single writer connection for longer than one batch. It adds no lock of its own.

### Pruning executions

`PruneExecutions` deletes the activity and event rows and the go-workflows chain of terminal executions whose last write is before the cutoff, oldest first. It removes the chain's executions through `backend.RemoveWorkflowInstance`, newest first, and deletes the rows in batches of 100. The `executions` row stays. An instance that is still active is skipped, a failure of one execution goes into the result and the pass moves on, and a cancelled context returns the partial result. The selection query returns only executions that still hold rows, so a pruned execution is not selected again.

### Recompaction

`Recompact` reads the rows of each compacted column whose stored text is at least `contentblob.MinBlobBytes` long, in primary key order after a cursor kept in `RecompactState`. It compacts each with the current compactor, checks that expanding the result gives the old text byte for byte, and writes it only while the column still holds exactly the text that was read. The state lives as long as the process, so a column that reached its end is not read again until a restart.

Rows of an execution that is completed, failed, cancelled, or paused qualify. A running, queued, or reconciling execution is never read. A terminal execution's rows are final. A paused execution can be resumed at any moment, and the resume writes new rows and can complete a step that was in flight, so each batch is safe in two ways:

- The write transaction first reads the state of every execution in the batch again and drops the rows of one that is no longer paused or ended, so a resume between the read and the write wins. The writer connection is single, so no write lands between that check and the swap.
- Each swap names the text that was read in its `WHERE` clause. A row a writer changed in between is left as the writer saved it, and nothing is lost. Every reader goes through the expansion callback, which restores the same bytes from the old form or the new one, so a reader never sees a difference.

The new blobs are inserted in the swap's transaction through the handle, which records them as recent writes. The sweep skips recent writes for the grace period, and it does not run until recompaction has gone through every row. A row dropped by either check leaves its new blobs unreferenced for the sweep.

Recompaction never rewrites `workflows.db`. go-workflows reads and writes its attributes itself, and the sweep only reads them to mark the blobs they name. Model runs and model calls are judged by their own run and turn state, as before, not by an execution.

### Blob sweep

`SweepBlobs` marks every 64 digit hash found in the compacted columns, the image lists, and the workflow event payloads of `workflows.db`, follows references from blob to blob, and deletes the unmarked blobs that the handle did not write within `DefaultBlobGrace`, 10 minutes. Before 10 minutes have passed since the database was opened it returns `ErrSweepNotReady`, because blobs from an earlier process are not in the recent-write set. A mark older than an hour deletes nothing.

### Vacuum

`IncrementalVacuum` runs `PRAGMA incremental_vacuum` on a file whose `auto_vacuum` mode is incremental and returns how many pages it released. `ConvertToIncrementalVacuum` switches an older file with one full `VACUUM`, which needs free disk space of about the file's size and blocks every writer for its duration. `ConvertOnStart` runs it over a list of files, logs each file's size before and after, and returns the first failure so the controller refuses to start.

## Main types and functions

- `Runner`, `NewRunner`, `RunnerOptions`, `Start`, `Stop`, `Pass`, `FirstPassDelay`, `PassSummary`.
- `Operations`, `VacuumTarget`, `NewOperations`: the steps a pass calls. A nil field skips its step.
- `Clock`, `Timer`: the time source.
- `PruneExecutions`, `ExecutionDeps`, `NewExecutionDeps`, `ExecutionPruneResult`.
- `Recompact`, `RecompactDeps`, `RecompactState`, `RecompactResult`.
- `SweepBlobs`, `SweepDeps`, `SweepResult`, `ErrSweepNotReady`, `DefaultBlobGrace`.
- `IncrementalVacuum`, `ConvertToIncrementalVacuum`, `ConvertOnStart`, `ConvertTarget`.

## Files

| File | What is in it |
| --- | --- |
| `doc.go` | The package comment. |
| `runner.go` | `Runner`, its options and clock, `Pass`, and the five steps. |
| `operations.go` | `NewOperations`: the production steps over one `db.Handle` and `session.Store`. |
| `executions.go` | `PruneExecutions`. |
| `recompact.go` | `Recompact` and its per-column queries. |
| `blobs.go` | `SweepBlobs`, the mark and the sweep. |
| `vacuum.go` | `IncrementalVacuum` and `ConvertToIncrementalVacuum`. |
| `startup.go` | `ConvertOnStart`. |
| `runner_test.go` | Step order, first-pass delay and interval, zero retention, a failing step, the sweep gate, budgets, metrics, stopping on cancel, and no pass after `Stop`, all with a fake clock and fake operations. |
| `operations_test.go` | A pass over real `peen.db` and `workflows.db` files. |
| `startup_test.go` | `ConvertOnStart` converts, leaves a converted file alone, and stops at a failed `VACUUM`. |
| `executions_*_test.go`, `recompact_test.go`, `blobs_test.go`, `vacuum_test.go`, and the fixtures | The pieces against real SQLite files. |

## Rules for changing it

- A step is bounded by rows, by pages, and by its time budget. Never add a step that holds the writer connection for a whole table.
- An error in one step never stops the next. Log it with the step name and keep going. Only a cancelled context ends a pass early.
- The sweep needs `Recompact` to have gone through every row and the startup grace to have passed. Do not remove either gate: the sweep deletes blobs a row that is not yet recompacted may still need.
- A new compacted column goes into the `Recompact` column list and into the sweep's marking queries in the same change.
- Metric kinds are a closed set in `internal/pkg/metrics`. Read its README before adding one.
- `Stop` must return before the databases close. Both callers do that, and a test keeps it true.
- Run the runner tests with `-race`. They use a fake clock, never `time.Sleep` for a schedule.
