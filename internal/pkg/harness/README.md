# harness

Package `harness` finds the files that shape an agent and turns them into one immutable `Snapshot`: `AGENTS.md` instructions, rules, skills, named agents, event handlers, and hooks. It reads Peen's embedded baseline, the configuration directory, the global learned directory, every ancestor of the workspace, nested `AGENTS.md` files below the workspace, and any in-memory layers an embedder supplies. It also renders the system prompt blocks those files contribute, expands `:skill` references, matches scoped rules against file paths, lists and deletes learned files, and saves and restores a snapshot as a checkpoint. It does not run hooks (that is `internal/pkg/hooks`), call a model, register tools, or decide when a turn resolves the harness (that is `internal/pkg/agent`).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/harness`.

Importers, found with grep at this revision:

| Importer | What it uses |
| --- | --- |
| `internal/pkg/agent` | `NewResolver` and its options, `Resolve`, `ResolveDirectory`, `CheckRootAgent`, the `Snapshot` accessors, `PromptBlocks`, `MatchingRules`, `ExpandSkills`, `SkillReferences`, `NewUnknownSkillError`, `Checkpoint`, `RestoreCheckpoint`, `DefaultLimits`, and the hook event names. |
| `internal/pkg/hooks` | `Snapshot.Hooks`, `Snapshot.ConfigRoot`, and the `Hook`, `HookAction`, `HookMatch`, `HookInputMatch`, `HookEvent`, and failure mode types. |
| `internal/pkg/config` | `ParseDisabledCoreSkills`, `ParseDisabledCoreAgents`, `CoreSkillNames`, `CoreAgentNames`, `ValidateCoreAgentReference`, `IsReservedAgentName`, `CorePrefix`, `DisableAllCore`, `NoRootAgent`. |
| `internal/pkg/control` | `ListLearnedFiles`, `ReadLearnedFile`, `DeleteLearnedFile`, their types, and `SystemAgentName`. |
| `internal/pkg/http/server`, `internal/pkg/worker/protocol` | The error sentinels, `UnknownSkillError`, `Warning`, and the learned file reference types. |
| `internal/pkg/worker/run` | `NewResolver` with `WithSystemAgent` for the system session. |
| `internal/pkg/worker/supervisor`, `internal/pkg/telegrambot` | `SystemAgentName`. |
| `internal/pkg/services/control-core` | `Limits` and `ErrSkillNotFound`. |
| `pkg/peen` | The resolver options and the snapshot value types, which it converts to the public embedding types. |

Inside Peen it depends on `internal/pkg/workspacefs` (the reader interface for virtual workspaces and in-memory layers), `internal/pkg/pathglob` (glob validation and matching for rule scopes and hook path matchers), `internal/pkg/events` (event type and delivery validation), and `internal/pkg/publicerror` (warning text without source locations). YAML is parsed with `go.yaml.in/yaml/v3`.

## How it works

### Resolving a workspace

`Resolver.Resolve(workspace)` builds one `resolutionState`, fills it in a fixed order, and freezes it into a `Snapshot`:

1. The embedded baseline: `builtin/AGENTS.md` at priority -1, then each core skill and core agent not named in the disable lists. Core entries are stored under `core:<name>`.
2. The configuration directory as a layer at priority 0, then the global learned directory from `WithLearnedDirectory` when it is set, exists, and is not the configuration directory's own `.agents/learned`.
3. Every ancestor of the workspace from the filesystem root down to the workspace, each with its index in the layer list as its priority. The configuration directory is not read a second time when it is one of the ancestors.
4. Every `AGENTS.md` below the workspace, parents before children, each scoped to its directory. Hidden directories, `node_modules`, `vendor`, symlinked directories, and the configuration directory are skipped. The walk stops after 10000 directories with a warning.
5. Each in-memory layer from `WithMemoryLayers`, read from its virtual root `.`.

One layer is read by `discoverLayer` in this order: `AGENTS.md`; `.claude/rules/` then `.agents/rules/`; `.claude/skills/`; then inside `.agents/`: `skills/`, `learned/rules/` and `learned/skills/`, `agents/*.md`, `events/*.md`, and `hooks.yaml`.

`ResolveDirectory(directory)` is the variant the runtime uses for the current directory. It reads the baseline, the configuration layer, the directory and its ancestors, and the in-memory layers. It does not walk for nested `AGENTS.md` files below the directory.

With `WithWorkspaceFilesystem(reader, true)` the workspace is read through a `workspacefs.Reader` rooted at `.` (`resolveVirtual`), while the configuration directory and the global learned directory are still read from the host. With `WithSystemAgent` both entry points return a snapshot that holds the system agent rendered from `builtin/agents/system.md` and nothing else: no embedded baseline and no file from any layer.

