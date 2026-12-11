# cmd

`cmd` is the `peen` binary's entry point: package `main`, built with `go build ./cmd`. It builds the cobra command tree and holds the command-line front ends for running one turn, working with sessions, checking the controller, writing a first `.env`, and the hidden worker command. It holds no agent, session, or HTTP logic. Each command hands off to a package under `internal/pkg`.

This file covers the top-level files only. The subdirectories are separate programs with their own notes: `benchdriver/`, `benchrelay/`, `envexample/`, and `repogen/`.

## Who owns these files

Peen is built on [Servicepack](https://github.com/psyb0t/servicepack), and this directory mixes the two.

| File | Owner | Notes |
| --- | --- | --- |
| `main.go` | Servicepack | `make servicepack-update` overwrites it. Do not edit it. |
| `main_test.go` | Servicepack | Came with the framework in the initial commit and tests only `setProcessScope` in `main.go`. |
| `init.go` | Peen | Listed in `.servicepackupdateignore`. |
| `commands.go` | Peen | Listed in `.servicepackupdateignore`. `main.go` calls its `commands()`. |
| `exec.go`, `system.go` | Peen | Not shipped by the framework, so an update does not touch them. Each says so in a comment. |
| `commands_test.go`, `exec_test.go`, `execsettings_test.go`, `identity_test.go` | Peen | Tests for the files above. |

`.servicepackupdateignore` names only `cmd/init.go` and `cmd/commands.go`, because those are the two files the framework also ships.

## Where it sits

Nothing imports this package. `Dockerfile`, `scripts/make/servicepack/build.sh`, and `scripts/make/bench.sh` build it. The first two set `main.appName`, `main.buildCommit`, and `main.buildVersion` with `-ldflags`, and the benchmark build sets only `main.buildVersion`.

It imports:

- `internal/app`, `internal/pkg/service-manager`, `internal/pkg/services`, and `pkg/runner` for the controller lifecycle (`main.go`).
- `internal/pkg/control/client` for the control HTTP and WebSocket client.
- `internal/pkg/oneshot` for running one turn.
- `internal/pkg/config` and `internal/pkg/config/envtemplate` for configuration and the `.env` template.
- `internal/pkg/worker` and `internal/pkg/worker/run` for the worker command.
- `internal/pkg/nondumpable`, `internal/pkg/http/api`, and `internal/pkg/http/wsapi`.

## How it works

### Startup

`init` in `init.go` runs first. It replaces the framework's default `appName` (`servicepack`) with `peen`, unless a build set another name through `-ldflags`. When the first argument is `exec`, it also moves logging to stderr at once, because `exec` writes frames to stdout and service registration logs before the command runs.

`main` in `main.go` stamps `binary`, `commit`, and `version` into the global log scope with `setProcessScope`, calls `services.Init()` to register the four controller services, builds the root command, and executes it. Any error is logged as `command failed` and the process exits with status 1. `control-core` later reads the `version` key from the global scope to pick the worker image.

### The command tree

`buildRootCommand` adds three sets of commands:

- `run`: runs the controller through `runner.RunContext(ctx, app.GetInstance())`.
- One command per registered service name, from `servicemanager.GetInstance().Commands()`. A service exposes subcommands by implementing `Commander`. None of Peen's four services does.
- Peen's own commands, from `commands()`.

| Command | File | What it does |
| --- | --- | --- |
| `exec [flags] (--prompt <prompt> \| <prompt>)` | `exec.go` | Runs one turn in a workspace and exits. |
| `system [flags] (--prompt <prompt> \| <prompt>)` | `system.go` | Runs one turn as the system agent. |
| `session open <workspace>` | `commands.go` | Opens or resumes a workspace's session and prints its ID. |
| `session list` | `commands.go` | Lists sessions. |
| `session attach <session-id> [--cursor N]` | `commands.go` | Streams a session's events without starting a turn. |
| `session stop <session-id>` | `commands.go` | Cancels the session's active turn. |
| `control status` | `commands.go` | Reports whether a controller is reachable. It never starts one. |
| `config init --env-file <path> [flags]` | `commands.go` | Writes a new commented `.env` from the template, mode `0600`, and refuses an existing file. |
| `worker` (hidden) | `commands.go` | Runs one session worker from a launch document on stdin. |

### Reaching a controller

`newControlClient` parses the same `PEEN_` configuration the controller uses and builds a client for `PEEN_HTTP_LISTEN_ADDRESS` with `PEEN_API_TOKEN`. `runningControlClient` then calls `EnsureRunning`, which starts a controller when none answers and waits up to 30 seconds for it. The `session` commands and `system` go through it. `control status` only probes.

`config init` reads nothing but its own flags, so an installer can run it before any `.env` exists. The worker command reads nothing from the environment that chooses a session: the controller supplies the session, socket, credential, workspace, and agent space on stdin. It calls `nondumpable.Enable` before it reads that document.

### `exec` and `system`

`runExec` routes logs to stderr, builds the options, and calls `runOneTurn`.

`execRunOptions` turns flags and arguments into `oneshot.Options`. The prompt comes from `--prompt` or from the arguments joined by spaces, never both, and a prompt of `-` reads stdin. `execMessage` builds the `message.send` data: the model, reasoning effort, system prompt and mode, an output schema read from a file, and a timeout rounded up to whole seconds. It validates the message before any controller starts. The workspace defaults to the current directory and is made absolute. Answers to the agent's questions are read from stdin only when stdin is a character device and the prompt did not come from stdin.

`runOneTurn` installs signal handling and calls `oneshot.Run`. For `exec`, `oneshot` uses a running controller or starts one inside this process. For `system`, `connectRunningController` insists on a real controller, because one inside the command would not outlive the system agent's turn.

`execSignals` maps SIGINT, SIGTERM, and SIGHUP: the first is sent on the interrupt channel, which abandons startup or cancels the turn. The second cancels the context, which stops streaming and shuts down an in-process controller. The third exits with status 130. SIGPIPE is ignored so a closed output pipe fails the next write instead of killing the process.

Exit status: 0 when the turn completed, 1 when it failed, 130 when it was cancelled. `main.go` exits 1 on every error, so `exitWithTurnStatus` calls `os.Exit` itself with the status an `exitCodeError` carries, after the run function has cleaned up.

`routeLogsToStderr` rebuilds the log handler on stderr from `LOG_LEVEL`, `LOG_FORMAT`, and `LOG_ADD_SOURCE`, with `warn` as the default level.

## Main types and functions

- `main`, `setProcessScope`, `buildRootCommand`, `buildRunCommand` (`main.go`, Servicepack).
- `appName`, `buildCommit`, `buildVersion`: the link-time variables. `productName` and `servicepackDefaultName` in `init.go` decide the default name.
- `commands()`: Peen's command list.
- `sessionCommand`, `sessionOpenCommand`, `sessionListCommand`, `sessionAttachCommand`, `sessionStopCommand`, `controlCommand`, `controlStatusCommand`, `configCommand`, `configInitCommand`, `workerCommand`.
- `workerCommandDependencies`: the worker command's test seam for `enableNonDumpable`.
- `withController`, `runningControlClient`, `newControlClient`: reaching the controller.
- `execCommand`, `bindExecFlags`, `execOptions`, `runExec`, `runOneTurn`, `execRunOptions`, `execPromptArguments`, `execPrompt`, `execMessage`, `execTurnSettings`, `execWorkspace`.
- `execResult`, `execExitCode`, `exitCodeError`, `exitWithTurnStatus`: turning a turn's outcome into an exit status.
- `execSignals`, `routeLogsToStderr`, `isTerminal`.
- `systemCommand`, `runSystem`, `connectRunningController`.

## Files

| File | What is in it |
| --- | --- |
| `main.go` | The entry point, the process log scope, the root command, and `run`. Servicepack's. |
| `init.go` | The product name and the early stderr log routing for `exec`. |
| `commands.go` | `session`, `control`, `config`, and `worker`, and the control client helpers. |
| `exec.go` | `exec`, its flags and options, exit statuses, signals, and log routing. |
| `system.go` | `system`. |
| `main_test.go` | `setProcessScope`. Servicepack's. |
| `commands_test.go`, `identity_test.go` | The worker command failing before it reads the launch document, `config init` through the real root command with no `PEEN_` variable set, the binary and root command named `peen`, and the worker command hidden. |
| `exec_test.go`, `execsettings_test.go` | Flags to run options, the prompt sources, bad flags, the output schema and timeout, and exit statuses. |

## Rules for changing it

- Do not edit `main.go` or `main_test.go`. Add commands in `commands.go`, and startup behavior in `init.go`. See `docs/development.md`, "Servicepack-owned files".
- A new top-level file that the framework might also ship needs an entry in `.servicepackupdateignore`.
- `config init` must never parse `PEEN_` configuration or start a service. `TestConfigInitWritesTheEnvFileWithoutAnyPeenConfiguration` holds that.
- The worker command must call `nondumpable.Enable` before it reads stdin, must stay hidden, and must take nothing that chooses a session from flags or the environment. Read `.agents/rule-details/security.md`.
- No command here may open SQLite or build a runtime directly. They go through the control client or `internal/pkg/oneshot`.
- `exec` and `system` write the turn to stdout. Nothing else may print there. Logs go to stderr.
- Keep the exit statuses 0, 1, and 130. The `exec` help text states them, and scripts that call `peen exec` branch on them.
- A change to a command, flag, or exit status updates `docs/command-line.md` and the CHANGELOG in the same change.
- Read `.agents/rule-details/go.md` and `.agents/rule-details/go-tests.md`. `make test-unit` runs this directory's tests, and `make test-execution-forms` runs the built binary end to end.
