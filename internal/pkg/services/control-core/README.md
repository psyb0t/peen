# control-core

`control-core` (Go package `controlcore`) is the Servicepack service that opens everything a Peen controller owns: configuration, the state directory lock, SQLite, the provider and model registry, the agent runtime, the feed pump, the worker supervisor, the workspace policy and session registry, the turn router, the metrics store, and the optional cron scheduler and Telegram bot. It publishes them as one `control.Core` and holds them until the controller stops. It opens no listener and creates no session. `control-api`, `control-cron`, and `control-telegram` run on what it opens.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/services/control-core`.

Only the generated `internal/pkg/services/services.gen.go` imports it, to register `controlcore.New` under `control-core`.

It depends on most of the controller: `internal/pkg/agent`, `auditlog`, `config`, `control`, `db`, `harness`, `metrics`, `metricsstore`, `nondumpable`, `session`, `worker` with `worker/controlspace`, `worker/docker`, `worker/supervisor`, and `worker/protocol`, plus `cronconfig`, `cronscheduler`, `cronstore`, `telegram`, `telegrambot`, and `telegramstore`.

## How it works

### Startup

`Run` does this, in order. Any failure returns an error, and the service manager then stops the process.

1. Sets the `service` log scope.
2. Calls `nondumpable.Enable`, before any secret is read. A control agent's commands run as the controller's user and must not read the API token or provider keys from this process's `/proc` files.
3. Parses configuration with `peenconfig.Parse`.
4. Takes the state directory lock with `control.LockStateDirectory`. A second controller on the same state directory fails here. The release is deferred first, so it runs after everything else has closed.
5. `prepareController`: configures the audit log sink, loads the configured upstreams, logs the validated configuration with `logValidatedConfig`, reads the audit log directory, and runs `prepareLearnedDirectory`.
6. `openCore` builds the core. See below.
7. `prepareIntegrations`: `prepareTelegram`, then `prepareCron`. The order matters, because the cron scheduler takes the Telegram controller as its notifier.
8. Publishes the core with `handoff.Publish` and closes the `ready` channel.
9. Logs `control core ready` and blocks until the context ends.

### What `openCore` builds

In dependency order:

1. A metrics registry.
2. `discoverModels`: the model registry from the configured upstreams, and the context budget resolved against the default model. The resolved values replace the ones in the configuration.
3. The agent spaces from configuration, and the harness options.
4. `agent.Assemble`: the SQLite handle, the session store, and the agent runtime. Right after it, `convertOnStart` converts `peen.db`, `workflows.db` and `metrics.db` to incremental auto vacuum with one full `VACUUM` each when `PEEN_VACUUM_ON_START` is set, before any service accepts traffic. A failed `VACUUM` fails startup, and `openCore` closes SQLite.
5. The feed pump, created over the service context, and registered as the store's feed signal. The store signals it after every write that allocates feed sequences.
6. `newWorkerSupervisor`. A control launcher is always registered. A Docker launcher is registered only when the controller reaches a Docker daemon (`registerDockerLauncher`), and a failure to build it then fails startup, because with a daemon reachable only Docker agent spaces are offered.
7. `newSessionRegistry`: the workspace policy with the state directory, the worker socket root, the audit log directory, and the config directory protected, then the session registry.
8. The turn router over the registry, the supervisor, and the feed pump.
9. `startCrashResume`, which starts a goroutine when `PEEN_CRASH_RECOVERY` resumes work and returns a channel that closes when it ends. It starts a worker for every session with unfinished executions, and each worker restores its own work.
10. The runtime's wake runner, which sends a turn that an event wakes to the session's worker through the turn router.
11. `watchQueuedMessages` and `warnAboutSystemAgent`.
12. `startRetention`, the last step before the core is returned, so no later failure leaves it running. It starts the `internal/pkg/retention` runner over the service context with `PEEN_EXECUTION_RETENTION` and `PEEN_RETENTION_INTERVAL`. The runner does its first pass after 10 minutes, or one interval when that is shorter, and then every interval.

`openMetricsStore` runs while the core is built, and a `metrics.db` that cannot be opened is a warning, not a failure.

If a step after `agent.Assemble` fails, `openCore` closes the SQLite handle before it returns.

### Optional integrations

`prepareTelegram` does nothing when `PEEN_TELEGRAM` is off. Otherwise it builds the Telegram client, its store, a conversation runner, and the bot engine, and sets `core.Telegram`.

`prepareCron` always builds a scheduler and sets `core.Cron`, because the API lists cron jobs and runs even when cron is off. With `PEEN_CRON` off the scheduler has no jobs and `cron.yaml` is not read. With it on, `configuredCronJobs` loads the jobs and refuses a `telegramChatId` that the Telegram policy does not allow and an `agentSpace` the deployment does not offer.

Both run before the core is published, so a bad `cron.yaml` or Telegram setting fails startup instead of surfacing later.

### Worker images

`resolveWorkerImages` returns the override and the fallback image for Docker workers. `PEEN_WORKER_IMAGE` replaces every profile's image. Without it a profile's own image applies, and a profile that names none runs the image published beside this build, derived from the `version` key that `cmd/main.go` stamps into the global log scope.

### Shutdown

When the context ends, `Run` returns and the deferred `closeCore` runs: it clears the handoff, stops the retention runner and waits for a running pass to end, closes the cron scheduler and the Telegram controller, then stops session jobs, stops session workers, closes the metrics store, and closes SQLite, in that order, joining the errors. The stop calls use a context without cancellation, because the service context is already cancelled. The state lock is released last.

`Stop` only logs.

### Concurrency

`Run` itself is sequential. The goroutines it leaves running are the feed pump's, the crash-resume goroutine, the metrics store writer, and whatever the supervisor and runtime start. `closeCore` waits for the crash-resume goroutine (at most `control.DependentDrainTimeout`) before it stops workers, so a launch it began cannot finish after the stop.

## Main types and functions

- `ServiceName`: `control-core`, from `control.CoreServiceName`.
- `ControlCore`, `New()`: the service and its constructor for the generated registration.
- `(*ControlCore).Name`, `Ready`, `Run`, `Stop`: the service manager contract. It has no `Dependencies`, so it starts in the first group.
- `serviceDependencies`: the test seams, namely `enableNonDumpable`, `parseConfig`, `configureAuditLog`, `auditLogDirectory`, `driverFactory`, and `handoff`.
- `prepareController`, `discoverModels`, `openCore`, `closeCore`: the startup and shutdown steps.
- `newWorkerSupervisor`, `registerDockerLauncher`, `newDockerLauncher`, `providerCredentialKeys`, `resolveWorkerImages`: worker wiring.
- `newSessionRegistry`, `systemWorkspace`, `warnAboutSystemAgent`: workspace policy and the system session.
- `prepareLearnedDirectory`, `runtimeOptions`, `harnessLimits`, `logValidatedConfig`, `logContextBudget`: configuration handling in `config.go`.
- `prepareCron`, `configuredCronJobs`, `prepareTelegram`: the optional integrations.
- `resumeCrashedSessions`, `startCrashResume`, and the `unfinishedSessionLister` and `sessionWorkerEnsurer` interfaces: crash resume.
- `watchQueuedMessages`, `openMetricsStore`, `closeMetricsStore`, `closeState`, `stopSessionJobs`, `stopSessionWorkers`: metrics and teardown.

## Files

| File | What is in it |
| --- | --- |
| `controlcore.go` | The service, `Run`, `openCore`, worker and session wiring, metrics, and teardown. |
| `config.go` | The learned directory check, the runtime option and harness limit mappings, and the two startup log records. |
| `cron.go` | The cron scheduler wiring and job validation. |
| `telegram.go` | The Telegram bot wiring. |
| `resumecrashed.go` | Crash resume. |
| `retention.go` | Starting and stopping the retention runner, and the startup conversion of the state files. |
| `controlcore_test.go` | Runs the real service with a scripted model driver: the published core, no session rows at start, workspace roots, protected directories, startup failures (audit directory, non-dumpable, no runnable agent space, control beside a Docker socket), agent space defaults with and without a Docker socket, disabled core skills, the handoff cleared on shutdown, and worker image resolution. |
| `cron_test.go`, `telegram_test.go`, `resumecrashed_test.go` | A malformed `cron.yaml` ignored with cron off, invalid jobs refused before publication, Telegram built only when on, an unauthorized cron recipient refused, and crash resume with fakes. |

The tests that open the store do not call `t.Parallel`, because opening it installs the generated repositories as a package default.

## Rules for changing it

- `nondumpable.Enable` stays the first step of `Run`, and its failure stays fatal. `TestControlCoreFailsStartupWhenItCannotBecomeNonDumpable` holds that.
- `logValidatedConfig` must never log `PEEN_API_TOKEN`, a provider key, or the Telegram token. It logs counts, names, bounds, and booleans. Add a new setting there only in that form.
- The workspace policy must keep protecting every directory that holds controller data, including a worker socket root and an audit log directory set outside the state directory. A workspace is bind-mounted into a Docker worker.
- With a Docker daemon reachable, a launcher that cannot be built must fail startup. Do not fall back to the control agent space.
- Everything that can refuse a configuration runs before `handoff.Publish`. After publication `control-api` serves.
- A step added to `openCore` after `agent.Assemble` must close the handle on failure, as the existing steps do.
- The service must not import a sibling service or open a listener.
- Read `.agents/rule-details/security.md`, `.agents/rule-details/config.md`, and `.agents/rule-details/go.md` first. A new `PEEN_` setting also needs `docs/configuration.md` and `.env.example`.
- `make test-unit` runs this package's tests. `make test-api` and `make test-docker-worker-source` check the wiring against the production image and real Docker.
