# config

Package `config` reads Peen's deployment settings from `PEEN_` environment variables once, validates them, and answers the questions the rest of the controller and the workers ask about them: which agent spaces exist, whether a Docker daemon is in reach, which variables a worker may receive, and which variables a command the agent runs must not see. It does not reload, it does not read the harness files in the configuration directory, and it does not own the audit log settings (`PEEN_LOG_DIRECTORY`, `PEEN_LOG_RETENTION`), which `internal/pkg/auditlog` parses. The user-facing description of every variable is in `docs/configuration.md`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/config`.

Callers:

- `cmd/commands.go` and `internal/pkg/oneshot` call `Parse` for the `peen` commands.
- `internal/pkg/services/control-core` uses the parsed `Config` to build agent spaces, the Docker launcher (`DockerAuthority`, `WorkerEnvironment`), the workspace policy (`WorkspaceRoots`, `WorkerSocketRoot`), the Telegram policy, and the learned directory checks (`PathsOverlap`).
- `internal/pkg/services/control-api` reads `MCPServerPolicy` and `WebSocketReadLimit`.
- `internal/pkg/worker/run` calls `ParseWorker` in every worker process, then `CommandEnvironment` for the agent's commands and MCP servers.
- `internal/pkg/worker/controlspace` calls `ControlWorkerEnvironment` to build a control worker's environment.
- `internal/pkg/agent` turns a `Config` into runtime options and calls `ResolveContextBudget`. It also reads the exported bounds such as `MinCompactionTargetPercent`.
- `internal/pkg/hooks` calls `OperatorBinDirectory`.
- `internal/pkg/control` carries the `Config` and its upstreams in `control.Core` and reads `DefaultMaxFileAPIBytes`. `internal/pkg/http/server` takes an `MCPServerPolicy`, and `internal/pkg/telegrambot` takes a `TelegramPolicy`.
- `pkg/peen` calls `ValidateStateDirectories` and reads the defaults for the embedding API.
- `tests/real` calls `Parse` for the live provider suite, and `tests/executionforms` calls `HasDockerAuthority`.

Inside Peen it depends on `internal/pkg/harness` (core agent and skill names, reserved agent names) and `internal/pkg/worker` (agent space types and validation). Parsing is done by `github.com/psyb0t/gonfiguration`, and `MCPServerPolicy` checks itself against the MCP route in `github.com/psyb0t/aichteeteapee`.

## How it works

### Parsing

`Parse` and `ParseWorker` both call `parse`, which runs `gonfiguration.Parse` over the `env` and `default` tags on `Config`, refuses a zero `PEEN_OUTPUT_SCHEMA_ATTEMPTS`, `PEEN_MAX_OUTPUT_SCHEMA_BYTES`, or `PEEN_MAX_FILE_API_BYTES`, records the process working directory in `WorkingDirectory`, and runs a validator. `Parse` runs `Validate`, the controller's contract. `ParseWorker` runs `ValidateWorker` and then clears `StateDirectory`, so nothing in a worker can read a controller path out of its configuration.

`Validate` runs, in order: the Telegram policy, the shared `validate(true)` chain, the file API limit, the `PEEN_OPENAI_WORKSPACE` absolute path check, the MCP server policy, and the agent spaces. The shared chain is retired settings, directories, Docker host identity, runtime limits, turn settings, crash recovery, core agent and skill selection, the metrics listener, upstreams, child agent limits, message limits, and MCP client settings. `ValidateWorker` runs only the shared chain with the state directory rules off.

In most numeric bounds zero means "not set, take the package default", so a caller that builds a `Config` literal does not restate every bound. Only a negative value or a pair that cannot hold together is an error. A deployment parsed from the environment never sees those zeros because the `default` tags fill them.

A retired variable (`PEEN_COMPACTION_TIMEOUT`, `PEEN_TOOL_COMMAND_TIMEOUT`, `PEEN_TOOL_MAX_COMMAND_TIMEOUT`, `PEEN_HOOK_COMMAND_TIMEOUT`) is still bound to a field so that `validateRetiredSettings` can refuse it by name and say what replaced it.

