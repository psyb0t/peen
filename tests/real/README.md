# realtest

The real suite runs Peen against live model providers. It builds the controller from this checkout, starts it as a host process on a disposable fixture, and sends real turns over the WebSocket, so it proves the parts a mock cannot: that a real model follows the harness, that tools, hooks, skills, child agents, compaction, cancellation, job signals, images, and the system agent work with a real provider's wire behavior. It is opt-in, costs money, and its results depend on the model, so it is not part of any default target or of CI.

## Where it sits

Import path `github.com/psyb0t/peen/tests/real`, package `realtest`, build tag `real`. Every file ends in `_real_test.go`. Nothing imports it. It depends on:

- `internal/pkg/config` for `Parse`, `Config.Upstreams`, and `Upstream`;
- `internal/pkg/agent` for `NewDriver`, `NewRegistry`, and `RegistryOptions`;
- `internal/pkg/harness` for `NewResolver` and `DefaultLimits`;
- `internal/pkg/http/api` for the generated REST types it decodes, and `internal/pkg/http/server` for `ErrorCodeTurnCancelled`;
- `github.com/psyb0t/elelem` for one direct provider request.

It does not use `tests/testinfra`, starts no container, and has no `TestMain`.

## How it works

### Provider configuration

`realConfig` calls `config.Parse()` on the test process's environment. `scripts/make/test_real.sh` puts the deployment `.env` there through `docker run --env-file`, after stripping quotes into a temporary file with a 077 umask. `PEEN_TEST_DEFAULT_MODEL` replaces the configured default model; the script sets it to `zai/glm-5.3-flash` unless the caller exports another. When `PEEN_STATE_DIR` is empty, `realConfig` sets it to a temporary directory with `t.Setenv`, so no test calls `t.Parallel()`.

### The fixture

`newRealHarnessFixture` builds a disposable tree under `t.TempDir()`. It must not sit inside the repository: the harness resolver treats every ancestor of a workspace as a context layer, and a fixture in the checkout would inherit Peen's own `.agents/` tree.

- `config/` holds an `AGENTS.md` with a marker, the root agent `default`, a `config-observer` skill, and `hooks.yaml`.
- `workspace/projects/catalog/service/` is the directory sessions open. Each level from `workspace/` down has its own `AGENTS.md` marker and an observer skill. The service has a Go module with `internal/status/status.go` (`Label` returns `"pending"`) and its test, a 1500 line `NOTES.md`, the `fixture-service` skill, the read-only `fixture-reviewer` agent, a `fixture.wake` event handler, and its own `hooks.yaml`.
- `state/` is a sibling of `config/`, and `audit/` receives the JSON audit log.
- The worker socket directory is `os.MkdirTemp("", "pw")`, outside the test-named temporary directory, and `assertRealHarnessSocketBudget` fails early when a session socket under it would exceed 107 bytes.

The hooks carry the fixture's policy. The config hooks run the test binary itself as the hook command (`os.Args[0]` with `-test.run=^TestRealHarnessHookHelper$` and `PEEN_REAL_HOOK_HELPER=enabled`): `postReadFile` on `status.go` writes a marker file in the hook state directory, `preApplyPatch` denies until that marker exists, and `preToolUse` on `runCommand` denies every command except `go test ./...` and `sleep 300`. The workspace and catalog hooks inject a message before a patch. The service hooks deny `writeFile` and `editFile` and emit a queued `fixture.patch.applied` event after a patch.

### The controller process

`buildRealHarnessBinary` runs `go build ./cmd` into a temporary directory. `startRealHarnessPeenWith` reserves two loopback addresses, generates a random API token, and starts `<binary> run` in the fixture workspace. `realHarnessEnvironment` starts from the test process's environment, so provider keys reach the controller, then pins every directory and worker setting to the fixture: config, state, socket, and workspace root directories, empty Docker profiles, default agent space, worker image, host username and home, `PEEN_DOCKER_SOCKET` set to a path that holds no socket so the controller keeps the `control` agent space on any machine, `PEEN_AGENT=default`, the listen addresses, upstreams, default model, token, a 20 minute model request timeout, the audit log directory, and `LOG_LEVEL=debug`. It deletes the four context and output budget settings in `realHarnessBudgetSettings`, so each model runs with its full window, and applies the test's overrides last.

`awaitRealHarnessReady` polls `/ready` for up to 30 s. `stop` sends an interrupt and waits 15 s. Output goes to a locked buffer that failure messages print.

### Talking to it

