# migrations

Package `migrations` embeds the SQL files that define Peen's two schemas: `sqlite/` for `peen.db` and `metrics/` for `metrics.db`. It exports two `embed.FS` values and contains no logic. It does not run migrations. `internal/pkg/db` does that through `github.com/psyb0t/common-go/db/sqlite`. The schema of `workflows.db` is not here, because the go-workflows library owns it.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/db/migrations`.

Only `internal/pkg/db` imports it: `sqlite.go` and `schema.go` read `SQLiteFS`, `metricsstorage.go` reads `MetricsFS`, and the tests in that package read both. The package imports only `embed`.

The rules for this area are in [`.agents/rule-details/database.md`](../../../../.agents/rule-details/database.md).

## How it works

`SQLiteFS` embeds `sqlite/*.sql` and `MetricsFS` embeds `metrics/*.sql`. Each migration is a pair of files, `<7-digit sequence>_create_<table>_table.up.sql` and the matching `.down.sql`.

Before 1.0 every table has exactly one migration, its create migration. A schema change edits that file in place. `db.sqliteTableOrder` reads the table order from the `sqlite/` file names and fails the open when a name does not fit the pattern or a number is skipped. On each open of an existing `peen.db`, `internal/pkg/db` rebuilds the schema from these files in memory up to the recorded version and refuses the file when the two differ. `metrics.db` is replaced, not refused, when its schema differs.

Sequence numbers follow dependency order, so a table comes after the tables its foreign keys reference. One reference points forward: `messages.compaction_id` references `compactions`, which is created two steps later because `compactions` references `messages`. SQLite resolves a foreign key when a row is written, so this is valid.

### Tables of `peen.db`

| Sequence | Table | Notes |
| --- | --- | --- |
| 1 | `sessions` | Unique partial index on `workspace` where it is not empty, which enforces one session per workspace. |
| 2, 3 | `context_snapshots`, `prompt_snapshots` | Keyed by `hash`. |
| 4 | `turns` | References `sessions` and both snapshot tables. `UNIQUE (session_id, id)` is the target of later composite foreign keys. |
| 5 | `messages` | `UNIQUE (session_id, sequence)`. `role` is one of `system`, `user`, `assistant`, `tool`. `injected_kind` is empty, `skill`, or `image`. |
| 6 | `events` | Unique `sequence` and `feed_sequence` per session. |
| 7 | `compactions` | `UNIQUE (supersedes_compaction_id)` allows one successor per compaction. |
| 8 to 11 | `agent_runs`, `agent_run_events`, `agent_run_messages`, `agent_run_compactions` | Child agent records. `agent_run_messages.role` excludes `system`. |
| 12 | `session_notices` | Unique `sequence` and `feed_sequence` per session. |
| 13 to 15 | `jobs`, `job_output_lines`, `job_signal_requests` | `jobs.pid` must be positive. `exit_code` defaults to -1. |
| 16, 17 | `model_runs`, `model_calls` | `UNIQUE (model_run_id, round)`. Token counters must not be negative. |
| 18 | `worker_generations` | `kind` is `control` or `docker`. `state` is one of six lifecycle values. |
| 19 | `session_agent_space_decisions` | History of agent space changes. |
| 20 to 24 | `executions`, `execution_activities`, `execution_events`, `execution_turn_leases`, `execution_inbox_messages` | Workflow execution state. Table-level `CHECK` constraints tie `kind` to the parent and root columns and tie the inbox `state` to its delivery columns. A partial unique index allows one root execution per turn. |
| 25 | `turn_opening_notices` | Primary key `(turn_id, notice_id)`. |
| 26 | `content_blobs` | `hash` must be 64 characters. |
| 27, 28 | `cron_jobs`, `cron_runs` | `UNIQUE (job_name, scheduled_at)` makes a schedule occurrence claimable once. |
| 29, 30 | `telegram_chats`, `telegram_messages` | Chat bindings and sent notifications. |

Every table that belongs to a session carries `session_id`, and most child tables reference their parent with a composite foreign key that includes `session_id`, such as `(session_id, turn_id)` to `turns (session_id, id)`. A row therefore cannot point at a parent in another session. JSON columns have `CHECK (json_valid(...))`, and list columns such as `images_json` and `parts_json` also require `json_type(...) = 'array'`.

### Table of `metrics.db`

`metrics/0000001_create_metric_observations_table` creates `metric_observations` with an autoincrement `id`, a millisecond timestamp, text labels that default to empty, integer measurements that default to 0, and three indexes on `observed_at_ms`, `(session_id, observed_at_ms)`, and `(kind, observed_at_ms)`.

## Main types and functions

| Name | What it is |
| --- | --- |
| `SQLiteFS` | The embedded `sqlite/*.sql` files, the schema of `peen.db`. |
| `MetricsFS` | The embedded `metrics/*.sql` files, the schema of `metrics.db`. |

## Files

| File | What is in it |
| --- | --- |
| `migrations.go` | The two `//go:embed` declarations. |
| `sqlite/*.up.sql` | 30 create migrations, one per table of `peen.db`, with the table's indexes. |
| `sqlite/*.down.sql` | 30 files that drop each table. The files for tables 1 to 19 and 28 also drop the table's indexes by name where it has any, and the others rely on `DROP TABLE` removing them. |
| `metrics/0000001_create_metric_observations_table.up.sql`, `.down.sql` | The one migration of `metrics.db`. |

## Rules for changing it

- Read `.agents/rule-details/database.md` first. It has the full procedure.
- Before 1.0, edit the table's create migration and its down file. Do not add an alter migration. After 1.0, committed migrations are never edited and each change is a new numbered pair.
- A new table gets a create pair numbered after every table it references. Inserting before the last table renumbers the later files. Bump `sqliteMigrationCount` in `internal/pkg/db/migrations_test.go`.
- Every change to `sqlite/` also changes `internal/pkg/db/testdata/sqlite_schema.golden`, and every change to `metrics/` also changes `metrics_schema.golden`. The tests `TestSQLiteSchemaMatchesPinnedSchema` and `TestMetricsSchemaMatchesPinnedSchema` fail until they match.
- A change here makes Peen refuse every `peen.db` created before it. That is the intended behavior before 1.0. The refusal names the files to delete.
- The down file must undo the up file exactly. `TestSQLiteMigrationsAreReversible` runs the whole sequence down and up again.
- Keep the file name pattern. Any other `.up.sql` name in `sqlite/` fails every open.
- The schema check in `internal/pkg/db` parses `CHECK` clauses from the `CREATE TABLE` text. Do not use the word `check` in a column name or in a comment inside a `CREATE TABLE`, because that scan would read it as a constraint.
- Update the model in `internal/pkg/db/models` and run `make generate` in the same change. `make test-unit` runs the schema tests.
