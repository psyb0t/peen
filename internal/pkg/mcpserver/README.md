# mcpserver

Package `mcpserver` builds the MCP server that Peen serves at `/mcp/v1` when `PEEN_MCP_SERVER=true`. It registers ten tools, four resources, and argument completion on a `*mcp.Server` from `github.com/modelcontextprotocol/go-sdk`, and maps each call onto controller services it receives as interfaces. It is not the MCP client that connects a session's agent to outside MCP servers (that is `internal/pkg/mcptools`), and it owns no HTTP concerns: authentication, the `Host` and `Origin` policy, body limits, and request cancellation belong to the mounting server. The user documentation is [docs/mcp-server.md](../../../docs/mcp-server.md).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/mcpserver`.

The only importer is `internal/pkg/services/control-api/mcpserver.go`. It returns no server when `Config.MCPServer` is off. Otherwise it calls `New` with a `control.Conversation` as `Runner`, `core.Sessions` (the `control.Registry`) as `Sessions` and `Files`, `core.Runtime` as `Reader`, and `core.Turns` as `Turns`. `internal/pkg/http/server/mcpserver.go` mounts the returned server behind bearer authentication and the `emseepee` route.

Inside Peen the package depends on `internal/pkg/control` (the request and result types, `WorkspaceFileService`), `internal/pkg/http/api` (generated REST types used as tool results), `internal/pkg/session` (page limits, `FeedItem`, `AgentSpaceConflictError`, `IsSessionBusy`), and `internal/pkg/agent` (event type names, `ValidateOutputSchema`, `ErrTurnTimeout`, `MaxTurnTimeoutSeconds`).

## How it works

`New` validates `Dependencies`, fills the two defaults (65536 schema bytes, 50 resource messages), and builds the server with a fixed capability set: tools, resources, and completions. It advertises no logging, prompts, subscriptions, or list-change notifications, because nothing changes after startup. `privateUncached` marks every list and read result `private` with a zero TTL.

Every tool handler follows the same order:

1. Validate the input in Go. The SDK only checks the JSON shape.
2. Resolve the session with `tools.sessionID`, which requires a 36-character non-nil UUID and then calls `Sessions.ValidateWorkspaceSession`. That call refuses the system session and a workspace that current policy no longer allows. No dependency is touched before this check passes.
3. Call the dependency.
4. On failure return `toolFailure(err)`: a result with `IsError` set and one of the fixed strings in `constants.go`. The handler's own error return is always nil, so the SDK never serializes an internal error.

`sendMessage` takes exactly one of `sessionId` or `workspace`, checks the model against `Reader.ListModels`, the reasoning effort against the six `elelem` values, the timeout against 1 to `agent.MaxTurnTimeoutSeconds`, and the output schema with `agent.ValidateOutputSchema`. It then blocks in `Runner.Run` until the turn ends. Workspace policy for the `workspace` selector is enforced inside `control.Conversation`, not here. When the caller sent a progress token, `progressReporter` turns the turn's feed events into progress notifications: at most one per 500 ms, the newest skipped one flushed when the turn ends, each naming only the event type and the tool name, cut to 200 bytes. A failed notification is logged at debug and never fails the turn.

`listSessions` and the `peen://sessions` resource page the registry and then drop every row that `ValidateWorkspaceSession` refuses with permission denied or not found. The page keeps the raw `limit`, `offset`, and `hasMore`, so a caller pages by raw offset and may receive a short or empty page.

Resources are one fixed URI and three templates:

| URI | Returns |
| --- | --- |
| `peen://sessions` | The first 200 visible sessions, each with its `uri`. |
| `peen://session/{sessionId}` | One session as JSON. |
| `peen://session/{sessionId}/messages` | The latest `MaxResourceMessages` messages, oldest first. |
| `peen://session/{sessionId}/files/{+path}` | A directory listing as JSON, a UTF-8 file without NUL as `text/plain`, any other file as an `application/octet-stream` blob. |

`resourceSession` cuts the session ID out of the URI, unescapes it once, and runs it through the same `sessionID` check as the tools. `resourcePath` unescapes the file path exactly once and refuses a path that is not a clean relative path, and one that a second unescape would turn into an unclean path, so `%2e%2e` and `%252e%252e` both stop before the file service. `resourceFailure` logs the cause at debug and returns a JSON-RPC error with a fixed message.

Completion answers only `ref/resource` references to the three templates. `sessionId` completes from visible session IDs by lower-case prefix, scanning at most 1000 sessions and returning at most 20 values. `path` lists the parent directory of the typed value in an already permitted session. A refused, malformed, or unknown session or path completes to an empty list, so completion cannot be used to tell those cases apart.

The package holds no state besides the immutable `Dependencies`. The only lock is `progressReporter.mu`, which guards one call's counter and pending notification.