`openRealHarnessSession` opens a workspace over REST. `dialRealHarnessWebSocket` connects with the `peen.v1` and bearer subprotocols. `writeRealHarnessMessage` sends `message.send` with the session in the frame metadata and returns the frame ID. The controller echoes that ID as `triggeredBy` on the completion, which is how `awaitRealHarnessWebSocketResult` finds its own answer among every frame the session broadcasts. `readRealHarnessWebSocketEvent` renews a 4 minute idle deadline per frame, so a slow turn that keeps emitting events is not a failure and a silent one is.

### The tests

| Test | File | What it proves |
| --- | --- | --- |
| `TestRealHarnessExecutesTheFullCodingLifecycle` | `lifecycle_real_test.go` | One task: use a skill, launch the reviewer child, read two files, patch them, run the fixture test. It then checks the tool order, denied direct writes, the child run, the job, the delivered patch event, the edited files, one `control` worker generation, one completed turn, gapless increasing event sequences that name known turns and that generation, model runs and per-round calls with token usage, and the context and prompt snapshots. A wake notice then starts a second turn in the same generation. A recording proxy in front of the selected provider checks which markers the first and later requests carried, and the audit log is checked for the hook, skill, child, and wake entries. |
| `TestRealHarnessFixtureResolvesAllInstructionLayers` | `lifecycle_real_test.go` | The fixture itself resolves all five `AGENTS.md` layers. Needs no provider. |
| `TestRealHarnessHookHelper` | `lifecycle_real_test.go` | Not a test. It is the hook command, and returns at once unless `PEEN_REAL_HOOK_HELPER=enabled`. |
| `TestRealHarnessOneSessionServesManyClientsAndQueuesMessages` | `session_real_test.go` | A second client that sent nothing receives the turn's live events and completion, and a message sent during the turn is answered `queued`, joins the running turn, and leaves exactly one turn. |
| `TestRealHarnessCancelsALiveTurn` | `cancel_real_test.go` | A cancel sent after the first live `tool.result` ends the turn with `message.failed` and the turn-cancelled code, and the turn is stored as cancelled. |
| `TestRealHarnessReconfiguresAnIdleSessionsAgentSpace` | `operations_real_test.go` | A move to `control` records a decision and the next turn runs in a new worker generation while the old one is stopped. An unknown agent space is refused with 403. |
| `TestRealHarnessCompactsALongSession` | `operations_real_test.go` | With a 20000 token context and `summarize` mode, three turns (large, small, large) produce a compaction row with a summary and a model run in the `compaction` stage. |
| `TestRealHarnessSignalsARunningJob` | `operations_real_test.go` | A stop signal reaches a running `sleep 300`, the turn ends, and the signal record and a non-zero exit code are stored. |
| `TestRealHarnessShowsTheModelImages` | `images_real_test.go` | A red PNG attached to `message.send` and a blue PNG read with `readFile` are both named by the model, and the read image is stored as an injected image message. Needs an image-capable model. |
| `TestRealProvidersListModels` | `providers_real_test.go` | Every configured upstream lists at least one model. |
| `TestRealProviderOutputLimitCoversReasoning` | `outputlimit_real_test.go` | At the highest reasoning level and a 512 token output limit, the provider stops with finish reason `length` and at most 512 completion tokens. Needs a reasoning model. |
| `TestRealSystemAgentReadsMetrics`, `TestRealSystemAgentAsksBeforeChangingTheConfiguration` | `systemagent_real_test.go` | With `PEEN_SYSTEM_AGENT=true`, the system agent calls `readMetrics`, and it asks before it edits the config directory's `AGENTS.md`, which stays unchanged until the test approves. |

## Main types and functions