### Directories

`validateDirectories` requires an absolute `PEEN_CONFIG_DIR` and, for a controller, an absolute `PEEN_STATE_DIR`. `validateStateSeparation` refuses equal or nested config and state directories twice: once on the cleaned literal paths and once after `canonicalDirectory` resolves symlinks. `canonicalDirectory` resolves the deepest existing ancestor and rejoins the missing components, so a first run with no directories yet still works, and any resolution failure other than "does not exist" refuses.

`validateLearnedDirectory` requires an absolute learned directory that is not the config directory and does not contain it, and for a controller one that does not overlap the state directory or the worker socket root. This comparison uses cleaned literal paths only. The overlap with the audit log directory is checked in `internal/pkg/services/control-core`, because this package does not parse `PEEN_LOG_DIRECTORY`.

`WorkspaceRoots` returns one entry: `PEEN_WORKSPACE_ROOT`, or the working directory, resolved through symlinks. It is not part of `Validate`, so a missing root fails when control-core builds the workspace policy.

### Docker authority and agent spaces

`DockerAuthority` probes every candidate daemon each time it is called. The local candidates are `PEEN_DOCKER_SOCKET`, a `unix://` `DOCKER_HOST`, and `/var/run/docker.sock`, in that order, and a socket counts when `GET /_ping` returns 200 within two seconds. If none answers, a `tcp://` `DOCKER_HOST` counts when it accepts a TCP connection. Nothing is cached. `WithDockerEnvironment` replaces the process `DOCKER_HOST` and the platform default socket for tests.

`AgentSpaces` builds the `worker.AgentSpaceSet`. It decodes `PEEN_DOCKER_PROFILES` strictly (unknown keys and trailing data are refused), refuses a profile `env` key that is an upstream `apiKeyEnv` or a `PEEN_MCP_ENV` name, prepends the built-in `default` profile unless the operator defined one, converts each profile with safe defaults (`docker: none`, `network: bridge`), and validates it through `worker.AgentSpace.Validate`. The `control` space is added only when no daemon is in reach. `defaultAgentSpace` resolves `PEEN_DEFAULT_AGENT_SPACE`: empty means `docker:default` with a daemon and `control` without, and `control` beside a daemon returns `ErrControlSpaceRefused`.

### Three environments

- `WorkerEnvironment` is what a Docker worker receives. It copies only the keys `workerRuntimeEnvironmentKey` allows from the controller's process environment, adds each upstream's `apiKeyEnv` variable (refusing a reserved or allowlisted name and an empty value), adds the `PEEN_MCP_ENV` variables that are set when `PEEN_MCP` is on, passes `LOG_LEVEL` and `LOG_ADD_SOURCE`, and forces `LOG_FORMAT=json`.
- `ControlWorkerEnvironment` is what a control worker inherits. It drops every key `workerEnvironmentReserved` names, every `PEEN_` key outside the allowlist unless it is a named provider credential, and `LOG_FORMAT`, then appends `LOG_FORMAT=json`. Variables outside `PEEN_` stay.
- `CommandEnvironment` is what a command the agent runs receives. It removes `PEEN_API_TOKEN`, `PEEN_TELEGRAM_TOKEN`, every `apiKeyEnv` variable, and every `PEEN_MCP_ENV` variable, and prepends `PEEN_CONFIG_DIR/.agents/bin` to `PATH` when that directory exists. It returns an error instead of an environment when `PEEN_UPSTREAMS` cannot be decoded.

### Context budget

`ResolveContextBudget(window, maxOutput)` fills a zero `MaxContextTokens` and `OutputReserveTokens` from the model limits the caller passes, with `FallbackContextTokens` and `FallbackOutputTokens` when a model publishes none, and caps an automatic reserve at a quarter of the context. It refuses a budget where the summary room plus the reserve reach the context. `internal/pkg/agent.ResolveContextBudget` chooses the window and output limit to pass in.

