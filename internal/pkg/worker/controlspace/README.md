# controlspace

Package `controlspace` launches a session worker in the `control` agent space: a child `peen worker` process that runs where the controller runs, as the controller's own user. It is not an isolation boundary. It filters the worker's environment and keeps the credential off the command line, but a control worker can read and write whatever the controller's account can.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/worker/controlspace`.

`internal/pkg/services/control-core/controlcore.go` builds the launcher with `New` and hands it to the supervisor as a `worker.Launcher`. `internal/pkg/services/control-api/controlapi_test.go` builds one for its tests.

Inside Peen it depends on `internal/pkg/worker` (the `Launcher` and `Process` contracts, `LaunchRequest`, `WorkerCommand`), `internal/pkg/config` (`ControlWorkerEnvironment`), and `internal/pkg/worker/workerlog` (`Relay`).

## How it works

### Building the launcher

`New` resolves the binary to run: `Options.BinaryPath`, or this process's own executable from `os.Executable`, which is what makes a control worker the same build as its controller. It takes `Options.Environment`, or `os.Environ` when that is nil, and passes it through `config.ControlWorkerEnvironment` with the provider credential keys. That call removes the controller-only settings and every `PEEN_` key a worker does not read, and keeps the named provider credentials. The filtered environment is computed once and reused for every launch.

### Launching

`Launcher.Launch` runs these steps:

1. Refuse a request whose agent space kind is not `control`.
2. Encode the launch document and write it to a pipe from a goroutine. The read end becomes the child's stdin, so the credential never appears in the process table or on disk.
3. Build `exec.Command(binaryPath, "worker")` with the session workspace as its directory. The command is deliberately not bound to the launch context, because the worker outlives the call.
4. Set the environment to the filtered one plus `PEEN_CONFIG_DIR=<document.ConfigDirectory>`, appended last so an inherited value never applies.
5. Create an `os.Pipe` and use its write end as both stdout and stderr. `StdoutPipe` is not used because `Wait` closes that pipe and would cut the log relay off mid-drain.
6. Set `Setpgid`, so the worker leads its own process group and a stop can signal the job processes it started.
7. Start the process. On failure both pipe ends are closed and the error is returned.
8. Close the parent's copy of the write end and start a goroutine that runs `workerlog.Relay` on the read end with a context that is not cancelled when the launch context ends. The relay stops at EOF, which arrives when every process holding the write end has exited.
9. Log `control worker started` with the session, generation, workspace, and PID, and return the `process`.

### Stopping and waiting

`process.Stop` sends `SIGTERM` to the process group (`kill(-pid)`), then waits for the worker to exit, the caller's context to end, or the 10 second `terminateGrace`. If the worker has not exited by then it sends `SIGKILL` to the group and waits for the exit. It sends `SIGKILL` to the group after the worker exited too, so a command that ignored `SIGTERM` does not outlive its worker. A signal that finds no such process (`ESRCH`) is not an error.

`process.Wait` blocks until the worker exits and returns its exit code. `wait` runs `exec.Cmd.Wait` once under a `sync.Once`, so `Stop` and `Wait` may be called concurrently and both see the same result. A non-zero exit is reported through the exit code, not as an error.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Options` | `BinaryPath`, base `Environment`, and `ProviderCredentialKeys`. |
| `New` | Resolves the binary and filters the environment. |
| `Launcher` | Implements `worker.Launcher` for `worker.KindControl`. |
| `Launcher.Launch` | Starts one `peen worker` child in the session workspace. |
| `process` | Implements `worker.Process`: `Describe` (the PID), `Stop`, `Wait`. |
| `documentReader` | Hands the launch document to the child through a pipe. |
| `startWorkerLogRelay` | Closes the parent's write end and relays the worker's output through the controller's logger. |
| `terminateGrace` | 10 seconds between `SIGTERM` and `SIGKILL`. |

## Files

| File | What is in it |
| --- | --- |
| `controlspace.go` | The launcher, the launch document pipe, the log relay start, and the process wrapper. |
| `controlspace_test.go` | One test: a fake worker script dumps its environment, and the test asserts the controller-only settings are withheld, the provider credentials and ordinary variables are kept, and `PEEN_CONFIG_DIR` comes from the launch document. |

## Rules for changing it

- Read [`.agents/rule-details/security.md`](../../../../.agents/rule-details/security.md) first.
- The credential travels on stdin only. Never put the launch document or any part of it on the command line, in the environment, or in a file.
- The process starts from an argument list. Do not build a shell string here.
- The worker's environment always goes through `config.ControlWorkerEnvironment`. A new controller-only setting belongs in `workerEnvironmentReserved` in `internal/pkg/config`, not in a filter here, and `TestLaunchWithholdsControllerSettingsFromTheWorker` gets a case for it.
- `PEEN_CONFIG_DIR` is appended after the inherited environment on purpose. The system worker depends on the launch document deciding its configuration directory.
- Keep `Setpgid` and the group signal together. Signalling only the worker would leave its job processes running.
- Keep the output pipe owned by this package. Switching to `StdoutPipe` loses the tail of the worker's log, and writing straight to the controller's file descriptors skips the audit sink.
- Do not bind the command to the launch context. The supervisor ends a worker with `Stop`.
- `make test-unit` runs the test, which needs `/bin/sh`. `make lint` must be clean.
