# metrics

Peen's telemetry core. It owns one Prometheus registry per process, defines the `Observation` that every measured fact is recorded as, counts each observation on the registry, and hands it to a sink. On the controller it also takes observations reported by workers, which are untrusted, and answers a worker's request for a summary of stored numbers. It serves the scrape endpoint. It does not write `metrics.db` (`internal/pkg/metricsstore` does) and it never carries prompts, tool output, commands, paths or credentials.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/metrics`.

Importers outside tests:

- `internal/pkg/services/control-core` creates the controller's `Metrics`, watches the database files, and wires the sink and the summary reader to the metrics store. `internal/pkg/control/core.go` carries it in `Core`.
- `internal/pkg/services/control-api` builds the scrape `Server` and serves it on the `PEEN_METRICS_LISTEN_ADDRESS` listener.
- `internal/pkg/http/server` records HTTP requests in its `requestMetrics` middleware.
- `internal/pkg/db` records each gorm operation and the pool state (`metrics.go`).
- `internal/pkg/agent`, `internal/pkg/hooks`, `internal/pkg/tools` and `internal/pkg/events` record model requests, tool calls, hook runs, jobs and event drops. `internal/pkg/agent/metricstool.go` is the agent-facing tool that sends a `SummaryQuery`.
- `internal/pkg/session` and `internal/pkg/worker/supervisor` record the controller-only facts: turns, child agents, compactions and worker lifecycles.
- `internal/pkg/worker/run` creates the worker's own `Metrics` and a `Reporter` whose sink sends reports to the controller. `internal/pkg/worker/protocol` carries the reports and queries, and on the controller side binds a `WorkerIngest` to each authenticated connection (`listener.go`, `controller.go`).
- `internal/pkg/metricsstore` implements `Sink` and `SummaryReader`.
- `internal/pkg/retention` counts what its runner removed or rewrote with `RetentionRemoved`.
- `pkg/peen/telemetry.go` registers a `Metrics` as a collector in an embedding program's registerer.

It imports no other Peen package. It uses `prometheus/client_golang`, `prometheus/common/expfmt`, `ctxscope`, `ctxerrors` and `google/uuid`.

## How it works

### One observation, three destinations

Everything measured becomes an `Observation`: a kind, a time, four identifiers (session, worker generation, turn, agent run), four label fields (name, stage, function, outcome) and nine numbers. The helper methods (`ModelCompleted`, `ToolCompleted`, `HookCompleted`, `JobStarted`, `JobCompleted`, `JobOutputDropped`, `EventDropped`) build one and call `recordScoped`, which copies the identifiers from the context's `ctxscope` scope (`session_id`, `worker_generation_id`, `turn_id`, `agent_run_id`).

`Record` sets a missing time to now, calls `apply`, which updates the Prometheus series for that kind, and then calls the sink if one is set. The sink runs on the recording goroutine and must not block.

- In a worker, the sink is `Reporter.Add`. The reporter buffers up to 4096 observations, dropping the oldest when full and counting the drops. `Run` sends a `WorkerReport` of at most 1024 observations every 5 seconds and records a Go runtime sample every 30 seconds. A failed send puts the batch back at the front of the buffer. `Flush` sends everything, for a worker about to stop. Each send has a 5 second timeout.
- On the controller, `WorkerIngest.Ingest` takes each report, and the sink is `metricsstore.Store.Add`.

HTTP and database metrics do not go through `Observation`. `HTTPStarted`, `HTTPCompleted`, `DatabaseCompleted` and `DatabasePool` update their collectors directly and are never stored.

### Worker reports are untrusted

A worker runs agent-chosen code, so `Ingest` treats its report as input from outside:

- A report with more than `MaxReportObservations` (1024) observations is refused whole.
- Only the kinds in `workerReportable` are accepted: model, tool, hook, job started, job, job output dropped, event dropped and worker sample. Turns, child agents, compactions and worker lifecycles are skipped, because the controller records those from its own writes.
- `sanitized` overwrites the session and worker generation with the identity the connection authenticated, keeps the turn and agent run only when they parse as UUIDs, moves a time more than 24 hours old or more than a minute ahead to now, clamps every number to zero or above, and reduces the outcome to `success`, `error` or `cancelled`.
- `labelGuard.admit` cuts name, stage and function to 128 bytes of valid UTF-8 and allows 256 distinct (name, stage, function) sets per observation kind for the life of the process. It counts sets, not single values, because each combination is its own series. A set admitted earlier keeps its labels. Past the cap, a new set has all three labels replaced by `other`.
- `Ingest` tracks how many jobs the worker has started and not finished. `Close` subtracts that from the active-job gauge, because a crashed worker never reports its jobs as ended.

`WorkerIngest.Summarize` answers a worker's query. The scope is the session the connection authenticated. `ReadAllSessions` widens it to every session and is called only for the system worker's connection. `SummaryQuery.normalized` accepts one of six fixed summaries, refuses negative values, defaults the window to 60 minutes and the limit to 20, and caps the limit at `MaxSummaryRows` (100). The reader is whatever `SetSummaries` installed. With none, the query fails with `commerr.ErrNotImplemented`.

### Registry and scrape endpoint

`New` builds an isolated registry, never the Prometheus global one, registers every collector, sets `peen_build_info` from the Go build info, and adds the Go runtime collector to the registry only. `Metrics` also implements `prometheus.Collector` over its own collectors, without the Go collector, so an embedding program can register it in its own registry.

`WatchFiles`, `WatchWebSocketClients` and `WatchQueuedMessages` register gauges that are read on every scrape.

`Handler` serves the registry in the Prometheus text format at `/metrics` and answers 404 for any other path. `Server.ServeListener` serves it on a listener the caller opened and shuts down within 10 seconds when the context ends. The endpoint has no authentication. The loopback-only listener is the access boundary.

Every method is safe on a nil `*Metrics`, except `Describe` and `Collect`.

### Series

All names start with `peen_`, and most carry a constant `service="peen"` label.

| Subsystem | Series |
| --- | --- |
| (none) | `build_info`, `websocket_clients`, `queued_messages` |
| `http` | `requests_total`, `request_duration_seconds`, `request_errors_total`, `requests_in_flight` |
| `database` | `operations_total`, `operation_duration_seconds`, `operation_errors_total`, `pool_connections`, `file_bytes` |
| `model` | `requests_total`, `request_duration_seconds`, `request_errors_total`, `time_to_first_token_seconds`, `tokens_total`, `retries_total` |
| `agent` | `tool_calls_total`, `tool_call_duration_seconds`, `tool_call_errors_total`, `jobs_total`, `job_duration_seconds`, `job_errors_total`, `jobs_active`, `job_output_dropped_lines_total`, `turns_started_total`, `turns_total`, `turn_duration_seconds`, `agent_runs_started_total`, `agent_runs_total`, `agent_run_duration_seconds`, `compactions_total`, `compaction_tokens_total`, `hook_runs_total`, `hook_run_duration_seconds` |
| `events` | `dropped_total` |
| `worker` | `starts_total`, `start_duration_seconds`, `exits_total`, `active` |
| `retention` | `removed_total` |
| `metrics` | `observations_dropped_total` |

Turn, child agent, hook and worker start histograms use 14 buckets doubling from one second. The others use the client library's defaults.

## Main types and functions

- `Metrics`, `New`, `Registry`, `Handler`, `Describe`, `Collect`.
- `Observation`, `ObservationKind` and the `Kind*` constants, `ModelRequest`.
- `Record(observation)`: the one entry that counts and forwards. `Sink` and `SetSink`.
- `RetentionRemoved` and the `RetentionKind*` constants: `peen_retention_removed_total{kind}`, counted from the retention runner's results. The kind label is `turnDelta`, `execution`, `workflowExecution`, `activity`, `event`, `recompactedRow`, `contentBlob`, or `vacuumPage`, and any other value counts as `other`. It does not go through `Observation`, so it is never stored in `metrics.db`.
- `HTTPStarted`, `HTTPCompleted`, `DatabaseCompleted`, `DatabasePool`, `ModelCompleted`, `ToolCompleted`, `HookCompleted`, `JobStarted`, `JobCompleted`, `JobOutputDropped`, `EventDropped`, `ObservationsDropped`.
- `OutcomeSuccess`, `OutcomeError`, `OutcomeCancelled`, and the `DropReason*` constants.
- `WatchFiles`, `WatchWebSocketClients`, `WatchQueuedMessages`.
- `WorkerReport`, `MaxReportObservations`, `NewWorkerIngest`, and `WorkerIngest` with `Ingest`, `Close`, `ReadAllSessions`, `Summarize`.
- `Reporter`, `NewReporter`, `ReportSender`, `Add`, `Run`, `Flush`.
- `SummaryKind` and its six constants, `SummaryQuery`, `SummaryRow`, `SummaryResult`, `SummaryScope`, `SummaryReader`, `SetSummaries`, `MaxSummaryRows`.
- `Server`, `NewServer`, `ServeListener`.
- `apply`, `applyAgentWork`, `applyActivity` (unexported): the mapping from an observation kind to its series.
- `labelGuard`, `sanitized`, `workerReportable`, `boundedOutcome`, `boundedTime`, `validUUID` (unexported): the worker input checks.
- `boundedTable` (unexported): reduces a table name to a fixed list or `unknown` before it becomes a label.

## Files

| File | What is in it |
| --- | --- |
| `metrics.go` | Label and subsystem names, `Metrics`, `New`, the recording helpers, `Record`, `SetSink`, collector construction, build identity, `boundedTable`. |
| `retention.go` | The retention counter, its kind constants, and `RetentionRemoved`. |
| `activity.go` | The turn, child agent, compaction, hook and worker collectors, `apply` and its helpers, and the `Watch*` gauges. |
| `observation.go` | `ObservationKind`, `Observation`, `ModelRequest`, `Sink`, and reading identifiers from the context scope. |
| `ingest.go` | `WorkerReport`, `labelGuard`, `WorkerIngest`, `Ingest`, `Close`, and sanitizing. |
| `reporter.go` | The worker's `Reporter` and the runtime sample. |
| `summary.go` | The summary types, `SetSummaries`, `ReadAllSessions`, `WorkerIngest.Summarize`, query normalization. |
| `server.go` | `Handler`, `Server`, `ServeListener`. |
| `metrics_test.go`, `ingest_test.go`, `reporter_test.go` | Series values, worker identity stamping, refused kinds, size and label bounds, job gauge cleanup, reporter batching, restore and drops. |
| `summary_test.go`, `server_test.go` | Query scope and defaults, limit cap, bad queries, missing reader, watched gauges, and the handler's path check. |

## Rules for changing it

- A label value must come from a closed set that Peen controls. Never use a session ID, workspace, path, command, prompt, SQL text, or anything a client or worker chose as a label. Identifiers go in the `Observation` identifier fields, which are stored but never become labels.
- Worker reports are untrusted input, and `.agents/rule-details/security.md` lists what `WorkerIngest` must keep doing: stamp the connection's identity, refuse oversize reports, accept only the reportable kinds, and cap label sets. A new field on `Observation` needs a line in `sanitized`. A new kind is controller-only unless it is added to `workerReportable` on purpose, with a test in `ingest_test.go`.
- A worker's query never carries a session. `Summarize` takes the scope from the connection, and `SummaryKind` is a closed set with no SQL from the caller. Only the system worker's connection may call `ReadAllSessions`.
- An `Observation` holds labels, identifiers and numbers only. It is sent over the worker socket and written to `metrics.db`, so nothing secret or free-form may be added to it.
- A sink must not block. Recording happens on the goroutine doing the work, including model and tool calls.
- Prometheus counters panic on a negative `Add`. Clamp any number that did not come from Peen's own arithmetic before it reaches `apply`.
- Keep the registry isolated. Do not register on the Prometheus default registry, so tests and embedding programs do not leak collectors into each other.
- The scrape endpoint has no authentication and must stay off the API listener. `docs/configuration.md` describes what `/metrics` covers, the listener, and every stored observation `kind`, so a new kind or a change in coverage updates it and the CHANGELOG in the same change.
- Series names, label names and `Observation` JSON keys are names Peen owns. Read `.agents/rule-details/naming.md` before adding one. Read `.agents/rule-details/go.md` for logging and errors.
- `make test-unit` runs the tests. `tests/api/metrics_test.go` covers the endpoint through the real controller and runs with `make test-api`.