## Main types and functions

- `Config`: every setting, one field per variable. `dockerEnv` is the unexported test seam for the daemon lookup.
- `Parse`, `ParseWorker`, `Config.Validate`, `Config.ValidateWorker`: loading and validation as described above.
- `Upstream`, `UpstreamType`, `Config.Upstreams`, `Upstream.APIKey`, `Upstream.AcceptsImageInput`: the named providers in `PEEN_UPSTREAMS`. `APIKey` is the one place a provider key is read, from the variable `apiKeyEnv` names.
- `DockerProfile`, `DockerMount`, `Config.AgentSpaces`: the `PEEN_DOCKER_PROFILES` shape and the resulting agent space set.
- `DockerAuthority`, `Config.DockerAuthority`, `Config.DockerSocketPath`, `Config.HasDockerAuthority`, `Config.WithDockerEnvironment`, `DefaultDockerSocketPath`: the daemon lookup.
- `Config.WorkerSocketRoot`: `PEEN_WORKER_SOCKET_DIR`, or `workers` under the state directory.
- `Config.WorkerEnvironment`, `ControlWorkerEnvironment`, `Config.CommandEnvironment`, `Config.OperatorBinDirectory`: the three environments and the operator command directory.
- `workerRuntimeEnvironmentKey`: the allowlist of settings a worker reads. `workerEnvironmentReserved`: the controller-only keys, plus every `PEEN_WORKER_` key and `DOCKER_HOST`. `secretSettingKeys`: the `PEEN_` settings whose value is a secret.
- `Config.LearnedDir`, `WorkerLearnedDirectory`, `LoadedLearnedDirectory`, `LearnedDirectoryWritable`: the global learned directory and when workers mount or write it.
- `Config.RootAgent`, `DisabledCoreSkillNames`, `DisabledCoreAgentNames`, `CoreInstructionsDisabled`, `BaseSystemPromptDisabled`: the core agent selection, with `PEEN_BLANK_AGENT` folded in.
- `Config.ResolveContextBudget`, `ContextTokens`, `OutputReserveTokens`, `CompactionSummaryTokens`: the budget arithmetic.
- `Config.WebSocketReadLimit`: the largest client frame, from the message, system prompt, schema, and image bounds.
- `Config.MCPEnvNames`: `PEEN_MCP_ENV` as a list without duplicates.
- `MCPServerPolicy`, `Config.MCPServerPolicy`: the normalized allowed hosts and origins for `/mcp/v1`. `checkRoute` builds a throwaway MCP route so that startup accepts only values the route accepts.
- `TelegramPolicy`, `Config.TelegramPolicy`: the allowed chat and user IDs. With `PEEN_TELEGRAM` off it returns an empty policy and no error.
- `Config.ExecutionRetention`, `Config.RetentionInterval`, `Config.VacuumOnStart`: the retention settings `PEEN_EXECUTION_RETENTION` (default `720h`, `0` keeps everything, negative refused), `PEEN_RETENTION_INTERVAL` (default `1h`, must be positive), and `PEEN_VACUUM_ON_START`. `Validate` checks them and `ValidateWorker` does not. They are controller-only and listed in `workerEnvironmentReserved`.
- `Config.WorkspaceRoots`, `Config.MetricsObservationRetention`, `Config.ResumesAfterCrash`, `PathsOverlap`, `ValidateStateDirectories`: small helpers other packages call.
- `ErrInvalidConfig`, `ErrInvalidUpstream`, `ErrControlSpaceRefused`: the sentinel errors every refusal wraps.

## Files

