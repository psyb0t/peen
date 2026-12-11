# executionforms

The execution forms suite proves that a binary built with `go build` and a binary installed with `go install` behave the same as a host process: they serve the same HTTP and WebSocket contract, keep a session across a restart, pick up changed workspace rules, and refuse to start on an invalid selection. It runs the controller as a plain process with workers in the `control` agent space. It does not test the Docker image (that is `tests/api`) or the installer (that is `tests/installer`).

## Where it sits

Import path `github.com/psyb0t/peen/tests/executionforms`, package `executionforms`, build tag `integration`. Nothing imports it. It depends on [`tests/testinfra`](../testinfra) for `ProviderMock` and `ScriptedToolTurn` only, and on `internal/pkg/config` for `Config.HasDockerAuthority`. It does not call `testinfra.Setup`, starts no container, and has no `TestMain`.

## How it works

Each test builds a binary, prepares directories, starts a mock provider in the test process, and runs `<binary> run` as a child process.

1. `buildSourceForm` runs `go build -o <temp>/peen-source ./cmd` from the repository root. `buildInstalledForm` runs `go install ./cmd` with `GOBIN` set to a temporary directory, which produces a binary named `cmd`.
2. `newProcessState` creates, under `t.TempDir()`, a `config/` directory with `.agents/agents/default.md`, a `workspace/` with `AGENTS.md` and two fixture files, and names a sibling `state/` directory. The worker socket directory comes from `os.MkdirTemp("", "pw")`, because `t.TempDir()` embeds the test name and would push a session socket past the 107 byte Unix socket limit.
3. `launchPeen` starts the process in the workspace with an environment from `peenEnvironment`: every inherited `PEEN_` variable is dropped, then the config, state, socket, listen, metrics, upstream, default model, and token settings are set, then `PEEN_AGENT=default` unless `unsetAgent`, then the test's extra settings, which win. Standard output and error go to a locked buffer that a cleanup logs when the test failed. The command's context never cancels, so a stop can ask for a graceful shutdown.
4. `startPeen` is `launchPeen` plus `awaitReady`, which polls `/ready` every 10 ms for up to 30 s and fails early if the process exits.
5. `runningPeen.stop` sends an interrupt, waits 15 s for a clean exit, and kills the process and fails the test otherwise.

A turn goes through `sendWebSocketTurn`: it opens the workspace with `POST /api/v1/sessions/open`, dials `/ws/v1` with the `peen.v1` subprotocol and the bearer subprotocol, sends `message.send` with the session in the frame metadata, and reads frames until `message.completed` (3 minute limit) or fails on `message.failed`.

### Which tests run where

A controller that reaches a Docker daemon refuses the `control` agent space. The suite asks the production rule, `config.Config{}.HasDockerAuthority()`, and splits on the answer:

| Test | Runs when | Target that runs it |
| --- | --- | --- |
| `TestExecutionFormsExposeTheRestartSafeHTTPContract` | no Docker daemon answers | `make test-execution-forms` |
| `TestExecutionFormsServeATurnWithTheDefaultAgent` | no Docker daemon answers | `make test-execution-forms` |
| `TestExecutionFormsRefuseControlBesideADockerDaemon` | a Docker daemon answers | `make test-coverage` |
| `TestExecutionFormsRefuseToStartOnInvalidSelection` | always | both |

### What the tests check

- The restart-safe contract runs once per form. The authenticated scenario checks that a WebSocket dial with no token gets 401, runs a scripted `readFile`, `editFile`, `runCommand` turn and a scripted `readFile`, `applyPatch`, `runCommand` turn and reads the resulting files from the workspace, stops and restarts the process on the same directories, reads the first session's history from `GET /api/v1/messages`, rewrites the workspace `AGENTS.md` and checks the next turn's system prompt holds the new text, checks `/metrics` is 404 on the API listener and served on the metrics listener, and checks `peen.db` is in the state directory and not in the config directory. The unauthenticated scenario starts with an empty token and runs one turn with no credential.
- The default agent test removes the custom `default` agent, leaves `PEEN_AGENT` unset, and checks the provider received the embedded general-purpose agent's instructions.
- The refusal tests start the process with a bad setting, require that `/ready` never answers 200, that the process exits on its own with code 1 within 20 s, and that its output names the cause.

## Main types and functions

| Name | File | What it does |
| --- | --- | --- |
| `executionForm`, `buildSourceForm`, `buildInstalledForm`, `executionFormsRepositoryRoot` | `build_test.go` | The two ways to produce the binary. |
| `processConfig`, `processState`, `runningPeen`, `lockedBuffer` | `process_test.go` | One controller process and its directories. |
| `newProcessState`, `launchPeen`, `startPeen`, `peenEnvironment`, `awaitReady`, `reserveLoopbackAddress`, `(*runningPeen).stop` | `process_test.go` | Process lifecycle. |
| `sendWebSocketTurn`, `openExecutionFormsSession`, `assertUnauthorized`, `assertSessionHistory`, `assertPrivateMetrics`, `assertWorkspaceFile`, `fetchURL`, `writeFile` | `helpers_test.go` | Reaching the process and shared checks. |
| `runAuthenticatedFormScenario`, `runUnauthenticatedFormScenario`, `jsonToolTurn`, `patchToolTurn`, `removeCustomDefaultAgent` | `contract_test.go` | The contract scenarios and their scripted turns. |
| `dockerDaemonReachable`, `requireNoDockerDaemon`, `awaitRefusal`, `assertRefusalExit`, `assertNotReady` | `refusal_test.go` | The environment split and the refusal checks. |

## Files

| File | What is in it |
| --- | --- |
| `constants_test.go` | Paths, headers, timeouts, fixture content, and the refusal messages the tests expect. |
| `build_test.go` | Building and installing the binary. |
| `process_test.go` | Starting, configuring, waiting for, and stopping the process. |
| `helpers_test.go` | HTTP and WebSocket helpers and shared assertions. |
| `contract_test.go` | The restart-safe contract and the default agent test. |
| `refusal_test.go` | Startup refusals. |

## What it needs to run

The Go toolchain on `PATH` (the dev image has it), free loopback ports, and a writable temporary directory. It needs no Docker daemon. The repository vendors its modules in `vendor/`.

## Adding a test

1. Decide whether the test needs the `control` agent space. If it runs a turn, it does, so call `requireNoDockerDaemon(t)` first.
2. Build with `buildSourceForm` unless the test is about the difference between forms.
3. Create a `testinfra.NewProviderMock()`, register `provider.Close`, and call `newProcessState`.
4. Start with `startPeen` and register `t.Cleanup(func() { process.stop(t) })`, or use `launchPeen` and `awaitRefusal` for a process that must not start.
5. Put extra `PEEN_` settings in `processConfig.environment`.

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` first, and `.agents/rule-details/config.md` when a startup refusal message changes, because `constants_test.go` holds the exact text.
- Keep the state directory a sibling of the config directory. The controller refuses state inside the directory it mounts into workers.
- Keep stripping inherited `PEEN_` variables in `peenEnvironment`, or the developer's shell changes the result.
- Do not point the worker socket directory under `t.TempDir()`.
- A test that needs `control` must not run where a Docker daemon answers, and the refusal test for that case must keep running where one does. Both halves have to stay covered by some Make target.
- Run it with `make test-execution-forms`. `make test-coverage` also compiles and runs it, with the Docker socket present.
