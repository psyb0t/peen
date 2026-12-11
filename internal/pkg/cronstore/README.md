# cronstore

Package `cronstore` persists what the cron scheduler must remember across restarts: one schedule baseline per job and one row per scheduled occurrence. It validates its inputs and runs typed queries. It does not decide when a job is due or what a run's outcome is. `internal/pkg/cronscheduler` does that.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/cronstore`.

Callers:

- `internal/pkg/services/control-core/cron.go` creates the `Store` from the controller's database handle.
- `internal/pkg/cronscheduler` is the only caller of its methods and uses the `Error...` reason constants.

Inside Peen it depends on `internal/pkg/db` (the handle), `internal/pkg/db/models` (`CronJob`, `CronRun`, `CronRunState`), `internal/pkg/db/repositories` (the generated gorm/gen queries), and `internal/pkg/session` for the page limits.

## How it works

Two tables back the store, created by migrations `0000027` and `0000028` in `internal/pkg/db/migrations/sqlite`:

- `cron_jobs` holds a job's name, the hash of its definition, and `NextScheduledAt`, the schedule baseline.
- `cron_runs` holds one row per occurrence with its state, times, session, and a fixed error reason. `UNIQUE (job_name, scheduled_at)` makes an occurrence claimable once.

`ClaimRun` inserts a run row. When the insert hits a unique constraint, which the database layer maps to `commerr.ErrAlreadyExists`, it returns `false` and no error: another loop, or an earlier process, already recorded that occurrence. Any other failure is an error. A skipped occurrence is claimed the same way, already in the `skipped` state with a `FinishedAt`.

`AttachSession` sets the session of a `running` run. It succeeds when the run has no session yet or already has the same one, and returns `commerr.ErrConflict` when no row matched: the run is finished, missing, or bound to another session.

`FinishRun` moves a `running` run to a terminal state with a reason and a finish time. It reads the row first and returns nil without writing when the run is already finished, so the first outcome wins. The update itself is also conditioned on `state = running`. A finish time before the stored start time, which a backwards clock step produces, is stored as the start time.

`SaveJob` upserts the baseline. `GetJob` and `LastRun` return an error that matches `commerr.ErrNotFound` when there is no row. `ListRuns` pages by offset, newest `scheduled_at` first with the ID as tie breaker, fetches one extra row to report whether more exist, and treats a limit of zero as `session.DefaultPageLimit`. `RunningRuns` returns every `running` row, oldest first, for recovery at startup.

Every time is converted to UTC before it is written. The store keeps no state of its own and no locks. Concurrency safety comes from the unique index and the conditional updates.

## Main types and functions

- `Store`, `New(handle *db.Handle)`: the store over an open database.
- `GetJob`, `SaveJob`: the schedule baseline.
- `ClaimRun`: claim one occurrence, idempotently.
- `AttachSession`, `FinishRun`: the two mutations of a running run.
- `ListRuns`, `LastRun`, `RunningRuns`: reads.
- `ErrorRunFailed`, `ErrorTurnFailed`, `ErrorTurnCancelled`, `ErrorTurnTimeout`, `ErrorPreviousRunning`, `ErrorWorkspaceBusy`, `ErrorControllerOffline`, `ErrorInterrupted`, `ErrorWorkspaceUnavailable`, `ErrorSessionUnavailable`, `ErrorOutputInvalid`, `ErrorAgentSpaceConflict`: the only failure texts a run may store.
- `validateName`, `validateJob`, `validateRun`, `validError`, `terminalState`: input validation. A job name is 1 to 64 characters of letters, digits, `_`, and `-`. A definition hash is 64 hex characters. A `running` run has a start time, no finish time, and no error. A terminal run has a finish time, and a start time unless it is `skipped`.

## Files

| File | What is in it |
| --- | --- |
| `store.go` | `Store`, `New`, `GetJob`, `SaveJob`, `ClaimRun`. |
| `runs.go` | `AttachSession`, `FinishRun`, `ListRuns`, `LastRun`, `RunningRuns`. |
| `validation.go` | Input validation and the UTC helper. |
| `constants.go` | The bounds and the fixed error reasons. |
| `store_test.go`, `runs_test.go`, `pagination_test.go`, `constraints_test.go`, `helpers_test.go` | Baseline persistence across reopen, concurrent claims, attach and finish scoping, validation, pagination, UTC storage, and the schema's own constraints. The tests open a real SQLite database in a temporary directory. |

## Rules for changing it

- Run history stores only the fixed reasons in `constants.go`. `validError` refuses any other text, so a provider error, a prompt, or a schema detail can never be written to `cron_runs.error`. A new reason is added to the constant list, to `validError`, and to `docs/cron.md`, which lists them for users.
- `ClaimRun` depends on `UNIQUE (job_name, scheduled_at)` and on the duplicate key mapping in `internal/pkg/db/errormap.go`. Changing either breaks the guarantee that an occurrence runs once.
- Keep the `state = running` condition on both mutations. It is what makes `FinishRun` and `AttachSession` safe to call twice or from two goroutines.
- The bounds here mirror the schema's `CHECK` constraints (job name length, error length, the state list) and the job name rule in `internal/pkg/cronconfig`. Change them together, with a migration. Read `.agents/rule-details/database.md` before touching the schema, the models, or the generated repositories, which `cmd/repogen` writes.
- SQL goes through the generated repositories with bound parameters. Do not build query strings.
- Nothing here deletes rows. A change that adds pruning must keep `RunningRuns` and the latest row per job intact.
- `.agents/rule-details/security.md` covers the `cron*/` packages, and `go.md` and `go-tests.md` apply. Test with `make test-unit`. `make lint` must be clean.