| File | What is in it |
| --- | --- |
| `config.go` | `Config`, `Upstream`, `Parse`, `ParseWorker`, the validation chain, directory separation, the context budget, retired settings, and workspace roots. |
| `agentspaces.go` | `DockerProfile`, `DockerMount`, `AgentSpaces`, the default agent space rule, and profile decoding. |
| `dockerauthority.go` | `DockerAuthority`, the socket and TCP probes, `WithDockerEnvironment`, and `WorkerSocketRoot`. |
| `workerenvironment.go` | `WorkerEnvironment`, `ControlWorkerEnvironment`, the worker allowlist, and the reserved keys. |
| `commandenvironment.go` | `CommandEnvironment`, `secretSettingKeys`, and the `PATH` prepend. |
| `operatorbin.go` | `OperatorBinDirectory`. |
| `mcp.go` | `MCPEnvNames`, MCP client validation, and the worker MCP variables. |
| `mcpserver.go` | `MCPServerPolicy` and host and origin normalization. |
| `telegram.go` | `TelegramPolicy`, ID parsing, and the token shape check. |
| `fileapilimits.go`, `turnsettings.go` | The file API bound and the turn timeout and output schema bounds. |
| `errors.go` | The three sentinel errors. |
| `config_test.go`, `limits_test.go`, `turnsettings_test.go`, `fileapilimits_test.go`, `agentselection_test.go`, `workspaceroots_test.go`, `openai_test.go`, `telegram_test.go`, `mcp_test.go`, `mcpserver_test.go` | Parsing, bounds, core agent selection, workspace roots, and the entry point policies. `config_test.go` holds `testConfig`, the shared valid configuration. |
| `agentspaces_test.go`, `dockerauthority_test.go`, `profileenvironment_test.go`, `statedirectory_test.go`, `learneddirectory_test.go`, `workerenvironment_test.go`, `commandenvironment_test.go`, `operatorbin_test.go` | The security rules: the Docker socket rule, profile grants, directory separation, and the three environments. `statedirectory_test.go` and `learneddirectory_test.go` are in package `config_test`. |
| `envtemplate/` | A separate package that renders `.env.example`. See its README. |

## Rules for changing it

- Read `.agents/rule-details/config.md` and `.agents/rule-details/security.md` first. `go.md`, `go-tests.md`, and `constants.md` apply to the code itself.
- A new setting gets an `env` tag and a safe `default` on `Config`, validation in the chain, a decision about workers, an entry in `envtemplate/env.tmpl`, a row in `docs/configuration.md`, and a CHANGELOG line, all in one change. Run `make generate` to rewrite `.env.example`.
- Every `PEEN_` key belongs in exactly one of `workerRuntimeEnvironmentKey` (a worker reads it) or `workerEnvironmentReserved` (controller-only). A key in neither is silently dropped from both worker kinds, so a worker runs with the default. `TestEverySettingIsForwardedToWorkersOrReserved` walks every `env` tag on `Config` and fails on a key in neither list or in both. Settings whose field name starts with `Retired` are skipped.
- A setting whose value is a secret goes into `secretSettingKeys`, and no error message echoes a value. The tests assert that refusals do not contain the offending value.
- Do not read `os.Getenv` for configuration. The existing exceptions are deliberate: `Upstream.APIKey` and the credential lookups read the variable an operator named, `dockerHost` reads `DOCKER_HOST`, and the log settings belong to the logging library.
- Keep the Docker socket rule whole: every candidate is probed, and `control` is neither the default nor offered when any daemon answers. `agentspaces_test.go` and `dockerauthority_test.go` hold it.
- Keep both passes of `validateStateSeparation`. The literal pass catches nesting between directories that do not exist yet, and the canonical pass catches symlinks.
- `Config` methods take a value receiver and `Validate` has no side effects other than the daemon probes. A test that calls `Validate` or `AgentSpaces` should build its configuration with `testConfig` or `WithDockerEnvironment` so it does not depend on the machine's Docker daemon.
- Removing or renaming a variable is a breaking change. Follow the retired settings pattern so startup names the replacement.
- Test with `make test-unit`. `make lint` must be clean.
