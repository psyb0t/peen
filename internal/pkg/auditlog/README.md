# auditlog

A `slog.Handler` that writes every log record, at debug level and above, as one JSON line to a file per UTC day, and deletes files older than the retention. It runs beside the process logger: stdout keeps following `LOG_LEVEL`, and this sink keeps the full trail. It does not decide what is logged and has no notion of an audit event. It writes whatever records the application emits.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/auditlog`.

Importers:

- `internal/pkg/services/control-core/controlcore.go` calls `auditlog.Configure` at controller startup (the `configureAuditLog` dependency) and parses `auditlog.Config` in `configuredAuditLogDirectory` so the workspace policy can protect the directory.
- `pkg/peen/telemetry.go` calls `auditlog.NewDailyHandler` when an embedding program enables the audit log, fans its own logger out to the handler, and closes it.

It imports nothing else from Peen. It uses `github.com/psyb0t/gonfiguration` to read the environment and `github.com/psyb0t/slogging/slogconf` to add the sink to the process logger.

## How it works

`Configure` parses `Config` from the environment and calls `ConfigureWith`, which builds a `DailyHandler` and registers it with `slogconf.AddSink`. `NewDailyHandler` alone builds the handler without touching the process logger.

Configuration:

| Field | Variable | Meaning |
| --- | --- | --- |
| `StateDirectory` | `PEEN_STATE_DIR` | Used only to derive the default directory, `<state>/logs`. |
| `Directory` | `PEEN_LOG_DIRECTORY` | Where the files go. Empty means the default. With no directory and no state directory, construction fails. |
| `Retention` | `PEEN_LOG_RETENTION` | A Go duration, default `336h`. Zero means the default. It must be a positive multiple of 24 hours. |

`NewDailyHandler` opens today's file at once, so a directory that cannot be written fails startup instead of the first log call.

`Handle` takes the record's time in UTC (or now, when the record has none), locks the shared state, and calls `rotate`. `rotate` returns at once when the open file is for that day. Otherwise it creates the directory with mode `0700`, refuses a path that exists and is not a regular file, opens `<directory>/YYYYMMDD-000000.log` for append with mode `0600` and `O_NOFOLLOW`, checks the opened descriptor is a regular file, and closes the previous file. `Handle` then calls `prune` after a rotation, builds a `slog.JSONHandler` over the open file with source locations on, applies the handler's attributes and groups in the order `WithAttrs` and `WithGroup` were called, and writes the record. A prune failure is returned only after the record is written. At construction a prune failure closes the file and fails the start.

`prune` keeps `retention / 24h` files counting the current day. It reads the directory, skips symlinks, non-regular files and names that do not parse with the file name layout, and removes regular files whose day is before the first retained day. A file that cannot be removed does not stop the others, and the errors are joined. Pruning runs only on rotation: at construction and when the day changes.

`WithAttrs` and `WithGroup` return a copy of the handler that shares the same `dailyState`, so every derived logger writes to the same file under the same mutex. `Enabled` is true for debug and above regardless of `LOG_LEVEL`.

`Close` closes the open file. A later `Handle` reopens it.

## Main types and functions

- `Config`: the three settings above.
- `Configure() error`: read the environment and add the sink to the process logger.
- `ConfigureWith(config) error`: the same with an explicit config.
- `NewDailyHandler(config) (*DailyHandler, error)`: validate, open today's file, prune.
- `DailyHandler`: implements `slog.Handler`, plus `Close`.
- `dailyState` (unexported): the directory, retention, open file and its day, behind one mutex. `rotate` and `prune` are its methods.
- `validateLogPath`, `utcDay` (unexported).

## Files

| File | What is in it |
| --- | --- |
| `daily.go` | The whole package. |
| `daily_test.go` | Defaults, rotation across days, retention counts, invalid retention values, and `Configure` reading the environment. |

## Rules for changing it

- The directory must never default into `PEEN_CONFIG_DIR`. Every Docker worker mounts that directory, and audit records carry session identifiers, harness digests and tool outcomes. The default stays under the state directory, which no Docker worker receives. The startup checks that refuse an overlapping learned directory or workspace live in `internal/pkg/config` and `internal/pkg/control`. See `.agents/rule-details/security.md`.
- Keep the modes: `0700` for the directory and `0600` for files. `docs/configuration.md` states them.
- The file name layout `20060102-150405.log` is also what `prune` parses to find a file's day, and `docs/configuration.md` documents the resulting `YYYYMMDD-000000.log`. Changing it orphans old files, which would then never be pruned.
- `prune` must only ever remove regular files whose names parse as a day. Operators point `PEEN_LOG_DIRECTORY` at directories that may hold other files.
- `Handle` must not log through `slog`. It is itself a sink of the default logger, so a log call inside it would recurse. `TestDailyHandlerDoesNotLogOnSuccessfulWrite` checks the success path.
- A change to a setting updates `docs/configuration.md` and the `.env.example` template in the same change. See `.agents/rule-details/config.md`.
- The tests that call `Configure` set environment variables and stack a sink on the default logger, so none of the tests in this package run in parallel.
- `make test-unit` runs the tests.
