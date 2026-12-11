# testinfra

`testinfra` is the shared harness of the black-box test suites. It builds Peen's production image from the repository `Dockerfile`, starts the controller in a container with a fixed test configuration, and serves a local OpenAI-compatible provider mock that the controller uses as its only model provider. It also gives tests the handles they need to drive that controller: URLs, an HTTP client, fixture file writes, restarts, crashes, and control over what the mock answers. It is not a test suite for Peen itself, it holds no assertions about Peen's behavior, and production code never imports it.

## Where it sits

Import path: `github.com/psyb0t/peen/tests/testinfra`.

Imported by:

- `tests/api`: `Setup` once in `TestMain`, then nearly every exported function.
- `tests/browser`: `Setup`, `Teardown`, `APIURL`, `HTTPClient`, `WriteWorkspaceFile`, `HoldNextCompletion`, the scripted turn types, and `AppLogs`.
- `tests/executionforms`: only `NewProviderMock` and `ProviderMock`, because that suite starts Peen as a process and needs the provider mock without the container.

It imports nothing from Peen's own packages. It depends on `testcontainers-go`, the Docker client in `github.com/moby/moby/client`, `ctxerrors`, and `ctxscope`. The tool names and wire formats it mirrors (`readFile`, `editFile`, `applyPatch`, `runCommand`, the `<toolOutput tool=` wrapper, the `<message ` block) are copied as constants, so a rename in `internal/pkg/agent` has to be repeated here.

## How it works

### Setup

`Setup(ctx)` runs these steps in order:

1. `repoRoot` walks up from the test's working directory to the directory that holds `go.mod`. That directory is the image build context.
2. `newOpenAIModelsMock` starts the provider mock on an `httptest.Server`.
3. `startApp` builds the image and starts the container under one 25 minute timeout (`appBootTimeout`). After the build it calls `reserveLoopbackAddressPair`, which listens twice on `127.0.0.1:0` with both listeners open, reads the two ports the kernel picked, and closes them. The two addresses become `PEEN_HTTP_LISTEN_ADDRESS` and `PEEN_METRICS_LISTEN_ADDRESS`.

The image build does not go through testcontainers. `buildAppImage` takes the build context from a testcontainers request, then calls `ImageBuild` on its own Docker client with the classic builder (`build.BuilderV1`) and keeps that client open until the build stream is read to the end. The build output goes to standard error. `retryAppImageBuild` runs the build up to five times, waiting 15 seconds before the second attempt and doubling the wait after each failure, and stops early when the context ends.

The container runs with host networking and `/tmp` as its working directory. Its entrypoint is `/bin/sh -ceu` with a bootstrap script that creates the configuration directory `/var/tmp/peen` and the state directory `/var/tmp/peen-state`, copies the fixture `AGENTS.md` and the fixture agent `default.md` into the configuration directory, and then runs `exec /app/app run`. The configuration and state directories are siblings outside `/tmp`, because the tests open `/tmp` itself as a workspace and Peen refuses a workspace that contains either directory.

`appEnvironment` sets the controller's environment: `PEEN_MAX_CONCURRENT_AGENT_RUNS=7`, `PEEN_CONFIG_DIR`, `PEEN_STATE_DIR`, `PEEN_AGENT=default`, `PEEN_CRASH_RECOVERY=resume`, the two listen addresses, `PEEN_UPSTREAMS` with one provider named `integration` of type `openai` that points at the mock, `PEEN_DEFAULT_MODEL=integration/test-model`, `PEEN_API_TOKEN` set to the fake `TestAPIToken`, `PEEN_SYSTEM_AGENT=true`, `PEEN_WORKSPACE_MCP=true`, and `PEEN_TEST_PROVIDER_KEY` set to the fake `TestProviderKey`.

Readiness is `waitForReady`: it sends `GET /ready` every 10 milliseconds until the answer is 200 or the context ends. The container request sets no log wait strategy, and `TestAppContainerRequestDoesNotUseLogReadiness` holds that.

A failure after the build goes through `failedContainerSetup`, which terminates the container, removes the image, closes the mock, and returns the joined errors.

### Coverage variant

When `SERVICEPACK_COVDATA_DIR` is set, `appCoverageFor` checks that it names an existing directory inside the repository root. The image is then built with the build argument `PEEN_ENABLE_COVERAGE=true`, the directory is bind-mounted at `/tmp/peen-coverage`, `GOCOVERDIR` points there, and the container runs as the host UID and GID so the coverage files are owned by the caller. `make test-coverage` is the target that sets this variable.

### Variants