### Layering

- Instructions and rules are additive and keep discovery order. A rule's name is its path below `rules/` without `.md`. Learned rules are named `learned/<name>`. Rule directories may nest up to 8 levels.
- A rule with `paths`, `globs`, or `applyTo` frontmatter is scoped: it stays out of `PromptBlocks` and is returned by `MatchingRules` when a path matches. `alwaysApply: true` makes it unscoped again. Frontmatter that does not parse, or a scope field of the wrong type, loads the rule unscoped and records a warning. `resolveRuleBases` sets the base of configuration, learned-global, and in-memory rules to the resolved directory.
- Skills, named agents, and event handlers are keyed by name or event type. A later layer replaces an earlier one. A custom entry and a core entry of the same name coexist, because the core one lives under the `core:` address. Inside one layer `.agents/skills` wins over `.claude/skills`. A learned skill never replaces a skill a user wrote in an earlier layer; a user skill replaces a learned one.
- Hooks are additive. Every group from every layer's `hooks.yaml` is kept, in layer order, and inside one file in sorted event name order and then document order. An `inject` action's `messageFile` is read into `Message` at resolve time, relative to the directory holding `hooks.yaml` unless it is absolute.

### Errors, warnings, and limits

`discoverOptional` decides what a bad file does. An error that wraps `ErrInvalidInstruction`, `ErrInvalidSkill`, `ErrInvalidAgent`, `ErrInvalidEventHandler`, `ErrInvalidHook`, `ErrInvalidPath`, `ErrNotDirectory`, or `ErrUnreadableLayer` becomes a `Warning` and the file is skipped. Every other error fails the resolve, and `ErrResourceLimit` always does, except for nested `AGENTS.md` files, where a limit ends the walk with a warning. A layer directory that cannot be opened and listed also fails the resolve (`requireReadableLayer`). Warning reasons pass through `publicerror.Message`, because they reach clients in `harness.warning` frames.

`Limits` bounds what comes from the filesystem: file count, instruction count, skill, agent, event handler, and hook group counts, entries per directory, bytes per file, and total bytes. Zero fields take the defaults in `limits.go`. Embedded entries do not count against the skill and agent limits. Files are read through `readRegularFileLimited`, which refuses non-regular files and reads at most the smaller of the per-file limit and the bytes left in the total.

### The snapshot

`snapshot()` warns about `:name` references in skill bodies that name no skill, sorts skills, agents, and event handlers by name, builds the manifest, and hashes a JSON document of the roots, every resolved entry, the manifest, and the warnings with SHA-256. `Snapshot` has only unexported fields. Its slice accessors return copies. It holds no locks and is safe to share between goroutines as long as callers do not write to the `AllowedTools` slice that `Snapshot.Agent` returns, which is the snapshot's own.

`PromptBlocks(rootAgent)` returns, in order: one block per unscoped instruction or rule, the root agent's instructions when a root agent other than `NoRootAgent` is named, the skill catalogue, the agent catalogue, and a diagnostics block when there are warnings. Each block is wrapped in a tag (`<instructions>`, `<rule>`, `<agent>`, `<skills>`, `<agents>`, `<diagnostics>`) with escaped attributes, and a closing tag of the same name inside the body is escaped.

`ExpandSkills(names, delivered)` resolves the skills a caller named plus every skill their bodies reference, depth first, each once, and fails with `ErrSkillContentTooLarge` when the new content is over the per-file byte limit.

`Checkpoint()` encodes the whole snapshot, including skill contents and hooks, as JSON with a version and a SHA-256 digest of the state. `RestoreCheckpoint` checks the version and the digest, rejects unknown fields and trailing data, and never reads the filesystem. Numbers in free-form maps come back as `json.Number`.

### Learned files

`ListLearnedFiles`, `ReadLearnedFile`, and `DeleteLearnedFile` work on the workspace's `.agents/learned` and the global learned directory, outside any resolver. They read the host filesystem directly. A reference is validated segment by segment, and `requireContainedRegularFile` refuses a path that reaches its file through a symbolic link. Deleting a rule removes its file. Deleting a skill removes its whole directory.

## Main types and functions

