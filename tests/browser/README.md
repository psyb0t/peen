# browser_test

The browser suite drives the embedded control surface in a real browser against the production image. It proves what a person sees: connecting with a token, opening a workspace, a streamed turn with tool cards, skill markers, background updates, the running-agents panel, session links, the system agent, and recovery from a dropped WebSocket. It does not test the REST or WebSocket contract on its own (that is `tests/api`), and it does not unit test Svelte components (that is `make web-test`).

## Where it sits

Import path `github.com/psyb0t/peen/tests/browser`, package `browser_test`, build tag `browser`. Nothing imports it. It depends on [`tests/testinfra`](../testinfra) for the controller container and the mock provider, and on `internal/pkg/http/api` for the generated `OpenedSession` and `WorkspaceRootList` types it decodes.

## How it works

`TestMain` in `main_test.go` runs once per `go test` invocation:

1. `testinfra.Setup` builds the image from `Dockerfile`, starts the controller with the mock OpenAI-compatible provider, and waits on `/ready`.
2. `startBrowser` reserves a loopback port, then starts the pinned `psyb0t/stealthy-auto-browse` image (`browserImage`, pinned by digest) with host networking and `HTTP_LISTEN_HOST` and `HTTP_LISTEN_PORT` set to that address. Host networking is the only way the browser reaches the controller's loopback listener. The container gets no mounts.
3. `browserClient.waitForReady` polls the browser's `/health` every 100 ms until it answers 200.
4. After `m.Run`, the browser container is terminated and `Infra.Teardown` runs. A teardown error turns a passing run into exit code 1.

Every test talks to the browser through its HTTP command API: `browserClient.action` posts `{"action": ..., ...parameters}` to `/` and returns the `data` field of a `{"success": true}` answer. Screenshots come from `GET /screenshot/browser?whLargest=512`. The tests then read the page text, single elements, the browser's network log, and its console log, and assert on those.

The suite shares one controller, one browser tab, and one mock provider across all tests, so tests do not call `t.Parallel()`. Each test starts with `prepareBrowserTest`, which turns on console and network capture and registers a cleanup that logs the page text, network log, console log, and controller log when the test failed. Each test uses its own workspace directory under `/tmp` in the controller container, which gives it its own session.

Two provider controls from `testinfra` shape a turn:

- `EnableScriptedToolTurn` makes the mock answer a named user message with scripted tool calls and a final answer. The test registers `DisableScriptedToolTurn` as a cleanup.
- `HoldNextCompletion` blocks the next provider completion until `Release`, so a test can look at the page while a turn is still running. `holdNextProviderCompletion` registers `Release` as a cleanup, and `Release` is safe to call twice.

## Main types and functions

| Name | File | What it does |
| --- | --- | --- |
| `browserClient` | `client_test.go` | HTTP client for the Stealthy browser: `waitForReady`, `action`, `screenshot`. |
| `browserAction`, `browserText`, `browserElement`, `browserNetworkLog`, `browserConsoleLog`, `browserEvalStringResult` | `client_test.go` | Test-level wrappers that fail the test on a browser error and decode the answer. |
| `browserAPIRequest` | `client_test.go` | Posts JSON straight to the controller with the test token and an optional `X-Session-ID`. |
| `prepareBrowserTest`, `reportBrowserFailureState` | `helpers_test.go` | Per-test capture setup and failure diagnostics. |
| `openBrowserWorkspace` | `helpers_test.go` | Writes a `.keep` file so the workspace exists, loads `/`, connects with `testinfra.TestAPIToken`, waits for the open socket, and opens `/tmp/<name>`. Calling it again is the suite's "reload". |
| `sendBrowserMessage`, `waitForBrowserText`, `waitForBrowserElement`, `clickBrowserElement` | `helpers_test.go` | Composer and wait helpers. Waits use `browserRequestTimeout` (30 s). |
| `holdNextProviderCompletion`, `awaitProviderCompletionHold` | `helpers_test.go` | Hold a completion and wait until the provider received it. |
| `openBrowserAPISession`, `postBrowserNotice` | `helpers_test.go` | Open a session and post a notice over REST, for turns no person typed. |
| `requireNetworkRequest`, `requireNetworkResponse`, `requireNoNetworkRequest` | `assertions_test.go` | Checks on the browser's network log by method, path, and status. |
| `requireSafeBrowserDiagnostics` | `assertions_test.go` | Checks that no console entry holds the API token or the test message, that no entry is an error, and that every `peen.browser ` diagnostic is flat JSON with no key naming a token, message, body, content, data, or error, and that every event in `expectedBrowserDiagnostics` was logged. |
| `requireScreenshot`, `requireNamedScreenshot` | `assertions_test.go` | Fetch a PNG, check it decodes and fits in 512 px, and write it under `PEEN_BROWSER_TEST_ARTIFACT_ROOT` or `t.TempDir()`. |
| `assertNoDockerSocketMount` | `main_test.go` | Inspects the browser container and fails if `/var/run/docker.sock` is mounted. |

