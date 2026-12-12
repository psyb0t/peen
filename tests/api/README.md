# tests/api

This is the API integration suite: 103 tests that drive the production image over REST and WebSocket, with a mocked model provider in place of a real one. It proves that the wiring between the HTTP server, the controller, the session workers, SQLite, the harness, and the tools works in the binary users run. It is not the place for package logic that a unit test can see, for browser behavior (`tests/browser`), for the installer (`tests/installer`), or for anything that needs a live provider (`tests/real`).

## Where it sits

Package `api_test` in `github.com/psyb0t/peen/tests/api`. Every file carries the build tag `integration`, so plain `go test ./...` compiles none of it. Nothing imports it.

It depends on:

- `tests/testinfra` for the controller container, the provider mock, variants, and fixture helpers. Read [its README](../testinfra/README.md) first.
- `internal/pkg/http/api` for the generated REST types it decodes responses into, and `internal/pkg/http/wsapi` for the generated WebSocket frame types it validates frames against.
- `pkg/http/api/client`, the published Go client, in `client_test.go`.
- `internal/pkg/http/server` for error code constants, and `internal/pkg/agent`, `session`, `tools`, `db`, `db/models`, `metrics`, and `harness` for event names, result types, and reading a copied `metrics.db`.
- `gorilla/websocket` and the MCP Go SDK as clients.

## How it works

### One controller for the whole suite

`TestMain` in `main_test.go` calls `testinfra.Setup` once with a 25 minute budget, stores the result in the package variable `integrationInfra`, runs the tests, and calls `Teardown`. A setup or teardown error exits with status 1. Every test talks to that one controller unless it starts a variant.

No test calls `t.Parallel()`. The tests run one after another in file name order, and much of the suite relies on that, because the provider mock's script, hold, request log, and last-request values are global (see below).

### Workspaces and sessions

Peen keeps one session per workspace, so the workspace a test opens decides what it shares.

- The shared workspace. `openAPIWorkspaceSession` opens `/tmp`, the container's working directory, and always returns the same session. `sendAPIWebSocketMessage` and `createAPIWebSocketSession` use it. Its transcript grows through the whole run, so tests on it assert on the tail of the message list or on "at least" counts. Some tests leave files in `/tmp` that later tests see: `AGENTS.md` and `service/AGENTS.md` from `restart_test.go`, and event handlers under `.agents/events/` from `wake_test.go`.
- A fresh workspace. `openFreshWorkspace(t, prefix, files)` writes a `README.md` fixture plus the given files into a new directory `/tmp/<prefix><uuid>` and opens a session on it. The transcript starts empty, so a test can assert exact message counts and exact provider request counts. Use this for anything new.
- The system session. `openSystemSession` posts to `/api/v1/sessions/system`. It is one session for the controller.
- A variant controller. `startAPIVariant(t, options)` starts a second controller with a changed environment or a `cron.yaml` and tears it down in a cleanup. `openVariantSession`, `dialVariantSession`, `variantRequest`, `variantSessionRequest`, and `variantMessages` are the variant counterparts of the base helpers. Use a variant only for configuration the base controller does not have: cron, the OpenAI API, the MCP control server, disabled core skills, a blank agent, another state directory.

Files written with `WriteWorkspaceFile` are owned by root. When the agent has to replace or delete a file, create it as the controller's user instead, with `seedContainerFile`, `fileAPIFixtureCommand`, or a scripted `writeFile` call.

### Driving a turn

1. Open a session and dial a socket filtered to it: `openSessionConnection(t, sessionID)`. A socket dialed with `dialAPIWebSocket(t, nil)` is global and also receives other sessions' frames.
2. If the model should do more than answer with text, install a script with `integrationInfra.EnableScriptedToolTurn` and register `t.Cleanup(integrationInfra.DisableScriptedToolTurn)`. Give the script a `UserMessage` equal to the message you send, so only your conversation follows it.
3. Send the message with `sendSessionMessage`. It goes through `writeAPIWebSocketSessionMessage`, which first checks that the frame decodes as the generated `wsapi.MessageSend`.
4. Read frames with `readFramesUntilTurnCompleted`, which returns every frame up to the `message.completed` of a message that ran as a turn and fails the test on `message.failed`. `awaitAPIWebSocketCompletion` does the same for the shared-session helpers and also collects event types and delivered request IDs. `awaitAPIWebSocketFailure` waits for a refusal.
5. Assert on what the turn left: stored messages (`storedMessages`, `toolMessages`, `collectAllMessages`), REST reads, files in the container (`readContainerFile`), and what the provider was sent (`providerRequestsSince(before)` with `before := len(integrationInfra.ProviderRequests())` taken before the message).

