# Database

Peen stores session state in one SQLite file, `peen.db` under `PEEN_STATE_DIR`, through GORM's SQLite dialect configured to use the pure-Go `modernc.org/sqlite` driver. The dialect translates modernc constraint errors into GORM sentinels. Only the controller opens it. Workers reach durable state through the controller.

Runtime assembly also opens `workflows.db` in the state directory for go-workflows. The library owns that file's schema and migrations; never mix them with Peen's session migrations. The controller lends generation-bound backends over authenticated worker RPC and closes workflow storage with the session handle. Worker code never opens the file.

`control-core` also opens `metrics.db` in the state directory through `db.OpenMetricsStorage`. It holds one table, `metric_observations`, with its own migrations under `internal/pkg/db/migrations/metrics/`, and it is disposable telemetry, so it runs with `synchronous(NORMAL)` and a failure to open it never stops the controller. `internal/pkg/metricsstore` is its only writer. Worker code never opens the file: a worker reports over its session socket, and the controller stamps the session and generation. A row holds labels, identifiers, and numbers, never message text or tool output. Its schema is pinned in `internal/pkg/db/testdata/metrics_schema.golden`. Because the file is disposable, a schema mismatch never refuses the open: `OpenMetricsStorage` moves the file to `metrics.db.stale` and starts a new one. Before 1.0, edit its create migration and update that golden file.

## Layout

| Path | Role |
| --- | --- |
| `internal/pkg/db/migrations/sqlite/*.sql` | The schema. Embedded by `migrations.go` and applied on open. |
| `internal/pkg/db/models/` | One plain struct per table, with `TableName()`. Enum types in `types.go`. |
| `cmd/repogen/` | The gorm/gen driver. `main.go` lists every model, `<table>_querier.go` holds custom SQL. |
| `internal/pkg/db/repositories/` | Generated typed repositories. Never edited. |
| `internal/pkg/db/` | Open, pragmas, integrity check, metrics, and the gorm error map. |

## Changing the schema

Before 1.0, each table has exactly one migration, `<7-digit sequence>_create_<exact_table>_table.up.sql`, and the matching `.down.sql` that drops the table and its indexes. Sequence numbers follow dependency order: a table comes after every table it references, and a table with no foreign keys may go anywhere before the tables that reference it. `sqliteTableOrder` in `internal/pkg/db/sqlite.go` reads that order from the file names, so a file that does not follow the pattern or skips a number fails the open.

1. Edit the table's create migration and its down file directly. Do not add an alter migration. To add a table, add a create pair numbered after every table it references, and bump `sqliteMigrationCount` in `internal/pkg/db/migrations_test.go`. Inserting before the last table renumbers the later files.
2. Update `internal/pkg/db/testdata/sqlite_schema.golden`, the pinned normalized schema. `TestSQLiteSchemaMatchesPinnedSchema` fails with the difference until the file matches, so the diff of that file is the review of the schema change.
3. Update the model in `internal/pkg/db/models/`. Add a new model to `basicModels` in `cmd/repogen/main.go`, in alphabetical order.
4. Run `make generate`.

A database created before the edit does not match the new schema, and Peen does not migrate it. Stop Peen, delete `peen.db`, `peen.db-wal`, and `peen.db-shm` from your development state directory, and let Peen create it again. Open builds the schema the embedded migrations produce up to the recorded version in an in-memory database and compares it with the file's schema in the normalized form of `sqlite_schema.golden`. A different table set, column, default, constraint, or index refuses the open with an error that names the files to delete. The comparison does not see `AUTOINCREMENT`, a column `COLLATE`, `WITHOUT ROWID`, `STRICT`, generated columns, `ON CONFLICT` clauses, or `DEFERRABLE` on a foreign key. A change to one of those refuses nothing, so delete the development database by hand after making it.

After 1.0 the append-only rule returns: never edit a migration that has been committed, and add a new numbered pair `<7-digit sequence>_<action>_<exact_table>_table[_details].up.sql` with its `.down.sql` that reverses it exactly, such as an `alter` migration that adds a column. The pinned schema and `sqliteMigrationCount` then follow each added step.

