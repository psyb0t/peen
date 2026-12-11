# cronscheduler

Package `cronscheduler` runs the jobs loaded from `cron.yaml`. It keeps each job's next occurrence, claims an occurrence when it is due, sends the job's message as a turn in the job's workspace session through the same conversation runner the other entry points use, and records how the run ended. It does not parse `cron.yaml` (`internal/pkg/cronconfig`), does not own the tables (`internal/pkg/cronstore`), and never runs a model loop itself: turns run in session workers. `docs/cron.md` describes the behavior for users.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/cronscheduler`.

Callers:

- `internal/pkg/services/control-core/cron.go` calls `New` during startup, with zero jobs when `PEEN_CRON` is off, and stores the scheduler in `control.Core.Cron`. Control-core calls `Close` when it shuts down.
- `internal/pkg/services/control-cron` calls `Run` when `PEEN_CRON` is on.
- `internal/pkg/http/server/cron.go` calls `ListCronJobs` and `ListCronRuns` through the `control.CronReader` interface.

Inside Peen it depends on `internal/pkg/cronconfig` (the `Job` type), `internal/pkg/cronstore` (the store and the fixed error reasons), `internal/pkg/control` (`ConversationRequest`, `ConversationResult`, `OpenResult`, `CronNotifier`), `internal/pkg/session` (turn lookups, busy detection, the agent space conflict error), `internal/pkg/agent` (`MessageRequest`), `internal/pkg/db/models`, and the generated `internal/pkg/http/api` types.

## How it works

### Startup

`New` checks its dependencies, defaults the clock to the wall clock and `MaxMessageBytes` to 262144, and prepares each job:

1. `Sessions.ResolveWorkspace` canonicalizes the workspace and refuses one outside the workspace policy.
2. `definitionHash` hashes the job's name, schedule text, time zone, canonical workspace, agent space, message, model, reasoning effort, timeout, output schema, and Telegram chat.
3. `scheduleBaseline` loads the stored baseline. A missing row or a different hash starts a new baseline at the schedule's next occurrence after now. A stored baseline that is already due means the controller was offline: the scheduler records one `skipped` row with reason `controller was offline` for the latest missed occurrence, found by `latestOccurrence`, and moves the baseline to the occurrence after it. Missed work is never replayed.
4. The baseline is saved.

Jobs are then sorted by name, and `checkAgentSpaces` refuses startup when a job names an agent space that differs from the one its workspace's session already has, or when two jobs name different agent spaces for a workspace that has no session yet.

### The loop

`Run` may be called once. It first reconciles runs a previous process left `running` (`recoverRuns`), then calls `step` every second until its context ends.

`step` holds the mutex for the whole pass. For each due job it finds the latest due occurrence, computes the next one, calls `fire`, and saves the advanced baseline. If several occurrences passed since the last pass, only the latest one fires.

`fire` records a `skipped` row with reason `previous run still running` when the job already has an active run. Otherwise it claims the occurrence with `Store.ClaimRun`. A claim that returns false means the occurrence is already recorded, and nothing happens. A successful claim marks the job active and starts `execute` in a goroutine.

`execute` opens the workspace session with the job's agent space, attaches the session to the run, expands `{scheduledAt}` and `{jobName}` in the message, refuses an expanded message over `MaxMessageBytes`, and calls `Runner.Run` with the run ID as the request ID. `resultState` maps the result to a run state:

- a busy session becomes `skipped` with `workspace session is busy`;
- a returned result with an output error becomes `failed` with `scheduled output invalid`;
- a returned result otherwise follows the turn state through `turnOutcome`;
- an error makes the scheduler look the turn up by request ID and use its stored state, or `scheduled run failed` when there is no turn.

`finish` writes the outcome with `Store.FinishRun`, logs it, and calls `notify`. A panic in `execute` is recovered and the run is recorded as `failed`.

### Recovery

`recoverRuns` handles each `running` row from the store. A run with no session, or with a session but no turn, becomes `failed` with `scheduled turn interrupted`. A session that no longer passes `ValidateWorkspaceSession` becomes `failed` with `workspace unavailable`. A turn that already ended is settled through `turnOutcome`. A turn that is still running gets a `watchRun` goroutine that polls the turn every second, and the job counts as active meanwhile, so its next occurrences are skipped. Any other error stops `Run`.

### Notifications

`notify` sends a Telegram message through `Options.Notifier` when the run has a session and its job has a `telegramChatId`. The text is the job name and state, the reason when there is one, and for a completed run the turn's structured output or its model summary text. A failed notification is logged and does not change the recorded outcome. Rows written by `recordSkipped` have no session and send nothing.

### Concurrency and shutdown