Every frame read through `readWebSocketEvent` or the `await*` helpers is checked against the generated `wsapi.ServerEvent` type by `assertValidServerFrame`. The suite is therefore also a running check that the server's frames match `api/asyncapi.yaml`.

To keep a turn open, call `integrationInfra.HoldNextCompletion()` before sending, register `t.Cleanup(hold.Release)`, wait on `hold.Observed` (`awaitAPIWebSocketProviderHold`), do what the test needs while the turn is running, and then call `hold.Release()`. `hold.Cancelled` closes when the controller cancels the model request. The hold goes to the next completion request of any conversation, so nothing else may reach the provider between the hold and your message.

### Timeouts

`requestTimeout` (30 seconds) bounds one REST call. `apiTestWebSocketReadTimeout` (30 seconds) bounds one whole call of `awaitAPIWebSocketCompletion` or `awaitAPIWebSocketFailure`. `readWebSocketEvent` allows two minutes per frame (`wakeTestStreamWindow`). Polling uses `require.Eventually` with per-area bounds, up to three minutes for crash recovery (`executionCrashRecoveryWait`). The Make target stops the whole run at 30 minutes.

## What the suite covers

| File | Covers |
| --- | --- |
| `agentspaces_test.go` | Listing agent spaces, opening a workspace in a named or default space, refusing an unknown space, reconfiguring and its decision history, one space per workspace, the removed profile routes. |
| `childagents_test.go` | `launchAgent` through the worker, a child that asks and is answered over the WebSocket, live `agent.run.*` frames and their feed rows, cancelling a child, child jobs and transcript shape, and recovery of a child and of a tree of children after a worker crash and after a controller crash. |
| `client_test.go` | The generated public Go client against the live API, with and without a token. |
| `commandenvironment_test.go` | A command the agent runs does not inherit the API token or the provider key, and cannot read them from `/proc`. |
| `cron_test.go` | A scheduled job runs through a regular worker and its history is listed. |
| `directoryharness_test.go` | `changeDirectory` reloads the harness for the new directory and the directory persists to the next turn. |
| `errors_test.go` | Error envelopes: 401, unknown session, validation, malformed session ID, 404 for each record kind, and the `Accept` check. |
| `execution_test.go` | Reading a paused execution without resuming it, resuming one after the current turn, and an unacknowledged command effect across a controller crash. |
| `harnesswiring_test.go` | Workspace hooks injecting into a worker turn, a handler block reaching a woken turn, disabled core skills and agents, and the default root agent. |
| `images_test.go` | Images in a message reach the model and replay on the next turn, `readFile` shows the model a workspace image, and data that is not an image is refused. |
| `jobtools_test.go` | Stop kills a foreground command and its child, `waitJob` timeouts and argument refusals, the `job.exited` notice and its duration, and a background job's completion reaching the next turn. |
| `learned_test.go` | Listing, reading, and deleting learned files, and refusing a name that leaves the learned directory. |
| `mcp_test.go` | A workspace MCP server: its tool, its status report, its instructions and resources, a user-invoked prompt, and an elicitation answered by the user. |
| `mcpserver_test.go` | The `/mcp/v1` control server: authentication, Host and Origin refusals, tools, resources, completion, and progress. |
| `messages_test.go` | Message pagination, streaming and persistence of a turn, the model audit, cancelling a turn, queueing onto an active turn, and no message submission over HTTP. |
| `metrics_test.go`, `readmetrics_test.go` | Worker metrics reaching `/metrics` and `metrics.db`, the private metrics listener, and the `readMetrics` tool. |
| `openaiapi_test.go` | `/openai/v1`: models, completions, continuation by session, streaming, structured output, and history stored once. |
| `restart_test.go` | Durable history and a fresh harness after a controller restart, and nested instructions staying unloaded. |
| `retention_test.go` | A variant controller with a short `PEEN_EXECUTION_RETENTION` and `PEEN_RETENTION_INTERVAL`: after its first pass, legacy streamed frames, step and event rows and workflow rows of finished executions are gone from consistent copies of `peen.db` and `workflows.db`, the file has fewer pages and no free pages, and transcripts, the feed, the execution tools and a new turn still work. The content blob sweep waits 10 minutes after startup, so the package tests cover it. |
| `scopedrules_test.go` | A path-scoped rule loading after the first matching read, and `PEEN_BLANK_AGENT`. |
| `sessionfeed_test.go` | Catching up from the feed after a reconnect, feed parameter and auth checks, and `notice.created` live and in the feed. |
| `skills_test.go` | A skill named at turn start or in a queued message, unknown skills, and how skills are stored. |
| `structuredoutput_test.go` | `outputSchema` on a message: a valid answer, an exhausted one, and an invalid schema. |
| `systemagent_test.go` | The system session, a system turn with `readMetrics` and its audit record, the `system` command line with and without a terminal, `sqlite3` access, and the refusals. |
| `telegram_test.go` | A controller with Telegram off starts and serves the API with unused bot settings present. |
| `tools_test.go` | `readFile`, `editFile` or `applyPatch`, and `runCommand` through production wiring, including a failed edit. |
| `turntimeout_test.go` | `timeoutSeconds` cancels the turn with reason `timeout` and fails the message with `TURN_TIMEOUT`. |
| `wake_test.go` | A notice and a background job exit each start a turn that streams to the session. |
| `websocket_test.go` | Turns surviving client disconnects, broadcast to global sockets, admission order while a worker starts, authentication, reasoning effort, and refusals of frames without an ID or that do not decode. |
| `workspacefiles_test.go` | The workspace file API: round trip, leaf deletion, links that leave the workspace, escapes, and size limits. |
| `workspacepolicy_test.go` | Refusing a workspace that exposes the state directory. |
| `workspacesession_test.go` | One session per workspace across the control surface, the OpenAI API, and cron, and a scheduled tick skipped as busy. |