## Main types and functions

| Name | What it is |
| --- | --- |
| `New(Dependencies) (*mcp.Server, error)` | Builds the server. Fails with `commerr.ErrValidationFailed` when a dependency is nil or a limit is out of range. |
| `Dependencies` | The five services plus `MaxOutputSchemaBytes` and `MaxResourceMessages` (0 to 200, zero means 50). |
| `Runner` | Runs one turn. `*control.Conversation` implements it. |
| `Sessions` | `ListSessions` and `ValidateWorkspaceSession`. |
| `Reader` | `Session`, `ListMessages`, `ListModels`. |
| `Turns` | `CancelSessionTurn`. |
| `tools` | The unexported receiver that carries `Dependencies` for every handler. |
| `tools.sessionID` | The single gate every session-addressed tool, resource, and path completion passes. |
| `tools.visibleSessions` | Filters a listed page by current policy. |
| `tools.latestMessages` | Reads the newest messages in descending order and reverses them. |
| `toolFailure`, `failureMessage` | Map an error to a fixed tool error text. An `AgentSpaceConflictError` is the one error whose own text is returned. |
| `resourceFailure`, `completionFailure` | The same mapping for resource reads and completion. |
| `resourcePath`, `cleanRelativePath` | The path checks for file resources and path completion. |
| `linkedResult`, `sessionLinks` | Add `peen://` resource links to tool results after the JSON text. |
| `progressReporter` | Throttled progress notifications for `sendMessage`. |

The tool names are `sendMessage`, `cancelTurn`, `listSessions`, `getSession`, `readMessages`, `listModels`, `listWorkspaceFiles`, `readWorkspaceFile`, `writeWorkspaceFile`, and `deleteWorkspaceFile`.

## Files

| File | What is in it |
| --- | --- |
| `server.go` | `New`, defaults, capabilities, cache policy, tool registration and descriptions. |
| `types.go` | The dependency interfaces, `Dependencies`, and every tool input and result type with its JSON Schema description. |
| `constants.go` | Tool and resource names, URI templates, limits, the server instructions, and the fixed failure texts. |
| `validation.go` | `sessionID`, `pageLimit`, and the `sendMessage` request mapping. |
| `messages.go` | `sendMessage` and `cancelTurn`. |
| `reads.go` | `listSessions`, `getSession`, `readMessages`, `listModels`. |
| `files.go` | The four workspace file tools. |
| `resources.go` | Resource registration and readers, URI and path parsing, resource links, `resourceFailure`. |
| `completion.go` | Template argument completion. |
| `progress.go` | `progressReporter` and the event to message mapping. |
| `errors.go` | `toolFailure` and the error to message mapping. |
| `helpers_test.go`, `files_test.go` (first half) | `testBoundary`, a fake for all five dependencies that counts accesses, and in-memory client helpers. |
| `server_test.go`, `security_test.go`, `messages_test.go`, `reads_test.go`, `results_test.go`, `files_test.go`, `resources_test.go`, `completion_test.go`, `progress_test.go` | Behavior tests through a real SDK client over in-memory transports, plus unit tests of `progressReporter`. |

## Rules for changing it

- Read `.agents/rule-details/security.md`, `.agents/rule-details/model-facing-text.md`, and `.agents/rule-details/naming.md` first. MCP tool calls are untrusted input.
- Every handler that takes a session goes through `tools.sessionID` before it touches a dependency. `security_test.go` asserts zero dependency accesses for a refused session, for tools and for resources. Keep that property for any new tool or resource.
- Never return an error's text to the client. Tool handlers return `toolFailure`, resource handlers return `resourceFailure`, completion returns `completionFailure`. The SDK sends a handler error verbatim. The only exception is `AgentSpaceConflictError`, whose text is written for clients.
- Never take a session selector from message text, and never add an input that chooses an image, mount, network, or capability. `agentSpace` names an operator-configured space and is checked by the controller.
- Reach sessions only through `control.Registry` paths that refuse the system session and recheck workspace policy. Do not add a dependency that bypasses them.
- Decode a resource path once and keep both checks in `resourcePath`. `TestFileResourceRefusesEscapingPaths` lists the cases.
- Progress notifications carry the event type and tool name only. Do not add arguments, results, or transcript text.
- Tool descriptions, field descriptions, resource descriptions, and `serverInstructions` are model-facing text. `serverInstructions` stays one line and names no path, host, or token. `TestToolCatalogue` requires a description on every tool and every input property.
- Tool, resource, and JSON names are camelCase.
- A new tool, resource, or changed result updates `docs/mcp-server.md` and the CHANGELOG in the same change.
- Tests run with `make test-unit`. The mounted route is covered by `internal/pkg/http/server/mcpserver_test.go` and by `make test-api`.
