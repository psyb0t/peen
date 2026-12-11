# control-cron

`control-cron` (Go package `controlcron`) is the Servicepack service that runs the controller's schedule dispatcher. It is a thin lifecycle wrapper: it waits for `control-core`, and when `PEEN_CRON` is on it runs the scheduler that `control-core` built. It does not load `cron.yaml`, build the scheduler, or store anything. That happens in `control-core` and `internal/pkg/cronscheduler`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/services/control-cron`.

Only the generated `internal/pkg/services/services.gen.go` imports it, to register `controlcron.New` under `control-cron`.

It depends on `internal/pkg/control` for the shared handoff, the `Core`, and the service names.

## How it works

`New` takes the process-wide handoff from `control.SharedHandoff()`.

`Dependencies()` returns `control-core`, so the service manager starts this service after `control-core` is ready.

`Run` waits for the published core with `handoff.Await`. If `core.Config.Cron` is false it blocks until the context ends and returns nil, so a deployment without cron still has the service running and idle. Otherwise it logs `cron scheduler started` and calls `core.Cron.Run(ctx)`, which returns when the context ends. An error from the scheduler is wrapped and returned, which stops the controller.

`Stop` only logs. The scheduler is closed by `control-core` in `closeCore`, through `core.Cron.Close()`.

The service has no `Ready` channel, so the service manager treats it as ready once its goroutine has started.

## Main types and functions

- `ServiceName`: `control-cron`, from `control.CronServiceName`.
- `ControlCron`, `New()`: the service and its constructor.
- `(*ControlCron).Name`, `Dependencies`, `Run`, `Stop`: the service manager contract.

## Files

| File | What is in it |
| --- | --- |
| `controlcron.go` | The whole service. There is no test file in this directory. |

## Rules for changing it

- Keep it a wrapper. Job loading and validation stay in `control-core`, before the core is published, so a bad `cron.yaml` fails startup.
- Do not import a sibling service. Take what you need from `control.Core`.
- Do not close the scheduler here. `control-core` owns it and closes it before it stops workers.
- Scheduled turns are an outside-input entry point. Read `.agents/rule-details/security.md` and `.agents/rule-details/go.md` first. User documentation is `docs/cron.md`.
- `make test-unit` covers the scheduler packages. This wrapper runs only in suites that start a whole controller, such as `make test-api`.