## Main types and functions

| Name | File | What it does |
| --- | --- | --- |
| `integrationInfra` | `main_test.go` | The base controller every test reads. |
| `apiRequest`, `apiResponse`, `decodeResponse`, `requireAPIStatus`, `assertErrorCode` | `requests_test.go` | One REST call read to the end, typed decoding, and status and error code checks. `requireAPIStatus` adds the base container's logs to a failure. |
| `authenticatedHeaders`, `withHeader` | `requests_test.go` | The bearer and content type headers, and a copy with one more header such as `X-Session-ID`. |
| `getSession`, `listMessages`, `listModelRuns`, `listModelRunCalls` | `requests_test.go` | Typed reads of common endpoints. |
| `openAPIWorkspaceSession`, `openAPIWorkspaceSessionAt` | `websockethelpers_test.go` | Open the shared workspace or a named one. |
| `dialAPIWebSocket`, `openSessionConnection` | `websockethelpers_test.go`, `helpers_test.go` | Dial with the `peen.v1` subprotocol and the bearer subprotocol. The second filters to one session and closes in a cleanup. |
| `sendAPIWebSocketMessage`, `createAPIWebSocketSession` | `websockethelpers_test.go` | Send one message to the shared session and wait for its completion. |
| `writeAPIWebSocketSessionMessage`, `assertValidMessageSend` | `websockethelpers_test.go` | The one path every `message.send` goes through, with the contract check. |
| `awaitAPIWebSocketCompletion`, `awaitAPIWebSocketFailure`, `awaitAPIWebSocketEventOfType`, `assertNoAPIWebSocketEvent` | `websockethelpers_test.go` | Wait for a completion, a failure, a frame type, or silence. |
| `openFreshWorkspace`, `freshWorkspace` | `helpers_test.go` | A workspace only one test opens. |
| `sendSessionMessage`, `readFramesUntilTurnCompleted`, `readFramesIncludingFailures`, `framesOfType` | `helpers_test.go` | Send to a session and collect its frames. |
| `providerRequestsSince`, `nonSystemMessages`, `providerConversationText` | `helpers_test.go`, `childagents_test.go` | Read what the provider mock was sent. |
| `storedMessages`, `collectAllMessages`, `toolMessages`, `toolFailed`, `toolOutputText`, `userMessageContents` | `helpers_test.go` | Read the durable transcript, paging through it. |
| `seedContainerFile`, `readContainerFile`, `awaitFixtureCommand`, `fixtureCommandExitCode` | `helpers_test.go`, `jobtools_test.go` | Write, read, and run commands in the controller's container. |
| `readWebSocketEvent`, `assertValidServerFrame`, `awaitWebSocketEvent` | `wake_test.go` | The frame reader every helper uses, and the `wsapi.ServerEvent` check. |
| `listSessionFeed`, `collectSessionFeed`, `readAPISequencedFramesUntil` | `sessionfeed_test.go` | Feed pages and sequenced live frames. |
| `startAPIVariant`, `openVariantSession`, `dialVariantSession` | `harnesswiring_test.go` | Start a variant controller and reach it. |
| `variantRequest`, `variantSessionRequest`, `variantMessages` | `workspacepolicy_test.go`, `helpers_test.go` | REST calls to a variant. |
| `listAgentRuns`, `awaitAgentRuns`, `awaitAgentRunState`, `sendToAgentRun`, `crashFixtureWorker`, `keepChildAgentConnectionReading` | `childagents_test.go` | Child agent polling, answering a child, killing a worker by PID, and keeping a socket alive while a test polls REST. |
| `logAppOnImageFailure` | `images_test.go` | Logs the container output when the test fails. |