## Files

| File | What is in it |
| --- | --- |
| `main_test.go` | `TestMain`, browser container start, port reservation, the Docker socket mount check. |
| `constants_test.go` | Timeouts, browser action names, CSS selectors, fixture names and text, the pinned browser image, the JavaScript snippets the reconnect and transcript checks evaluate, and `expectedBrowserDiagnostics`. |
| `client_test.go` | The browser HTTP client and its test wrappers. |
| `helpers_test.go` | Shared setup: opening a workspace, sending a message, holds, REST helpers, failure reporting. |
| `assertions_test.go` | Shared checks: network log, console diagnostics, screenshots. |
| `turn_test.go` | One full turn: connect, open a workspace with a broken skill, a thinking reply, a scripted `readFile`, `applyPatch`, `runCommand` turn, tool cards, the inspector's live events, network and console checks. |
| `skills_test.go` | A skill message as a collapsed marker, stored and live, and `skill.injected` only in the raw event list. |
| `backgroundupdates_test.go` | A handler-started turn rendered as a background update with no raw tags, live and after a reload. |
| `childagents_test.go` | The running-agents panel for a child waiting on a question, and its Stop button. |
| `reconnect_test.go` | A WebSocket dropped mid-turn recovers and the reply renders once. |
| `sessionlinks_test.go` | `/?session=<id>` opens that session's chat after connecting. |
| `systemagent_test.go` | `/system-agent "..."` in the composer and a plain follow-up in the system session. |

## What it needs to run

- Docker, reached through the socket the DIND dev container mounts.
- Network access on first run to pull the pinned browser image and to build the Peen image.
- `PEEN_BROWSER_TEST_ARTIFACT_ROOT`, optional. `make test-browser` sets it to `.testing/browser-artifacts/`. Each screenshot lands in its own `<name>-*` directory there, and nothing removes them.

## Adding a test

1. Put it in the file that owns its subject, or add a file named for the new subject. Do not add a subdirectory: it would be a new package with its own `TestMain`.
2. Start with `prepareBrowserTest(t)`.
3. Give the test its own workspace name constant and open it with `openBrowserWorkspace`, so the test has its own session and does not depend on another test's page state.
4. Shape the turn with `EnableScriptedToolTurn` or `holdNextProviderCompletion`, and register the matching cleanup.
5. Wait with `waitForBrowserText` or `waitForBrowserElement`, never with a sleep. Assert on page text, elements, or the network log.
6. Put a selector or constant one test uses in that test's file. Move it to `constants_test.go` when a second file needs it.

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` first, and `.agents/rule-details/web.md` when a control surface change is the reason for the test.
- The selectors in `constants_test.go` are a contract with `web/src`. A markup or class change in the control surface needs the matching selector change here and a rebuilt `internal/pkg/http/server/web/dist` (`make web-build`), because the image serves the embedded build.
- Never give the browser container a workspace mount or the Docker socket. `TestControlSurfaceCompletesATurnInARealBrowser` checks the socket.
- Keep the browser image pinned by digest.
- The console diagnostics check is a privacy boundary: a new `peen.browser` diagnostic must not carry a token, message text, or nested data.
- Infrastructure boots once in `TestMain`. Do not boot it per test, and do not skip when Docker is missing.
- Run it with `make test-browser`.
