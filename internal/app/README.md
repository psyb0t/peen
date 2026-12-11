# app

`app` is Servicepack's application lifecycle. It wraps the service manager in one `App` with `Run` and `Stop`, and adds hooks that run before services start and after they stop. It knows nothing about Peen: no configuration, no sessions, no HTTP. It is not the place for Peen startup logic, which lives in the services under `internal/pkg/services`.

## Who owns these files

Both files in this directory, `app.go` and `app_test.go`, belong to [Servicepack](https://github.com/psyb0t/servicepack), pinned in `servicepack.version`. `make servicepack-update` overwrites them. Do not edit them here. A defect is fixed upstream and arrives through a framework update. This `README.md` is Peen's.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/app`.

- `cmd/main.go` passes `app.GetInstance()` to `runner.RunContext` for `peen run`. The runner in `pkg/runner` owns signals and the shutdown deadline.
- `internal/pkg/oneshot/connect.go` passes `app.GetInstance()` to `startInProcess`, which calls `Run` directly to run a controller inside `peen exec` and stops it by cancelling the context.

It depends on `internal/pkg/service-manager`. Outside Peen it uses `ctxerrors`, `ctxscope`, and `goenv`.

## How it works

`GetInstance` returns a process-wide singleton, created once with the service manager singleton.

`Run(ctx)`:

1. Logs the environment from `goenv.Get()`.
2. Derives a cancellable context and stores its cancel function under `cancelMu`.
3. Registers three deferred steps, which run in this order when `Run` returns: `Stop` with a copy of the context that is not cancelled, a wait for the service manager goroutine, and the close of the error channel. The order matters. Closing the channel before the goroutine has exited panics with a send on a closed channel.
4. Runs the pre-run hooks one after another, in registration order, on the calling goroutine.
5. Starts `serviceManager.Run(ctx)` in a goroutine tracked by a `sync.WaitGroup`. A non-nil result is sent on the error channel, which has room for one error.
6. Waits for the context to end, and returns nil, or for an error, and returns it wrapped as `failed to run app`.

`Stop(ctx)` cancels the run context, then, once only, stops the service manager, waits for the service manager goroutine, and runs the post-stop hooks in registration order. It always returns nil. A second call only cancels again.

`OnPreRun` and `OnPostStop` append to plain slices with no lock, so hooks must be registered before `Run` starts. Peen registers none.

## Main types and functions

- `App`: the lifecycle object.
- `GetInstance() *App`: the singleton.
- `(*App).Run(ctx) error`, `(*App).Stop(ctx) error`: the lifecycle. Together they satisfy `runner.Runnable`.
- `HookFunc`, `(*App).OnPreRun`, `(*App).OnPostStop`: lifecycle hooks.
- `resetInstance`: clears both singletons for tests.

## Files

| File | Owner | What is in it |
| --- | --- | --- |
| `app.go` | Servicepack | The `App` type, the singleton, the hooks, `Run`, and `Stop`. |
| `app_test.go` | Servicepack | Run and stop paths with mock services from the service manager package, a shutdown racing a service error, service activity, and hook order and context. |
| `README.md` | Peen | This file. |

## Rules for changing it

- Do not edit `app.go` or `app_test.go`. See `docs/development.md`, "Servicepack-owned files". Report or fix a defect upstream, then take it with `make servicepack-update`, which is reviewed before merge.
- Peen code must not depend on unexported details of `App`. `internal/pkg/oneshot` uses only `Run`.
- An `App` runs once per process: `Stop` is guarded by a `sync.Once` that is never reset outside tests.
- `make test-unit` runs the tests.
