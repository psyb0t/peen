# mcptools

Package `mcptools` connects one session's worker to the MCP servers the operator configures. It reads `.agents/mcp.json`, validates every entry, starts the servers through `github.com/psyb0t/elelem/mcp`, and gives the agent runtime their tools, instructions, resources, prompts, and status. It is not the MCP server Peen itself exposes at `/mcp/v1` (that is `internal/pkg/mcpserver`), it does not implement the MCP protocol (elelem does), and it does not register tools with the model or render results (the `agent` package does). The user documentation is [docs/mcp.md](../../../docs/mcp.md).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/mcptools`.

Importers:

- `internal/pkg/worker/run/mcp.go` builds the `Manager` for a worker in `startMCP`: it calls `Load`, builds the base environment with `Config.CommandEnvironment`, passes `os.LookupEnv` and a `Reload` closure that calls `Load` again, and starts the servers in a background goroutine. `stopMCP` closes the manager when the worker exits. With `PEEN_MCP` off it returns a nil manager.
- `internal/pkg/agent` holds the manager in `Runtime.mcp`. `runtime.go` calls `SetElicitor` once and `Refresh` at the start of every turn. `mcp.go` wraps `Tools()` and emits `Status()` as the `mcp.status` event. `mcpinstructions.go`, `mcpresources.go`, `mcpprompts.go`, and `mcppromptmessage.go` use `Instructions`, `ResourceServers`, `PromptServers`, `ListResources`, `ListResourceTemplates`, `ReadResource`, `ListPrompts`, and `GetPrompt`.
- `internal/pkg/http/server/framecontract_test.go` uses the `Status` type in a test.

Inside Peen the package depends only on `internal/pkg/runtimecontext` for the logger.

## How it works

### Loading configuration

`Load` reads `<ConfigDirectory>/.agents/mcp.json` and, when `WorkspaceEnabled` is set (`PEEN_WORKSPACE_MCP`), `<Workspace>/.agents/mcp.json`. A missing file is not an error. A file is refused as a whole when it is over 1 MiB, is not JSON, has an unknown top-level key, or has trailing data. Entries are parsed in sorted name order, each strictly (unknown keys refused), and a bad entry does not stop the others. Every refusal comes back as a `Status` with state `failed`, not as a Go error.

Entry rules, all in `config.go`:

- The name is camelCase (`^[a-z][a-zA-Z0-9]*$`) and at most `mcp.MaxServerNameLength` characters.
- The transport is the declared `type`, or `http` when a `url` is present, or `stdio`. Only `stdio` and `http` are accepted.
- A stdio entry needs a `command` and may not carry `url`, `headers`, or `bearerTokenEnv`. Its working directory is the workspace, or `cwd` joined to the workspace when `cwd` is relative.
- An http entry needs an `http://` or `https://` URL, may not carry stdio fields, and may not set an `Authorization` header.
- `envFrom` and `bearerTokenEnv` are allowed only in the config directory's file and only for variables listed in `SecretEnv` (`PEEN_MCP_ENV`). The agent can write the workspace's file, so a workspace entry that could name a variable could send any secret to itself.
- A workspace entry never replaces a config directory entry of the same name. It is reported as failed.
- At most 32 servers are kept. Config directory entries come first, so workspace entries are the ones cut.

### Starting and running servers

`New` starts nothing. `Start` connects every configured server in parallel, exactly once (`startOnce`), and closes the `started` channel when all attempts finish. The context bounds each start, which also has its own `StartTimeout` (default 30 s). A connection lives until `Close`, because elelem runs it under a context detached from the caller's. After a server connects, `listPrompts` records up to 50 of its prompts for the status when the server advertises prompts and its entry leaves them on.

`target` builds the elelem server description. For http it passes the URL, headers, and the bearer token read through `LookupEnv`. For stdio it passes `BaseEnvironment`, then the entry's `env`, then each `envFrom` value read through `LookupEnv`. A missing or empty secret variable fails that server with an error that names the variable and never its value. Elicitation is always advertised: `elicitHandler` forwards a question to the `Elicitor` set by `SetElicitor`, or declines it when none is set.

`Tools`, `Instructions`, `ResourceServers`, and `PromptServers` return nothing before any `Start` was requested, and wait for a `Start` in progress. They skip a server that never connected or whose connection has ended. `Status` and the resource and prompt calls start the servers themselves if nothing has.

### Refresh at the start of a turn

`Refresh` calls `Start`, then `Reload` (outside the lock), then takes the write lock:

- When the reloaded server list differs from the current one (`reflect.DeepEqual`), it closes every server and connects the new list.
- Otherwise it replaces the refused-entry list and walks the servers in order. A server that never started is left alone, so a server that cannot start does not cost every turn its timeout. A server that ran and stopped is closed and connected again. A running server lists its tools and its prompts again.

### Locking and lifecycle