| Name | What it is |
| --- | --- |
| `NewResolver(configRoot, limits, options...)` | Validates the disable lists, canonicalizes the configuration directory (a leading `~` expands to the home directory, `~user` is refused), and applies default limits. |
| `Resolver.Resolve`, `Resolver.ResolveDirectory` | Build a snapshot for a workspace, or for the current directory and its ancestors. |
| `Resolver.CheckRootAgent`, `ValidateCoreAgentReference` | Startup check that a `core:` agent reference exists and is not disabled. A plain name always passes. |
| `WithLearnedDirectory`, `WithCoreInstructionsDisabled`, `WithMemoryLayers`, `WithWorkspaceFilesystem`, `WithDisabledCoreSkills`, `WithDisabledCoreAgents`, `WithSystemAgent` | Resolver options. |
| `Snapshot` | The immutable result. Accessors: `ConfigRoot`, `Workspace`, `Hash`, `Instructions`, `Skills`, `Agents`, `EventHandlers`, `Hooks`, `Manifest`, `Warnings`. |
| `Snapshot.ActivateSkill`, `Snapshot.Agent`, `Snapshot.EventHandler` | Lookups. A plain skill or agent name finds the custom entry first and the core one second. `NoRootAgent` resolves to an agent with no instructions and no tool limit. |
| `Snapshot.PromptBlocks`, `Snapshot.MatchingRules`, `Snapshot.ExpandSkills` | Prompt rendering, scoped rule matching, and skill expansion. |
| `Snapshot.Checkpoint`, `RestoreCheckpoint` | Save and restore a snapshot without its source files. |
| `Instruction`, `Skill`, `Agent`, `EventHandler`, `Hook`, `HookAction`, `HookMatch`, `HookInputMatch`, `ManifestEntry`, `Warning`, `PromptBlock`, `ActivatedSkill`, `SkillDelivery` | Value types. |
| `HookEvent`, `HookEvents()`, `HookActionType`, `HookFailureMode`, `HookAction.CommandTimeout` | The hook vocabulary that `hooks.yaml` and `internal/pkg/hooks` share. |
| `SkillReferences(text)` | Finds standalone `:name` and `:core:name` references. A leading `<mcpPrompt ...>` block is skipped. |
| `UnknownSkillError`, `NewUnknownSkillError` | The client-facing error for an unknown `:name`. It matches `ErrSkillNotFound`. |
| `Limits`, `DefaultLimits()` | Resource bounds. |
| `CorePrefix`, `DisableAllCore`, `NoRootAgent`, `SystemAgentName`, `IsReservedAgentName` | Reserved names. |
| `CoreSkillNames`, `CoreAgentNames`, `ParseDisabledCoreSkills`, `ParseDisabledCoreAgents` | The core catalogue and the parsers for the disable settings. |
| `LearnedDirectories`, `LearnedFileReference`, `LearnedFile`, `TokenEstimator`, `ListLearnedFiles`, `ReadLearnedFile`, `DeleteLearnedFile` | The learned file API. |
| Error sentinels in `errors.go` | `ErrPromptBudgetExceeded` is declared here and returned by other packages. |

Unexported pieces a maintainer needs to know:

