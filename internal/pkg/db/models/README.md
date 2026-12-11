# models

Package `models` holds one plain Go struct per table of `peen.db` and `metrics.db`, and the string enum types their columns use. It describes rows and nothing else. It has no queries, no hooks, no validation, and no schema: column types, defaults, `CHECK` constraints, foreign keys, and indexes live in the SQL migrations.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/db/models`.

Importers: `cmd/repogen` (to generate the repositories), `internal/pkg/db` and `internal/pkg/db/repositories`, the stores `internal/pkg/session`, `cronstore`, `telegramstore`, and `metricsstore`, and the code that reads their rows: `internal/pkg/agent`, `control`, `cronscheduler`, `telegrambot`, `events`, `http/server`, `services/control-core`, `worker/protocol`, `worker/supervisor`, `pkg/peen`, and `tests/api`.

It imports only `time` and `github.com/google/uuid`. It imports nothing from Peen.

The rules for this area are in [`.agents/rule-details/database.md`](../../../../.agents/rule-details/database.md).

## How it works

Each struct has a `TableName()` method that returns the exact table name, so gorm never derives one. gorm maps a field to a column by converting the field name to snake case, for example `CacheWriteLongTTLTokens` to `cache_write_long_ttl_tokens`. A field carries a gorm tag only in the three cases the database rule allows:

- `column:` when the conversion gives the wrong name. `Job.PID` is tagged `column:pid`.
- `primaryKey` when the key is not a field named `ID`. `ContentBlob.Hash`, `ContextSnapshot.Hash`, `PromptSnapshot.Hash`, `CronJob.JobName`, `ExecutionTurnLease.ExecutionID`, `TelegramChat.ChatID`, and both key fields of `TelegramMessage` carry it.
- `-` for a field that is not a column. No model has one today.

The execution models (`Execution`, `ExecutionActivity`, `ExecutionEvent`, `ExecutionInboxMessage`, `ExecutionTurnLease`) also carry camelCase `json` tags.

A nullable column is a pointer field (`*time.Time`, `*uuid.UUID`, `*string`). A non-pointer field is written as its zero value on insert, so a column default in the migration applies only when a writer leaves the column out of the statement. For example, the session store sets `AgentRunMessage.ToolCallsJSON` to `[]` itself when the input has none, because an empty string would fail the column's `json_valid` check.

`MetricObservation` is the only model of `metrics.db`. Every other model belongs to `peen.db`. The generator puts all of them in one `repositories.Query`, so a `Query` built over one file also has fields for tables that exist only in the other file.

## Main types and functions

| Model | Table | What a row is |
| --- | --- | --- |
| `Session` | `sessions` | One conversation and its counters, workspace, and agent space. |
| `Turn` | `turns` | One request execution in a session, with its state and output. |
| `Message` | `messages` | One user, assistant, tool, or system transcript record. |
| `Event` | `events` | One ordered session event. |
| `Compaction` | `compactions` | One immutable summary of a message prefix. |
| `ContextSnapshot`, `PromptSnapshot` | `context_snapshots`, `prompt_snapshots` | Immutable harness context and effective prompt, keyed by hash. |
| `AgentRun`, `AgentRunEvent`, `AgentRunMessage`, `AgentRunCompaction` | `agent_runs`, `agent_run_events`, `agent_run_messages`, `agent_run_compactions` | A child agent run and its own events, transcript, and summaries. |
| `SessionNotice`, `TurnOpeningNotice` | `session_notices`, `turn_opening_notices` | A report waiting for or delivered to a session, and the notices a turn accepted when it opened. |
| `Job`, `JobOutputLine`, `JobSignalRequest` | `jobs`, `job_output_lines`, `job_signal_requests` | A supervised process, its output lines, and the requests to signal it. |
| `ModelRun`, `ModelCall` | `model_runs`, `model_calls` | One logical model invocation and each provider round inside it. |
| `WorkerGeneration` | `worker_generations` | One worker process or container for a session. It stores a hash of the launch credential, never the credential. |
| `SessionAgentSpaceDecision` | `session_agent_space_decisions` | One recorded change of a session's agent space. |
| `Execution`, `ExecutionActivity`, `ExecutionEvent`, `ExecutionTurnLease`, `ExecutionInboxMessage` | `executions`, `execution_activities`, `execution_events`, `execution_turn_leases`, `execution_inbox_messages` | An agent's workflow identity and control state, its steps, its control events, the holder of its root turn, and its queued input. |
| `ContentBlob` | `content_blobs` | One long JSON string stored once under its SHA-256. |
| `CronJob`, `CronRun` | `cron_jobs`, `cron_runs` | A scheduled job's next occurrence and each claimed occurrence. |
| `TelegramChat`, `TelegramMessage` | `telegram_chats`, `telegram_messages` | A chat bound to a session, and a sent notification bound to a cron run. |
| `MetricObservation` | `metric_observations` in `metrics.db` | One stored observation. Labels, identifiers, and numbers only. |

`types.go` defines the enum types and their values: `TurnState`, `MessageRole`, `InjectedKind`, `AgentRunState`, `AgentRunDefinition`, `NoticeDelivery`, `NoticeState`, `JobState`, `JobOutputStream`, `JobSignal`, `ModelRunStage`, `ModelRunState`, `ModelCallState`, `ExecutionKind`, `ExecutionState`, `ActivityKind`, `ActivityState`, `ActivityReplayPolicy`, `InboxMessageState`, and `CronRunState`. Each value list matches the `CHECK (... IN (...))` list of its column. `WorkerGeneration.Kind` and `WorkerGeneration.State` are plain strings here, although their columns have `CHECK` lists.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | Every enum type and its constants. |
| `session.go`, `turn.go`, `message.go`, `event.go`, `compaction.go`, `context_snapshot.go`, `prompt_snapshot.go` | The session transcript models. |
| `agent_run.go`, `agent_run_event.go`, `agent_run_message.go`, `agent_run_compaction.go` | The child agent models. |
| `session_notice.go`, `turn_opening_notice.go`, `session_agent_space_decision.go`, `worker_generation.go` | Notices, agent space history, and worker generations. |
| `job.go`, `job_output_line.go`, `job_signal_request.go` | Background job models. |
| `model_run.go`, `model_call.go` | Provider exchange records. |
| `execution.go`, `execution_activity.go`, `execution_event.go`, `execution_turn_lease.go`, `execution_inbox_message.go` | Workflow execution models. |
| `content_blob.go` | The blob row. |
| `cronjob.go`, `cronrun.go`, `telegramchat.go`, `telegrammessage.go` | Cron and Telegram models. |
| `metricobservation.go` | The `metrics.db` row. |

The package has no tests of its own. The tests in `internal/pkg/db` and the stores exercise the models against the migrated schema.

## Rules for changing it

- Read `.agents/rule-details/database.md` first. A model changes together with its create migration, `internal/pkg/db/testdata/sqlite_schema.golden`, and the regenerated repositories from `make generate`.
- Add no schema tags. The only gorm tags allowed are `column:`, `primaryKey`, and `-`.
- A new model needs `TableName()` and an entry in `basicModels` in `cmd/repogen/main.go`.
- Nothing checks that an enum's constants match the `CHECK` list in the migration. Change both in the same commit. A value the constraint does not list fails at insert with `CHECK constraint failed`.
- A field that needs a NULL must be a pointer. A non-pointer field always writes its zero value and never falls back to the column default.
- The JSON columns of `Execution`, `ExecutionActivity`, and `ModelCall` are compacted on write and restored on read by `internal/pkg/db`. Renaming one of those fields, or adding a similar one, also changes `compactedColumns` there.
- A row never holds a provider key, an API token, or a worker credential. Read `.agents/rule-details/security.md` before adding a column that could hold one.
- `make lint` compiles the package, and `make test-unit` runs the tests that use it.