## Files

| File | What is in it |
| --- | --- |
| `main_test.go` | `TestMain`, path and header constants, timeouts, and fixture text for the restart and queue tests. |
| `requests_test.go` | REST request, response, and assertion helpers. |
| `websockethelpers_test.go`, `websocketconstants_test.go` | WebSocket dialing, sending, awaiting, and the frame and fixture names they use. |
| `helpers_test.go` | Fresh workspaces, frame collection, provider request reads, transcript reads, container file helpers, and variant message reads. |
| The 32 area files in the table above | The tests, each with the constants and helpers only that area uses. Several also hold helpers other areas call, as the table of functions shows. |

## Adding a test

1. Pick the file by subject. Add a file only for a subject a reader would look for on its own, and name it for that subject.
2. Open a fresh workspace with a prefix of its own. Use the shared workspace only when the test is about the shared session.
3. Script the model if the turn needs tool calls, anchored on your own `UserMessage`, and remove the script in a cleanup.
4. Send through `sendSessionMessage` and read through `readFramesUntilTurnCompleted`, so both contract checks run.
5. Assert observable results: REST responses, stored rows, frames, files, and provider requests. Do not read Go source or grep implementation text.
6. If the test counts provider requests, takes a hold, or reads `LastSystemPrompt`, make sure nothing it started is still running when it returns. A background job, a waiting child, or a woken turn that outlives the test will talk to the provider during the next one.
7. Put a helper or constant in the area file while one area uses it, and move it to `helpers_test.go`, `requests_test.go`, or the WebSocket helper files when a second area needs it.

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` before editing. It sets the tiers, the file layout, and the harness rules: boot infrastructure once in `TestMain`, never per test, never skip because Docker is missing, and never disable the race detector.
- Do not add `t.Parallel()`. The provider mock's state is global and the shared session is one transcript.
- Do not add a subdirectory. It would be a new package with its own `TestMain` and a second image build.
- A test that restarts or crashes the base controller (`Restart`, `CrashAndRestart`) stops every session's worker. Keep such tests self-contained and leave the controller ready.
- A test that writes into `/tmp` itself changes the shared workspace for every later test. Prefer a fresh workspace, and restore what you change, as `queueJobExits` does for the `job.exited` handler.
- Tests must not depend on file order. The suite runs in file name order today, and several assertions on the shared session only hold in that order, so do not add more.
- Never put a real credential in a test. The token and the provider key are the fake constants from `testinfra`.
- Run the suite with `make test-api`. `make test-coverage` also runs it, with the coverage image. Run one Make target at a time.