- `resolutionState` is the mutable accumulator for one resolve. Its `reader` field switches every filesystem helper in `filesystem.go` between the host and a `workspacefs.Reader`.
- `discoverOptional` and `isIgnorableOptionalError` are the single place that separates a warning from a failed turn.
- `parseSkillDocument`, `parseAgentDocument`, `parseEventHandlerDocument` validate frontmatter strictly: known fields only, string scalars, one YAML document, lowercase kebab case names. `parseRuleDocument` is lenient on purpose, because the same rule file may serve other tools.
- `parseHookDocument`, `validateHookAction`, `validateHookMatch` validate `hooks.yaml`.
- `embeddedSkillAssets` and `embeddedAgentAssets` list the core entries. `system.md` is embedded separately in `systemagent.go` so no normal snapshot holds the system agent.
- `wrapInTag` and the catalogue templates in `promptblocks.go` produce all prompt text this package emits.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | Source kinds, the value types, the hook vocabulary, `Snapshot` with its accessors, lookups, `PromptBlocks`, and the clone helpers. |
| `resolver.go` | `Resolver`, `NewResolver`, `Resolve`, layer discovery for instructions, rules, skills, agents, and event handlers, the bounded host file readers, snapshot assembly, and the snapshot hash. |
| `directory.go` | `ResolveDirectory` and its layer list. |
| `filesystem.go` | The virtual workspace path: `resolveVirtual`, in-memory layers, and the reader-backed variants of every filesystem helper. |
| `core.go` | The `core:` prefix, resolver options, the disable list parsers, and root agent validation. |
| `builtinassets.go` | The `embed.FS` with the baseline and the lists of core skills and agents. |
| `systemagent.go` | The system agent: its embedded template, `WithSystemAgent`, and the reserved name check. |
| `metadata.go` | Frontmatter splitting, strict YAML decoding, and validation for skills, agents, and event handlers. |
| `rules.go` | Rule frontmatter parsing, scope patterns, and `MatchingRules`. |
| `hooks.go` | `hooks.yaml` parsing and validation, `messageFile` loading, `HookEvents`, `CommandTimeout`. |
| `skillrefs.go` | `SkillReferences`, `UnknownSkillError`, `ExpandSkills`. |
| `promptblocks.go` | Tag wrapping and the skill and agent catalogue templates. |
| `learnedfiles.go` | Listing, reading, and deleting learned rules and skills. |
| `checkpoint.go`, `checkpointtypes.go` | Snapshot checkpoint encoding, restore, and the JSON shapes it uses. |
| `limits.go` | `Limits`, defaults, and validation. |
| `errors.go`, `hash.go` | Error sentinels and the SHA-256 helper. |
| `builtin/AGENTS.md` | The embedded operating rules every session loads unless core instructions are disabled. Product text. |
| `builtin/agents/general-purpose.md`, `builtin/agents/system.md` | The one core agent, and the system agent template with `{{.ConfigDirectory}}` and `{{.StateDirectory}}`. Product text. |
| `builtin/skills/*/SKILL.md` | The six core skills: `delegation`, `freshness`, `plan-and-delegate`, `planning`, `writing-rules`, `writing-skills`. Product text. |
| `helpers_test.go` | The resolver fixture and shared test helpers. |
| `*_test.go` (the other 19) | Tests per area: resolver, limits, rules, hooks, nested instructions, learned files, core skills and agents, system agent, skill references, prompt blocks, checkpoints, virtual filesystem, and directory resolution. `hooks_test.go` parses every `hooks.yaml` example in `docs/hooks.md`, and `rules_test.go` parses every file in `examples/rules`. |

## Rules for changing it

- The files under `builtin/` are product text that ships to every user. Read `.agents/rule-details/model-facing-text.md` before changing them, and score a change to `builtin/AGENTS.md` with `make bench-eval` as `docs/development.md` describes. `core_test.go` asserts specific phrases in the baseline and the planning skill.
- A new core skill or agent needs a `//go:embed` line, a name constant, and an entry in `embeddedSkillAssets` or `embeddedAgentAssets` in `builtinassets.go`. The frontmatter `name` must equal the directory or file name, or every resolve fails. `PEEN_DISABLED_CORE_SKILLS` and `PEEN_DISABLED_CORE_AGENTS` validate against these lists.
- Never add `builtin/agents/system.md` to `embeddedAgentAssets`, and never let `resolveSystemAgent` read a layer. The system agent has more authority than any session, so nothing a session could write may reach its prompt.
- A new validation error for an optional file must wrap one of the sentinels `isIgnorableOptionalError` accepts, or one bad file fails every turn instead of producing a warning. `ErrResourceLimit` is deliberately not ignorable.
- Warning reasons reach clients. Build them from errors that pass through `publicerror.Message`, and put no secret or source location in them.
- Custom skill and agent names must stay lowercase kebab case. That is what keeps `core:` and `(none)` unreachable from a file.
- Anything that goes into a prompt block goes through `wrapInTag`, so attributes are escaped and a planted closing tag cannot end the block.
- `Snapshot` is treated as immutable by every caller, and its hash identifies it. A new field must be added to `snapshot()`, the hash input (`manifestSnapshot`), `Checkpoint`, `RestoreCheckpoint`, and the `checkpoint*` types together. A change to the checkpoint shape needs a new `snapshotCheckpointVersion`, because restore rejects unknown fields.
- Hook event names, action types, and YAML keys are names Peen owns. Read `.agents/rule-details/naming.md` before adding one. A new event goes into both the constants and `HookEvents()`, and `internal/pkg/hooks` decides from its name whether a failure denies the operation.
- The learned file functions take paths from API requests. Keep `learnedNameSegments` and `requireContainedRegularFile` in front of every read and delete. `.agents/rule-details/security.md` applies to this, to hooks, and to every path this package reads on behalf of a workspace.
- A change to a harness format updates `docs/harness.md`, `docs/rules.md`, `docs/skills.md`, `docs/agents.md`, `docs/hooks.md`, or `docs/events.md` in the same change.
- Go rules are in `.agents/rule-details/go.md` and `.agents/rule-details/go-tests.md`. `make test-unit` runs this package's tests, and `make lint` must be clean.