- `mutex` (RWMutex) guards `servers`, `closed`, and the mutable `options.Servers` and `options.Failures`. `Start` and `Refresh` hold the write lock while servers connect, so `Configured`, `Tools`, `Status`, and `Close` wait for them.
- `elicitorMutex` is separate on purpose: a server asks a question while a tool call runs, and that must not wait behind a `Refresh`.
- `requested` (atomic) records that a start was asked for, so readers called before any `Start` return at once instead of blocking on `started`.
- `Close` marks the manager closed, then closes every connection in parallel. It is idempotent. A `Start` after `Close` connects nothing.
- Every method accepts a nil `*Manager`, which is how MCP being off is represented.

## Main types and functions

| Name | What it is |
| --- | --- |
| `Load(LoadOptions) ([]Server, []Status)` | Reads and validates both `mcp.json` layers. |
| `LoadOptions` | Config directory, workspace, the workspace switch, and the allowed secret variable names. |
| `Server` | One validated entry: transport, command or URL, environment, secret references, tool allowlist, and the three feature switches. |
| `New(Options) *Manager` | Builds a manager. Fills the default start timeout and a `LookupEnv` that finds nothing. |
| `Options` | Servers, refused entries, base environment, `LookupEnv`, `StartTimeout`, `HTTPTransport`, `Reload`, `MaxInstructionsBytes`. |
| `Manager.Start`, `Refresh`, `Close` | The lifecycle described above. |
| `Manager.Configured` | Whether any server or refused entry exists. |
| `Manager.Tools` | The elelem tools of every live server, in configuration order. Names look like `mcp__<server>__<tool>`. |
| `Manager.Status` | One `Status` per server, then one per refused entry. |
| `Manager.Instructions` | Each live server's instructions, already cut to `MaxInstructionsBytes` by elelem. Empty when the limit is zero. |
| `Manager.ResourceServers`, `PromptServers` | Names of live servers that advertise the feature and whose entry leaves it on. |
| `Manager.ListResources`, `ListResourceTemplates`, `ReadResource`, `ListPrompts`, `GetPrompt` | Per-server calls. `ErrServerUnavailable` for an unknown or stopped server, `mcp.ErrNotSupported` when the feature is off or not offered. |
| `Manager.SetElicitor`, `Elicitor` | Routes server questions to the agent runtime. |
| `Status`, `ServerInfo`, `PromptInfo`, `PromptArgumentInfo` | The JSON shape of the `mcp.status` event. Server-written text is cut to fixed byte limits. |
| `ErrInvalidConfig`, `ErrServerUnavailable` | The two sentinel errors. |
| `Feature`, `Transport`, `Source`, `State` | String aliases with their constants. |
| `serverState` | Unexported: one server's config, connection, start failure, and listed prompts. |
| `errorMessage` | Unexported: strips ctxerrors source locations from an error before it enters a `Status`. |

## Files

| File | What is in it |
| --- | --- |
| `constants.go` | Package comment, file name, limits, and the `Feature`, `Transport`, `Source`, and `State` constants. |
| `errors.go` | `ErrInvalidConfig` and `ErrServerUnavailable`. |
| `config.go` | `Server`, `LoadOptions`, `Load`, and all entry validation. |
| `manager.go` | `Options`, `Manager`, `New`, `Start`, `Close`, `Tools`, `Status`, `connect`, `target`, `secret`. |
| `refresh.go` | `Refresh`, `replaceServers`, `refreshServers`. |
| `features.go` | Elicitation routing, instructions, resources, prompts, and `featureConnection`. |
| `status.go` | `Status` and its parts, `failedStatus`, `readyStatus`, `errorMessage`, `cutText`. |
| `config_test.go` | `Load` tests against temporary config and workspace directories. |
| `manager_test.go`, `refresh_test.go`, `features_test.go` | Manager tests against stdio MCP servers written in bash and `jq`, so they need both on the test image. |

## Rules for changing it

- Read `.agents/rule-details/security.md` first. A stdio server is a child of the worker and runs with the agent's access.
- A secret reaches a server only through `envFrom` or `bearerTokenEnv`, only from the config directory's file, and only for a variable in `PEEN_MCP_ENV`. Do not let a workspace entry name a variable, and do not accept an inline `Authorization` header. `TestLoadWorkspaceLayer` and `TestLoadRefusesBadEntries` hold these rules.
- Never put a secret value in an error, a log record, or a `Status`. `secret` names the variable only, and `TestManagerStartsServersAndReportsStatus` checks that no status carries the value.
- `BaseEnvironment` is the agent command environment, which already has Peen's secrets removed. Do not replace it with `os.Environ()` in production code.
- A workspace entry never overrides a config directory entry.
- Start a stdio server from `Command` and `Args` as an argument list. Do not build a shell string.
- A bad file or entry is a failed `Status`, never an error that stops the worker or the turn.
- `Status` is part of the `mcp.status` event payload. Changing a JSON key changes the WebSocket contract and its docs. Keys are camelCase.
- Server-written text is untrusted: keep the byte caps in `status.go` and the instruction limit.
- Readers must not block before a start was requested, and a question must never wait on `mutex`. Keep `requested` and `elicitorMutex`.
- A change to `mcp.json` fields updates `docs/mcp.md` and the CHANGELOG in the same change.
- Tests run with `make test-unit`.
