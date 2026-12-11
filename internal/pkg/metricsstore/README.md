# metricsstore

The writer and reader for `metrics.db`. It queues the observations the controller's `metrics.Metrics` hands it, writes them in batches on one goroutine, deletes rows older than the retention, and answers the fixed summaries an agent can ask for. Telemetry is best effort here: a full queue or a failed write drops observations and counts them, and never reaches the turn that produced them. It does not open or migrate the database file (`internal/pkg/db` does), and it does not decide what may be recorded or who may read (`internal/pkg/metrics` does).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/metricsstore`.

Importers:

- `internal/pkg/services/control-core/controlcore.go`: `openMetricsStore` opens the storage with `db.OpenMetricsStorage`, calls `Start`, and installs the store as the registry's sink (`SetSink(store.Add)`) and summary reader (`SetSummaries(store)`). `closeMetricsStore` clears both and calls `Close`.
- `internal/pkg/control/core.go` holds the `*Store` in `Core.MetricsStore`.

It depends on `internal/pkg/db` (`MetricsStorage` and its generated query set), `internal/pkg/db/models` (`MetricObservation`) and `internal/pkg/metrics` (`Observation`, the summary types, the drop reasons and the drop counter).

An embedding program gets no `metrics.db`: `pkg/peen` does not import this package.

## How it works

### Writing

`Start` requires a storage, creates a queue of 8192 observations, and starts `run` on a goroutine with a context derived from the caller's.

`Add` is the sink. It puts the observation on the queue without blocking. When the queue is full it drops the observation and counts it under `DropReasonStoreQueue`.

`run` is the only goroutine that touches SQLite for writes. It prunes once at start, then loops over:

- an observation from the queue: converted to a row and appended to the batch, which is written when it reaches 256 rows;
- a one second ticker: writes whatever is in the batch;
- a sync request from `writeQueued`: drains the queue, writes, and closes the request's channel;
- an hourly ticker: prunes;
- the context ending: drains the queue, writes, and returns.

`write` inserts the batch with `CreateInBatches` under a 10 second timeout on a context detached from cancellation, so the last flush still runs after the service context has ended. A failed batch is dropped, counted under `DropReasonStoreWrite`, and logged with `reason=metrics_write_failed`. It is never retried, so a broken file cannot grow memory.

`prune` deletes rows whose `observed_at_ms` is older than now minus the retention, with the same timeout. A failure is logged with `reason=metrics_prune_failed`.

`Close` cancels the writer's context, waits for `run` to finish, and closes the storage. It runs once, and later calls return nil.

### Reading

`Summarize(ctx, scope, query)` implements `metrics.SummaryReader`. It first calls `writeQueued`, which asks `run` to write everything queued so far and waits for it, so a caller sees what it just reported. That wait ends early when the caller's context ends or the store has stopped.

The query is built with the typed gorm/gen builder: one observation kind, rows at or after the window's cutoff (a window longer than a `time.Duration` holds is cut to the longest one, about 292 years), the scope's session unless `AllSessions` is set, grouped by a name column and the outcome. `summaryGrouping` picks the kind and the column:

| Summary | Kind | Grouped by |
| --- | --- | --- |
| `tools` | `tool` | `name` |
| `models` | `model` | `name` |
| `turns` | `model` | `turn_id` |
| `agents` | `model` | `agent_run_id` (empty is shown as `root`) |
| `hooks` | `hook` | `name` |
| `sessions` | `model` | `session_id` |

`foldOutcomes` merges each name's per-outcome rows into one `SummaryRow` with a count, failures, cancellations, total and maximum duration, token sums and retries, sorts by total duration descending and then by name, and the result is cut to the query's limit with `Truncated` set when rows were left out.

## Main types and functions

- `Options`: the storage, the `*metrics.Metrics` used to count drops (nil is safe), and the retention, which must be positive: `Start` returns `commerr.ErrValidationFailed` for zero or less, because every prune would then delete every row.
- `Start(ctx, options) (*Store, error)`.
- `(*Store).Add(observation)`: the non-blocking sink.
- `(*Store).Summarize(ctx, scope, query)`.
- `(*Store).Close() error`.
- `run`, `drain`, `write`, `prune`, `writeQueued` (unexported): the writer loop and its helpers.
- `row` (unexported): maps an `Observation` to a `models.MetricObservation`. `Function` is stored as `function_name`.
- `summaryGrouping`, `summaryCutoff`, `foldOutcomes`, `addOutcome` (unexported).

## Files

| File | What is in it |
| --- | --- |
| `store.go` | `Options`, `Store`, `Start`, `Add`, `Close`, the writer loop, pruning, and the row mapping. |
| `summary.go` | `Summarize`, the grouping table, and folding outcomes into rows. |
| `store_test.go`, `summary_test.go` | Writing on close, multi-batch writes, startup pruning, queue drops, failed writes, and each summary's grouping, scope, window, limit and behavior after close. |

## Rules for changing it

- `Add` must never block and must never return an error to its caller. It runs on the goroutine that is doing a model call, a tool call, or a database write.
- Only `run` writes. Keep SQLite writes on that one goroutine, and keep every write and prune behind `writeTimeout`.
- Do not retry a failed batch or keep it in memory. Count it with `ObservationsDropped` and move on.
- `Summarize` is reachable from a worker through `metrics.WorkerIngest.Summarize`. The session filter comes from the `SummaryScope` the controller built from the connection, and the summary is one of a closed set mapped in `summaryGrouping`. Never add a caller-supplied column, filter or SQL fragment. `.agents/rule-details/security.md` states this rule, and `TestSummarizeReadsOnlyTheNamedSession` holds the session filter.
- `Store.Summarize` trusts its query. `WorkerIngest.Summarize` is what normalizes the window and caps the limit, so a new caller must normalize too.
- Rows hold labels, identifiers and numbers only. `docs/configuration.md` lists every `kind` and documents the table for operators who read the file with SQLite tools, so a column or kind change updates it.
- The model and the query set are generated. Change the schema through `.agents/rule-details/database.md` and `make generate`.
- `make test-unit` runs the tests. They open real SQLite files in temporary directories.