| Name | File | What it does |
| --- | --- | --- |
| `realHarnessFixture`, `newRealHarnessFixture`, `writeRealHarnessFile`, the hook document builders | `fixture_real_test.go` | The disposable tree. `writeRealHarnessFile` refuses to overwrite a path. |
| `runningRealHarnessPeen`, `buildRealHarnessBinary`, `startRealHarnessPeen`, `startRealHarnessPeenWith`, `realHarnessEnvironment`, `stop` | `process_real_test.go` | The controller process. |
| `openRealHarnessSession`, `dialRealHarnessWebSocket`, `writeRealHarnessMessage`, `awaitRealHarnessWebSocketCompletion`, `awaitRealHarnessWebSocketResult`, `readRealHarnessWebSocketEvent`, `realHarnessEventSession` | `client_real_test.go` | The WebSocket client. |
| `getRealHarnessJSON[T]`, `listRealHarnessMessages`, `listRealHarnessEvents`, `publishRealHarnessWakeEvent`, `waitForRealHarnessWake` | `client_real_test.go` | REST reads with the token and `X-Session-ID`. `listRealHarnessEvents` pages to the end. |
| `assertRealHarness*` | `assertions_real_test.go` | Checks on files, the transcript, agent runs, jobs, worker generations, turns, snapshots, events, model runs, and the audit log. |
| `realHarnessProviderProxy`, `assertRealHarnessProviderContext` | `providerproxy_real_test.go` | A forwarding proxy that records, per provider request, which markers appear in any string of the payload and how many messages each role has. |
| `runRealHarnessTurn`, `reconfigureRealHarnessSession`, `awaitRealHarnessRunningJob`, `signalRealHarnessJob` | `operations_real_test.go` | Helpers for the operations tests. |
| `realSessionCollector` | `session_real_test.go` | Reads one client's feed on its own goroutine until the named completion. |
| `realSystemTurn` | `systemagent_real_test.go` | A system session with `send` (sets `system: true`) and `await` (calls back on `question.asked`, ends on `turn.completed`). |
| `realConfig`, `upstreamByName` | `providers_real_test.go` | Provider configuration from the environment. |

## Files

| File | What is in it |
| --- | --- |
| `constants_real_test.go` | Timeouts, API paths, fixture names, markers, the lifecycle task text, the dropped budget settings. |
| `fixture_real_test.go` | The fixture tree, agents, skills, hooks, and the socket budget check. |
| `process_real_test.go` | Building, starting, configuring, and stopping the controller. |
| `client_real_test.go` | WebSocket and REST helpers. |
| `assertions_real_test.go` | Shared assertions for the lifecycle and session tests. |
| `providerproxy_real_test.go` | The recording provider proxy and its assertions. |
| `providers_real_test.go` | `realConfig` and the model listing test. |
| `lifecycle_real_test.go`, `session_real_test.go`, `cancel_real_test.go`, `operations_real_test.go`, `images_real_test.go`, `outputlimit_real_test.go`, `systemagent_real_test.go` | One subject each, as in the table above. |

## What it needs to run

- A `.env` in the checkout with `PEEN_UPSTREAMS` and the provider keys it names. The file is gitignored and the script never prints its values.
- A default model, from `PEEN_TEST_DEFAULT_MODEL` or the script's default, that calls tools reliably, accepts images, and reasons. The upstream it names must be in `PEEN_UPSTREAMS`.
- Docker and `jq` on the host for `scripts/make/test_real.sh`, which runs `go test -race -tags real -count=1 -timeout=30m` in the dev image as the host user with host networking.
- `PEEN_TEST_RUN`, optional, a `-run` pattern that limits the run. `LOG_FILE` changes where the script appends its log, by default `/tmp/peen-test-real.log`.

## Adding a test

1. Name the file `<subject>_real_test.go` and keep one subject per file.
2. Get providers from `realConfig(t)`, build a fixture with `newRealHarnessFixture(t)`, start the controller with `startRealHarnessPeen` or `startRealHarnessPeenWith` and overrides, and register `t.Cleanup(func() { process.stop(t) })`.
3. Open the session on `fixture.service`, so all instruction layers and the service hooks apply.
4. Write the task as an explicit list of tool calls, as the existing tasks do. Remember the fixture hooks: only `go test ./...` and `sleep 300` may run, `writeFile` and `editFile` are denied, and a patch needs a prior read of `status.go`.
5. Assert on durable records and files, not on the model's wording. Where wording is all there is, match one lower-cased word.
6. Match completions by `triggeredBy`, never by "the next completion".

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` and `.agents/rule-details/security.md` first.
- Never print or log a value from `.env`, and never commit `.env`. The controller's output is printed on failure, so nothing that puts a key into controller logs may be added.
- Keep the fixture outside the repository and the worker socket directory outside the test-named temporary directory.
- Keep every deployment-specific setting pinned or cleared in `realHarnessEnvironment`. A setting inherited from the operator's `.env` tests their deployment instead of the fixture.
- The suite gives the controller no Docker socket and runs workers in the `control` agent space. A Docker agent space would need bind sources the host can see, which conflicts with the fixture's location.
- Do not add this suite to a default target or to CI. Run it with `make test-real`, and limit it with `PEEN_TEST_RUN='<pattern>' make test-real`.
