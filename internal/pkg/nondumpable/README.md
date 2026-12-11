# nondumpable

`nondumpable` keeps a Peen process's memory and environment away from other processes that run as the same user. A `control` agent runs as the controller's user, so without this a command it runs could read the controller's API token and the provider credentials from `/proc/<pid>/environ` of the controller or of its own worker. The package does not protect against root or any process with `CAP_SYS_PTRACE`, and it does not protect child processes.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/nondumpable`.

- `internal/pkg/services/control-core/controlcore.go` calls `Enable` as the first step of the controller's `Run`, before it reads configuration.
- `cmd/commands.go` calls `Enable` as the first step of the hidden worker command, before the launch document with the worker credential is read.

Both callers take `Enable` through an injectable function field, so tests can replace it. Both refuse to continue when it fails.

It depends on nothing inside Peen. It uses `ctxerrors`, `ctxscope`, and `golang.org/x/sys/unix`.

## How it works

On Linux, `Enable` calls `prctl(PR_SET_DUMPABLE, 0)` and logs `process is non-dumpable`. The kernel then makes `/proc/<pid>/environ`, `mem`, `maps`, and the other private `/proc` files owned by root and refuses `ptrace` from processes with the same user ID.

The flag resets on `execve`, so programs the process starts are not affected.

On other systems `Enable` does nothing and returns nil.

## Main types and functions

- `Enable(ctx context.Context) error`: the only export. The Linux and non-Linux versions have the same signature.

## Files

| File | What is in it |
| --- | --- |
| `nondumpable.go` | The package comment. |
| `nondumpable_linux.go` | `Enable` for Linux. |
| `nondumpable_other.go` | The no-op `Enable` for every other system. |
| `nondumpable_linux_test.go` | Starts the test binary again as a helper process that calls `Enable`, then checks that reading the helper's `/proc/<pid>/environ` as the same user fails with a permission error and does not show the secret value. |

## Rules for changing it

- This is a security boundary. Read `.agents/rule-details/security.md` before changing it or its callers.
- `Enable` must stay the first thing the controller and the worker do, before any secret enters the process. `TestControlCoreFailsStartupWhenItCannotBecomeNonDumpable` and `TestWorkerCommandFailsBeforeReadingTheLaunchWhenItCannotBecomeNonDumpable` hold that order.
- A failure must stay fatal for both callers. Do not turn it into a warning.
- The Linux test needs `/proc`. `make test-unit` runs it.