`(*Infra).StartVariant(ctx, options)` starts a second controller from the image the base `Infra` built. The variant gets its own provider mock, its own two listener addresses, and its own state. `VariantOptions.Environment` adds or replaces variables, `UnsetEnvironment` removes variables the base environment sets, and `CronConfiguration` is written into the container and copied to `.agents/cron.yaml` in the configuration directory by an extra bootstrap line before the controller starts. A variant has an empty `image` field, so its `Teardown` stops the container and the mock and leaves the image to the base `Infra`. `StartVariant` has no timeout of its own. The caller's context bounds it.

### Lifecycle operations

- `Teardown` terminates the container, removes the image when this `Infra` owns it, and closes the mock. It returns the joined errors.
- `Restart` stops the container with a 30 second grace period, starts it again, and waits for `/ready`. State and workspace files survive because the container is the same.
- `CrashAndRestart` sends `SIGKILL` to the container through the Docker client, waits for it to stop, starts it, and waits for `/ready`, all inside 30 seconds.

### Provider mock

`openAIModelsMock` answers four paths: `/models` and `/v1/models` with one model, `test-model`, and `/chat/completions` and `/v1/chat/completions` with a completion. A completion request for another model gets 400.

Each completion request is handled in this order:

1. The system prompt, the `reasoning_effort`, and the full message list are recorded.
2. If a hold is installed, the request takes it and blocks (see below).
3. A request with `stream` false is a structured output call. It gets one JSON completion whose content is the active script's `StructuredAnswer`, or `{"answer":7}` when there is none. A `response_format` other than `json_schema` or `json_object` gets 400.
4. A streaming request with no script gets the default stream: reasoning `integration reasoning`, then the text `integration completion N`, where N counts default completions of this mock.
5. A streaming request under a script is answered by the script.

A script (`ScriptedToolTurn`) has two modes:

- Fixed mode, when `Calls` is empty. The mock counts the tool messages after the last user message equal to `UserMessage` and answers by that count: 0 is `readFile` with `ReadFileArguments`, 1 is `applyPatch` when `ApplyPatchArguments` is set and `editFile` otherwise, 2 is `runCommand`, and any higher count is the text `FinalAnswer`. The call IDs are the fixed `ScriptedCallID*` constants. When no user message equals `UserMessage`, the count covers the whole transcript, so in this mode a request from any other conversation is answered by the script too.
- Calls mode, when `Calls` is set. The round is the number of tool results after the last user message that equals `UserMessage`, or whose `<message ...>` block body does. Round N issues `Calls[N]` with the ID `ScriptedCallID(N)`, and a round past the end answers `FinalAnswer`. `ArgumentsFrom` builds a call's arguments from the earlier tool results, each taken out of its `<toolOutput>` wrapper. A request that does not hold `UserMessage` is matched against each entry of `Children` the same way, which is how a child agent's conversation is scripted by its task text. A request that matches nothing gets the default stream.

Every tool call is sent as one full delta followed by a closing chunk, and every stream ends with `data: [DONE]`.

`HoldNextCompletion` installs one hold. The next completion request that reaches the mock, whichever conversation it belongs to, closes `Observed` and blocks until `Release` is called or the controller cancels the upstream request, which closes `Cancelled`. Only one hold can be installed at a time, and a second call fails until a request has taken the first.

### Concurrency

The mock is one HTTP server shared by every test of a suite and by every session of the controller. Its state is guarded per kind: `holdMu` for the pending hold, `requestsMu` for the recorded requests, `scriptMu` for the active script, `promptMu` for the last system prompt and reasoning effort, and atomics for the counters. The script, the hold, the last system prompt, the last reasoning effort, and the request log are global to the mock. None is keyed by session, so a test that reads them assumes no other conversation is talking to the provider at that moment.

## Main types and functions

