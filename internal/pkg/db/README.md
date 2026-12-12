# db

Package `db` opens the three SQLite files Peen keeps under its state directory: `peen.db` (session state), `workflows.db` (go-workflows storage), and `metrics.db` (stored observations). It sets file permissions and pragmas, runs the embedded migrations, refuses a `peen.db` whose schema this build did not create, installs the gorm callbacks every caller relies on, and stores content blobs. It holds no business queries. Session, cron, and Telegram code query through `repositories`, and the schema itself lives in `migrations`.

## Contents

- [Where it sits](#where-it-sits)
- [How it works](#how-it-works)
- [Main types and functions](#main-types-and-functions)
- [Files](#files)
- [Rules for changing it](#rules-for-changing-it)

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/db`.

Callers:

- `internal/pkg/agent/assemble.go` calls `Open` and `OpenWorkflowStorage`, then sets `Handle.Workflows`. This is the only place the session and workflow databases are opened at runtime.
- `internal/pkg/services/control-core/controlcore.go` calls `DatabaseFiles` and `OpenMetricsStorage`. A failed metrics open is logged and the controller continues.
- `internal/pkg/retention` reads and prunes through a `*Handle` and its `WorkflowStorage`: `GormDB`, `ReadDB`, `SQLDB`, and `ContentBlobs()` for the blob sweep, and it converts and vacuums the files `SQLDB` returns. `control-core` calls `retention.ConvertOnStart` on the three files when `PEEN_VACUUM_ON_START` is set.
- `internal/pkg/session` takes a `*Handle`, builds `repositories.Use(handle.GormDB)`, uses `handle.ContentBlobs()`, and calls `ResolveWorkflowExecution`.
- `internal/pkg/agent/workflowclient.go` calls `ResolveWorkflowExecution` and reads `WorkflowContinuationLimit`.
- `internal/pkg/worker/protocol/workflowcontroller.go` and `pkg/peen/workflows.go` call `WorkflowStorage.WorkerBackend`.
- `internal/pkg/control`, `cronscheduler`, `cronstore`, `metricsstore`, `telegrambot`, `telegramstore`, `worker/supervisor`, `pkg/peen`, and `tests/api` import the package for its `Handle` and `MetricsStorage` types.

Inside Peen it depends on `internal/pkg/db/migrations`, `internal/pkg/db/models`, `internal/pkg/db/repositories`, `internal/pkg/contentblob`, `internal/pkg/metrics`, and `internal/pkg/runtimecontext`. Outside Peen it uses `github.com/psyb0t/common-go/db/sqlite` (the migration runner and the gorm dialect over the pure-Go `modernc.org/sqlite` driver), `gorm.io/gorm`, and `github.com/psyb0t/go-workflows`.

The rules for this area are in [`.agents/rule-details/database.md`](../../../.agents/rule-details/database.md), and the repository layout is in [`docs/development.md`](../../../docs/development.md).

## How it works

### Opening `peen.db`

`Open` runs these steps in order and closes the connection on any failure:

1. `prepareSQLiteFile` validates the config. The directory must be absolute and must not contain `?` or `#`, because the path becomes part of a DSN. It creates the directory with mode `0700` and the file with mode `0600`, tightens the modes of existing ones, and refuses a symlinked directory or a database path that is not a regular file. With `InMemory` it returns `:memory:` and touches no file.
2. `gorm.Open` uses the DSN from `sqliteDSN`, which sets `busy_timeout` (5 seconds by default), `foreign_keys(1)`, `journal_mode(WAL)`, and `synchronous(FULL)`. The gorm logger is `logger.Discard`, so no SQL text or value is logged, and `TranslateError` is on.
3. `prepareGormDatabase` limits the pool to one connection (`configureSQLite`), registers the metric callbacks (`installDatabaseMetrics`), and registers the content blob expansion callback (`installContentBlobExpansion`).
4. `verifyMigrationLineage` checks a database that already has a `schema_migrations` row. The next section describes it.
5. `commonsqlite.MigrateUp` applies the pending migrations from `migrations.SQLiteFS`.
6. `verifySQLiteIntegrity` runs `PRAGMA integrity_check` and `PRAGMA foreign_key_check`.
7. For a file database, `openReaders` opens a second pool of four `query_only` connections on the same file and registers callbacks that route reads to it.

### Lineage and schema check

Before 1.0 a schema change edits a create migration in place, so the recorded version number cannot identify the schema. `verifyMigrationLineage` therefore compares structure:

- `sqliteTableOrder` reads the table order from the embedded file names `<7-digit sequence>_create_<table>_table.up.sql`. A file that does not fit the pattern or skips a number is an error.
- `tablesMatchVersion` requires the tables present to be exactly the first `version` tables. A dirty version may also hold the tables of the previous step, and a dirty database skips the next check so the migration runner reports it.
- `verifyRecordedSchema` builds the first `version` migrations in a private in-memory database and compares `schemaSnapshot` of both. The snapshot lists, per table, the columns from `pragma_table_info`, the `CHECK` clauses parsed from the `CREATE TABLE` text, the foreign keys, the constraint indexes, and the normalized `CREATE INDEX` statements. This is the same text `testdata/sqlite_schema.golden` pins. The snapshot does not see `AUTOINCREMENT`, a column `COLLATE`, `WITHOUT ROWID`, `STRICT`, generated columns, `ON CONFLICT` clauses, or `DEFERRABLE` on a foreign key. `checkClauses` takes `CHECK` only as a whole word followed by a parenthesis.
- Any difference returns `errIncompatibleDatabase`, an `ErrInvalidState` that names `peen.db`, `workflows.db`, and their `-wal` and `-shm` files to delete.

### Read and write pools

The writer pool has exactly one connection, so writes are serialized in the process. `installSQLiteReads` registers a callback before `gorm:query` and `gorm:row` that swaps the statement's pool for the reader pool when the statement is on the writer pool, and a callback after them that swaps it back. A statement inside a transaction has the transaction as its pool, so it is left alone and reads its own uncommitted writes. An in-memory database has no reader pool, so every statement uses the single connection.

### Compacted columns

`ContentBlobStore` (from `Handle.ContentBlobs`) implements `contentblob.Store` on the `content_blobs` table. `PutContentBlobs` validates each blob with `contentblob.ValidBlob`, accepts at most 4096 per call, and inserts with `ON CONFLICT DO NOTHING`. `GetContentBlobs` looks hashes up in chunks of 1000.

`contentExpander.expand` runs after `gorm:query`. When the destination is a `*models.Execution`, `*models.ExecutionActivity`, `*models.ExecutionEvent`, `*models.ModelCall`, `*models.ModelRun`, or a pointer to a slice of those (values or pointers), it replaces each compacted JSON column with the expanded document. It fetches blobs through a new gorm session on the same pool, so inside a transaction it reads through that transaction. Two caches live as long as the handle. One holds blobs, and the other holds whole expanded documents keyed by their compacted text. The write side, `compactColumn`, is in `internal/pkg/session`. Blobs no row names any more are deleted by the sweep in `internal/pkg/retention`, and old rows are rewritten there with the current compactor, so a database shrinks after an execution is pruned. A new file is created with `auto_vacuum = INCREMENTAL` so that the runner's `incremental_vacuum` can return the freed pages.

### Metrics callbacks

`installDatabaseMetrics` registers a start and a finish callback around the gorm create, query, update, delete, row, and raw processors. The finish callback logs `sqlite operation slow` at debug level when an operation takes more than 200 ms, with the file, operation, and table but never the SQL, and reports to `metrics.Metrics` when a collector is set. `metrics.db` gets the same callbacks with no collector.

### `workflows.db`

`OpenWorkflowStorage` prepares the file the same way, opens one writer connection, creates the go-workflows SQLite backend with `NewSqliteBackendWithDB`, and calls its `Migrate`, so a migration failure is an error and not a panic. The library owns that schema. The returned `WorkflowStorage` embeds a backend built from three layers:

- the native backend on the writer connection;
- `workflowReadBackend`, for a file database, which sends `GetWorkflowInstanceState`, `GetWorkflowInstanceHistory`, `GetStats`, `GetWorkflowInstance`, `GetWorkflowInstances`, and `GetWorkflowTree` to a second native backend on a `query_only` pool;
- `wakingBackend`, which notifies waiting claims after `CreateWorkflowInstance`, `CancelWorkflowInstance`, `SignalWorkflow`, `CompleteWorkflowTask`, and `CompleteActivityTask`, and makes `GetWorkflowTask` and `GetActivityTask` wait up to `workflowTaskWait` (one second) for such a write before answering empty.

`workflowWake` holds the subscriptions under one mutex. A claim subscribes before its first query, so a write that commits between the query and the wait is not lost. Notifications target queues when the write names them and broadcast otherwise. A cancelled context makes a claim answer `nil, nil`.

`WorkerBackend` returns a new native backend on the same connections whose worker name is the worker generation ID, wrapped in the same read and wake layers. Task leases are therefore bound to a generation. Closing a borrowed backend does not close the storage. When `Config.ContentBlobs` is set, every backend encodes payloads through `contentblob.Converter`.

`ResolveWorkflowExecution` follows `ContinuedAsNew` handoffs from an instance to its current execution, at most `WorkflowContinuationLimit` (1024) times. A missing or malformed successor is `ErrInvalidState`.

### `metrics.db`

`OpenMetricsStorage` opens the file with `synchronous(NORMAL)`, applies `migrations.MetricsFS`, checks integrity, and compares the schema snapshot with the one the embedded migrations build. A file whose migration fails (a dirty one, or a version this build has no migration for) or whose integrity check fails is replaced the same way. On a mismatch it closes the file, renames it to `metrics.db.stale` (replacing an earlier one), removes the `-wal` and `-shm` files, and opens a new file.

### Lifecycle

`Handle.Close` closes `Handle.Workflows`, then the reader pool, then the writer, and joins the errors. `WorkflowStorage.Close` and `MetricsStorage.Close` are safe on a nil receiver and safe to repeat. `errormap.go` registers, in `init`, the mapping from `gorm.ErrRecordNotFound` to `commerr.ErrNotFound` and from `gorm.ErrDuplicatedKey` to `commerr.ErrAlreadyExists`, which applies when an error is wrapped with `ctxerrors`.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Config` | Directory, `InMemory`, `BusyTimeout`, `Metrics`, and `ContentBlobs`. Only `Open` uses `Metrics`. Only `OpenWorkflowStorage` uses `ContentBlobs`. |
| `Open` | Opens, verifies, and migrates `peen.db`. Returns a `*Handle`. |
| `Handle` | `GormDB`, the private writer and reader pools, and `Workflows`. It does not hold a `repositories.Query`. Callers build one with `repositories.Use(handle.GormDB)`. |
| `Handle.SQLDB` | The writer `*sql.DB`. Only tests call it today. |
| `Handle.ContentBlobs`, `ContentBlobStore` | The blob store over `content_blobs`. |
| `OpenWorkflowStorage`, `WorkflowStorage` | Opens `workflows.db` and owns its connections and backends. |
| `WorkflowStorage.WorkerBackend` | A backend whose leases are bound to one worker generation. |
| `ResolveWorkflowExecution`, `WorkflowContinuationLimit` | Follows continue-as-new handoffs with a bound. |
| `OpenMetricsStorage`, `MetricsStorage`, `MetricsFileName` | Opens `metrics.db` and exposes `Query` for `internal/pkg/metricsstore`. |
| `DatabaseFiles` | Maps `sessions`, `workflows`, and `metrics` to their file paths. |
| `verifyMigrationLineage`, `verifyRecordedSchema`, `schemaSnapshot` | The refusal of a database from another schema. |
| `sqliteTableOrder` | The table order read from migration file names. |
| `installSQLiteReads` | Read routing to the `query_only` pool. |
| `contentExpander`, `compactedColumns` | Expansion of compacted columns after a query. |
| `installDatabaseMetrics` | Timing callbacks and the slow operation log. |
| `workflowWake`, `wakingBackend`, `claimWhenReady` | The wake-on-write wait for task claims. |
| `workflowReadBackend` | Read routing for workflow inspection. |

## Files

| File | What is in it |
| --- | --- |
| `db.go` | Package doc, `Config`, `Handle`, `Close`, `SQLDB`. |
| `errors.go` | `errMetricsFileUnusable`, the marker that sends `metrics.db` to replacement. |
| `constants.go` | Pool sizes, timeouts, file modes, callback names, `WorkflowContinuationLimit`. |
| `sqlite.go` | `Open`, file and directory preparation, the DSN, `sqliteTableOrder`, the lineage check, the integrity checks. |
| `schema.go` | The normalized schema snapshot and `errIncompatibleDatabase`. |
| `sqlitereads.go` | The reader pool and its routing callbacks. |
| `contentblobs.go` | `ContentBlobStore` and the expansion callback. |
| `metrics.go` | The gorm metric callbacks. |
| `metricsstorage.go` | `OpenMetricsStorage`, the stale file handling, `DatabaseFiles`. |
| `workflowstorage.go` | `OpenWorkflowStorage`, `WorkerBackend`, the backend options. |
| `workflowreads.go` | `workflowReadBackend`. |
| `workflowwake.go` | `workflowWake`, `wakingBackend`, `claimWhenReady`. |
| `workflowresolution.go` | `ResolveWorkflowExecution`. |
| `errormap.go` | The gorm to `commerr` error mapping. |
| `migrations_test.go`, `sqlite_test.go`, `sqlitereads_test.go`, `contentblobs_test.go`, `errormap_test.go`, `metricsstorage_test.go` | Schema pinning, migration reversibility, the lineage refusals, file modes, symlink refusals, reader pool pragmas, blob round trips, error mapping, and the stale metrics file. |
| `workflowstorage_test.go`, `workflowreads_test.go`, `workflowwake_test.go`, `workflowresolution_test.go` | Workflow storage open and reopen, generation fencing of leases, reads during an open write transaction, wake targeting, and the continuation bound. |
| `testdata/sqlite_schema.golden`, `testdata/metrics_schema.golden` | The pinned normalized schemas. |
| `migrations/`, `models/`, `repositories/` | Separate packages, each with its own README. |

## Rules for changing it

- Read `.agents/rule-details/database.md` first, and `.agents/rule-details/security.md` before touching file modes, paths, or what a row may hold.
- A schema change edits the create migration, the model, and `testdata/sqlite_schema.golden` together, and a new table bumps `sqliteMigrationCount` in `migrations_test.go`. `Open` refuses an existing `peen.db` after such a change, by design.
- Keep the writer pool at one connection. Code that holds a transaction and then issues a write outside it on the same handle waits for itself.
- The reader pool exists only for file databases. A test that needs a read to proceed during an open write transaction must use a directory, not `InMemory`.
- Expansion matches destination types exactly. A query that loads a compacted model through `Scan`, `Rows`, `Pluck`, or a destination of another shape returns references, not the saved text. A new compacted column must be added to `compactedColumns` and to the session store's write path.
- `checkClauses` scans the `CREATE TABLE` text for the word `CHECK`, so a column, default, or SQL comment that contains that word is read as a constraint. Keep the word out of them.
- Never log SQL text or bound values. The gorm logger stays `logger.Discard`, and the slow operation log carries only the table and operation.
- `workflows.db` belongs to go-workflows. Do not add Peen migrations to it. `metrics.db` is disposable and its open must not stop the controller.
- Do not call `AutoMigrate` and do not run golang-migrate directly. Migrations go through `commonsqlite.MigrateUp`.
- `make test-unit` runs this package's tests, and `make lint` must be clean.