The migrations own the schema: types, defaults, `CHECK` constraints, foreign keys, and indexes. Peen never calls `AutoMigrate`. Models carry no schema tags. The only gorm tags allowed on a model are `column:` when the field name does not map to the column, `primaryKey` when gorm cannot infer the key, and `-` for a non-column field.

Migrations run through `github.com/psyb0t/common-go/db/sqlite`. Do not call golang-migrate directly or write another runner.

## Queries

- Business code uses the generated repositories through `repositories.Query`, always with `.WithContext(ctx)`.
- Use the typed field accessors (`repo.SessionID.Eq(id)`), never a column name in a string. A renamed column then breaks the build instead of a query at runtime.
- Field accessors live on the static repository, chain methods on the value `WithContext` returns:

```go
repo := tx.Message
messages, err := repo.WithContext(ctx).
	Where(repo.SessionID.Eq(sessionID)).
	Order(repo.Sequence).
	Find()
if err != nil {
	return nil, ctxerrors.Wrap(err, "list session messages")
}
```

- Group writes that must land together with `query.Transaction(func(tx *repositories.Query) error { ... })`.
- Any join, or SQL the typed builder cannot express cleanly, goes in a querier interface in `cmd/repogen/<table>_querier.go` with the SQL in a `/* */` comment, wired with `ApplyInterface`. Use `@@table` for the table and `@name` for parameters, which gorm/gen binds. See `message_querier.go`.
- Never use `UnderlyingDB()`, `Raw`, or `Exec` in business code, and never build SQL from strings.
- Not-found and duplicate-key errors map to `commerr.ErrNotFound` and `commerr.ErrAlreadyExists` when wrapped. See `go.md`.

## Compacted columns

`executions.context_json`, the `input_json`, `output_json`, and `context_json` columns of `execution_activities`, `execution_events.payload_json`, `model_runs.response_messages_json`, and `model_calls.request_messages_json` repeat the turn context in every row. The session store writes them through `compactColumn`, which moves each JSON value of 512 bytes or more, a string, an array run, or an object, into `content_blobs` under its SHA-256 and writes a reference in its place. A query callback that `db.Open` registers restores them after every query that loads those models, so business code always reads the saved bytes. That holds for the generated `Find`, `First`, `Take`, and querier methods that return the model or a slice of it. `Scan`, `Rows`, `Row`, and `Pluck` return the compacted text, so business code does not use them on these models. A new write path for these columns must go through `compactColumn`, and a new column with the same repeating content belongs in both places. `json_extract` and other SQL that looks inside these columns sees references, not text. A query that searches their text must look in `content_blobs` too, following references from blob to blob, as the execution text search in `cmd/repogen/execution_querier.go` does. Workflow payloads in `workflows.db` use the same encoding through `contentblob.Converter`. See `internal/pkg/contentblob`.

## Retention

`internal/pkg/retention` keeps the files bounded, and its runner starts in `control-core` and in a file-backed `pkg/peen` runtime. A pass runs these steps in order, each in bounded batches, so no step holds the single writer connection for long:

- `session.Store.PruneEndedTurnDeltas` deletes the streamed `content_block_*` events of ended turns.
- `PruneExecutions` deletes the `execution_activities` and `execution_events` rows and the go-workflows chain of terminal executions older than `PEEN_EXECUTION_RETENTION`, and keeps the `executions` row. A reader of an execution tolerates a removed workflow instance, so a new read path does not assume the steps or workflow exist.
- `Recompact` rewrites rows of every column listed under compacted columns into the current form. A new compacted column goes into its column list and into the sweep's list.
- `SweepBlobs` deletes blobs no compacted column, image list, or `workflows.db` payload names, after the startup grace and after recompaction has gone through every row. A new column that can hold a blob reference goes into the sweep's queries, or the sweep deletes the blobs it names.
- `IncrementalVacuum` returns free pages on `peen.db` and `workflows.db`.

New files use `auto_vacuum = INCREMENTAL`. `PEEN_VACUUM_ON_START` runs `ConvertToIncrementalVacuum` on existing files before the controller serves, and a failure refuses startup. Never run a statement that rewrites a whole file from request-path code. A change to the schema, a compacted column, or the blob format updates the retention tests with it.

## What goes in a row

Records hold what a user needs to replay and audit a session. They never hold a provider key, an API token, or a worker credential. Model call records keep the connection name and settings, not the credential. See `security.md`.