| Name | What it does |
| --- | --- |
| `Setup(ctx) (*Infra, error)` | Builds the image, starts the controller and the mock, waits for `/ready`. |
| `Infra` | One running controller with its mock. `App` is the testcontainers container. |
| `(*Infra).Teardown`, `Restart`, `CrashAndRestart` | Lifecycle, described above. |
| `(*Infra).StartVariant`, `VariantOptions` | A second controller from the same image with a changed environment or a `cron.yaml`. |
| `(*Infra).APIURL`, `MetricsURL`, `HTTPClient` | The API base, the private metrics listener, and a client with a 30 second timeout. |
| `(*Infra).WriteWorkspaceFile` | Copies one file to a relative path below `/tmp` in the container. The copied file is owned by root. Absolute paths and paths that climb out are refused. |
| `(*Infra).SnapshotStateDatabase` | Copies one SQLite database of the state directory to a host directory as a single file made by `sqlite3 .backup`, so the database and its write-ahead log belong together. |
| `(*Infra).CopyStateFiles` | Copies named files from the state directory to a host directory, skipping a file that does not exist and returning any other copy error. |
| `(*Infra).AppLogs` | The container's logs so far. |
| `(*Infra).DefaultModel`, `ModelDiscoveryObserved` | The model reference `integration/test-model`, and whether the controller listed the mock's models. |
| `(*Infra).LastSystemPrompt`, `LastReasoningEffort` | Values of the most recent completion request the mock received. |
| `(*Infra).ProviderRequestsFor`, `SystemPromptFor`, `ReasoningEffortFor` | The requests, and the latest system prompt and reasoning effort, of the conversations whose user messages contain a given text, so a test reads only its own turn. |
| `(*Infra).ProviderRequests`, `ProviderMessage` | Every completion request received so far, oldest first, as message lists. A test notes the length before acting and reads the tail afterwards. |
| `(*Infra).EnableScriptedToolTurn`, `DisableScriptedToolTurn` | Install and remove the one active script. |
| `ScriptedToolTurn`, `ScriptedToolCall`, `ScriptedCallID`, `ScriptedCallID*` | The script types and the call IDs the mock assigns. |
| `(*Infra).HoldNextCompletion`, `CompletionHold` | Block the next completion until released. |
| `ToolOutputText` | Returns the text inside a `<toolOutput>` wrapper, or the input when there is no wrapper. |
| `NewProviderMock`, `ProviderMock` | The mock alone, for suites that run Peen as a process. It exposes `BaseURL`, `DefaultModel`, the script switches, `LastSystemPrompt`, and `Close`. |
| `TestAPIToken`, `TestProviderKey`, `ProviderKeyEnvName` | The fake credentials the controller is started with. They are placeholders, not secrets. |
| `ConfigInstructions`, `ContainerWorkingDirectory`, `DefaultProviderReasoning` | The fixture `AGENTS.md` text, `/tmp`, and the default reasoning text. |

Unexported pieces worth knowing: `startApp` and `appContainerRequest` (the container definition), `appEnvironment` (the controller's environment), `buildAppImage` and `retryAppImageBuild` (the image build), `failedContainerSetup` (cleanup on a failed start), `waitForReady`, `toolResultsAfter` and `scriptedToolMessageCount` (how a script finds its round), and `awaitCompletionRelease` (the hold).

## Files

| File | What is in it |
| --- | --- |
| `infra.go` | `Infra`, `Setup`, `Teardown`, `Restart`, `CrashAndRestart`, fixture file helpers, readiness, and the accessors that forward to the mock. |
| `appcontainer.go` | `startApp`, the container and image build requests, the build with retry, image removal, the coverage variant, the controller environment, port reservation, and `repoRoot`. |
| `variant.go` | `VariantOptions`, `StartVariant`, and the cron bootstrap change. |
| `providermock.go` | The mock server, request decoding, the structured completion, fixed-mode scripting, the hold, and `ProviderMock`. |
| `scriptedcalls.go` | Calls-mode scripting, child scripts, `ToolOutputText`, and the `<message>` block parser. |
| `providerstreams.go` | The server-sent event streams: default, text, tool call, and the fixed-mode round table. |
| `requests.go` | `ProviderMessage`, `ScriptedToolCall`, `ScriptedCallID`, and the request log. |
| `constants.go` | Paths, timeouts, the bootstrap script, fixture text, fake credentials, and wire-format names. |
| `appimageretry_test.go`, `infra_coverage_test.go` | Unit tests for the build retry, the coverage directory check, and the container and build request shapes. They carry no build tag. |

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` and `.agents/rule-details/go.md` first. The harness section of `go-tests.md` is the contract: each suite calls `Setup` once in `TestMain` and `Teardown` on every exit path, readiness waits on `/ready`, and Docker being unavailable is a failure, never a skip.
- Keep the real `Dockerfile`, the real binary, and the real startup path. Do not add a shortcut that skips migrations, provider discovery, or the production constructors.
- The configuration directory, the state directory, and the workspace root must stay three separate trees, with neither of the first two inside `/tmp`. The controller refuses to start or to open the workspace otherwise.
- `TestAPIToken` and `TestProviderKey` are fake by design. Never put a real credential here, and keep the provider key in the variable named by `apiKeyEnv` so `tests/api` can prove a command never sees it.
- The container gets no Docker socket and no bind mount except the coverage directory. Do not add one for a single test. Use a variant when a test needs different configuration.
- A change to the default completion text, the scripted call IDs, the round rules, or the bootstrap paths changes what `tests/api`, `tests/browser`, and `tests/executionforms` assert. Search all three before changing them.
- The mock's script, hold, and last-request values are global. A new feature that makes the controller call the provider in the background can break tests that hold or count requests. Prefer adding a keyed accessor over widening a global one.
- The untagged unit tests here run under `make test-unit` and `make test`. The container path is exercised by the suites that use it: `make test-api`, `make test-browser`, and `make test-coverage`. Run one target at a time.