One mutex guards `jobs`, `active`, `closed`, `started`, and `cancel`. `step` and `fire` run under it, including their store writes. `execute`, `watchRun`, and `finish` run outside it, and `notify` takes it only to read the job's chat ID. The `workers` wait group counts `Run` itself and every `execute` and `watchRun` goroutine.

`Close` sets `closed`, cancels the context `Run` derived, and waits for the wait group, so no goroutine touches SQLite after control-core closes it. When the context ends while a turn is in flight, `execute` returns without finishing the run. The row stays `running`, and the next start reconciles it against the turn's stored state.

Occurrences are claimed in SQLite through the unique `(job_name, scheduled_at)` index, so a replayed baseline or a second loop cannot run one twice.

## Main types and functions

- `Scheduler`, `New(ctx, Options)`, `Run(ctx)`, `Close()`: the lifecycle. `Run` returns `commerr.ErrInvalidState` on a second call or after `Close`.
- `ListCronJobs`, `ListCronRuns`: the read side for the REST API. `ListCronJobs` returns each job's schedule, time zone, next occurrence, and latest run.
- `Options`: `Jobs`, `Store`, `Runner`, `Sessions`, `Turns`, `Clock`, `MaxMessageBytes`, `Notifier`.
- `Runner`, `Sessions`, `Turns`, `Clock`: the interfaces the scheduler needs. In the controller they are `control.Conversation`, `control.Registry`, `session.Store`, and the wall clock.
- `jobState`: a job's definition and its in-memory baseline record.
- `step`, `fire`, `execute`, `finish`, `recordSkipped`: the dispatch path.
- `recoverRuns`, `recoverRun`, `watchRun`, `turnOutcome`: recovery and the mapping from a turn's state to a run's state and reason.
- `latestOccurrence(schedule, first, now)`: the last occurrence at or before `now`. An `@every` schedule is computed on the stored grid. A calendar schedule is found by binary search over seconds, so a long downtime does not walk every missed tick.
- `definitionHash`, `scheduleBaseline`, `checkAgentSpaces`, `scheduledMessage`, `sessionFailure`.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | `Options`, the dependency interfaces, `jobState`, and `Scheduler`. |
| `scheduler.go` | `New`, job preparation, the baseline, `definitionHash`, `Run`, `Close`, and `step`. |
| `dispatch.go` | `fire`, `execute`, message expansion, result mapping, `finish`, and `recordSkipped`. |
| `recovery.go` | `turnOutcome`, `recoverRuns`, `recoverRun`, and `watchRun`. |
| `schedule.go` | The wall clock and `latestOccurrence`. |
| `agentspaces.go` | `checkAgentSpaces`. |
| `notifications.go` | `notify` and the completed run text. |
| `reads.go` | `ListCronJobs`, `ListCronRuns`, and the API conversion. |
| `constants.go` | The poll interval, the default message bound, and the panic log reasons. |
| `scheduler_test.go`, `schedule_test.go`, `recovery_test.go`, `agentspaces_test.go`, `notifications_test.go`, `helpers_test.go` | Dispatch, overlap, downtime, busy sessions, safe outcomes, recovery, agent space conflicts, and notification failure. `helpers_test.go` builds a fixture with a real SQLite database, a real `control.Registry` and `session.Store`, a manual clock, and a fake runner. |

## Rules for changing it

- Cron is one of the doors into sessions. It must reach a session only through `control.Registry` (`Open`, `ResolveWorkspace`, `ValidateWorkspaceSession`) and the conversation runner, which refuse the system session and recheck workspace policy. Read `.agents/rule-details/security.md`, which covers the `cron*/` packages.
- Run history and logs carry only the fixed reasons from `cronstore`. Never pass an error's text, a prompt, or a schema to `finish`, `recordSkipped`, or a notification reason.
- Claim before dispatch, and mark the job active under the same mutex hold. That order, with the unique index, is what stops a double run.
- Every goroutine that can touch the store is counted in `workers` before it starts, and a new one is added only under the mutex. `Close` relies on that to return only when nothing can write to SQLite.
- `finish` does nothing once the context is cancelled. Do not add a write after cancellation: control-core closes the database right after `Close` returns.
- A field added to `cronconfig.Job` goes into `definitionHash`, or changing it will not reset the stored baseline.
- Missed occurrences are recorded as one `skipped` row and never replayed. `docs/cron.md` states this, so a change here is a behavior change that updates the docs and the CHANGELOG.
- An error returned from `Run` stops the `control-cron` service, and the service manager then stops the controller. Return an error from `step` or recovery only for a failure that should do that.
- `.agents/rule-details/go.md` and `go-tests.md` apply, and `http-api.md` applies to the `api` types in `reads.go`. Test with `make test-unit`. The REST endpoints over this package are covered by `make test-api`. `make lint` must be clean.
