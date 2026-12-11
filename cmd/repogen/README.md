# repogen

`repogen` is the build-time program that generates Peen's typed repositories with gorm/gen. It lists every model, declares the custom SQL queries as Go interfaces, and writes the `*.gen.go` files of `internal/pkg/db/repositories`. It is not part of the `peen` binary, it opens no database, and nothing imports it.

## Where it sits

Import path: `github.com/psyb0t/peen/cmd/repogen` (package `main`).

It is listed in the `tool` block of `go.mod` and runs as `go tool repogen`. The one caller is the directive in `internal/pkg/db/repositories/gen.go`, `//go:generate go tool repogen -out=.`, which `make generate` reaches through `go generate ./...`.

It imports `internal/pkg/db/models`, `gorm.io/gen`, `github.com/google/uuid`, and `time`.

The rules for this area are in [`.agents/rule-details/database.md`](../../.agents/rule-details/database.md) and [`.agents/rule-details/generated-code.md`](../../.agents/rule-details/generated-code.md).

## How it works

`main` does five things in order:

1. It reads the `-out` flag, the output directory. The default is `internal/pkg/db/repositories`, relative to the working directory. The `go:generate` directive passes `-out=.` because it runs inside that directory.
2. It creates a generator with `OutFile` set to `repositories.gen.go` and the mode `gen.WithoutContext | gen.WithDefaultQuery | gen.WithQueryInterface`. `WithoutContext` makes callers start a query with `WithContext(ctx)`. `WithQueryInterface` emits the `I<Model>Do` interfaces. `WithDefaultQuery` emits the package default `Q` and `SetDefault`, which Peen does not use.
3. It calls `WithImportPkgPath("time", "github.com/google/uuid")`, so the import order in the output does not depend on the order in which gorm/gen discovers the parameter types of the custom methods.
4. It calls `ApplyBasic` with every model from `basicModels`, then `ApplyInterface` once per querier interface with the model it extends.
5. It calls `Execute`, which writes the files.

The generator works from the Go structs alone. It never connects to SQLite, so it does not check a model against the migrations and does not check that the SQL in a querier is valid. A wrong column name in a querier fails only when the query runs.

### Querier interfaces

Each `<table>_querier.go` file declares one interface. A method's SQL is the `/* */` comment above it. gorm/gen replaces `@@table` with the model's table name and each `@name` with a bound `?` parameter, once per occurrence. A method that returns a slice is generated as `Raw(...).Find(&result)`, and a method that returns one model or one number as `Raw(...).Take(&result)`.

| Interface | Applied to | Methods |
| --- | --- | --- |
| `CompactionQuerier` | `models.Compaction` | `ActiveHead` returns the session's compaction that no newer one supersedes. |
| `AgentRunCompactionQuerier` | `models.AgentRunCompaction` | `ActiveHead` returns the same for one child agent run. |
| `AgentRunEventQuerier` | `models.AgentRunEvent` | `OpenQuestions` returns `agent.run.question` events of running child agents with no later `agent.run.answer` for the same call. |
| `MessageQuerier` | `models.Message` | `CompletedHistory`, `CompletedHistoryRange`, `CountCompletedHistoryRange`, and `CountCompletedHistoryBefore` read the messages of turns that are no longer running. `LatestDirectoryChange` finds the latest successful `changeDirectory` tool result by matching tool call IDs inside `tool_calls_json`. |
| `ExecutionQuerier` | `models.Execution` | `Subtree` walks an execution and its descendants with a recursive query and selects six columns. `Search` filters a session's executions by ID, parent, root, state, time range, and text, with paging. |
| `ExecutionInboxMessageQuerier` | `models.ExecutionInboxMessage` | `Deferred` lists inbox messages in a given state in source execution order. `QueuedSlots` sums one slot per message plus one per part. `CompletionBlockers` counts the messages that still block an execution from completing. |

## Main types and functions

| Name | What it is |
| --- | --- |
| `main` | Parses `-out`, configures the generator, applies models and interfaces, and writes the output. |
| `basicModels` | The list of every model that gets a repository. A model missing here has no repository. |
| `defaultOutputPath`, `queryTimeImportPath`, `queryUUIDImportPath` | The default output directory and the two import paths fixed in the output. |
| The six querier interfaces | The custom SQL, described above. |

## Files

| File | What is in it |
| --- | --- |
| `main.go` | `main`, `basicModels`, and the constants. |
| `compaction_querier.go`, `agent_run_compaction_querier.go` | The two `ActiveHead` queries. |
| `agent_run_event_querier.go` | `OpenQuestions`. |
| `message_querier.go` | The completed history queries and `LatestDirectoryChange`. |
| `execution_querier.go` | `Subtree` and `Search`. |
| `execution_inbox_message_querier.go` | `Deferred`, `QueuedSlots`, and `CompletionBlockers`. |

The program has no tests. The store tests in `internal/pkg/session` run the generated queries against a migrated database.

## Rules for changing it

- Read `.agents/rule-details/database.md` and `.agents/rule-details/generated-code.md` first.
- After any change here or in `internal/pkg/db/models`, run `make generate` and commit the source and the regenerated `internal/pkg/db/repositories/*.gen.go` together. Never edit the output.
- Add a new model to `basicModels` in alphabetical order, as the database rule asks.
- Put SQL the typed builder cannot express in a querier interface in `<table>_querier.go` and wire it with `ApplyInterface`. Use `@@table` for the model's own table and `@name` for every value. Never build SQL from strings, so every value stays a bound parameter.
- Queries must be reads. `internal/pkg/db` routes every generated `Find` and `Take` outside a transaction to a `query_only` connection, so a write statement in a querier fails there.
- `executions.context_json`, the JSON columns of `execution_activities`, and `model_calls.request_messages_json` are compacted. SQL that looks inside them sees blob references, not the saved text.
- Return a slice when a query selects a model with compacted columns. The restore callback in `internal/pkg/db` does not handle the single-result form.
- Keep `WithImportPkgPath`. Without it the import order of the output can change between runs, and `make generate` would no longer be repeatable.
- `make lint` compiles the program. No test target covers it directly, so run `make test-unit` after regenerating.
