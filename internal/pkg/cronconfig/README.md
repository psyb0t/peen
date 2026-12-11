# cronconfig

Package `cronconfig` reads `.agents/cron.yaml` from the configuration directory and turns it into validated jobs with parsed schedules. It only loads and validates. It does not run anything, store anything, check that a workspace is allowed, or check that an agent space exists. `internal/pkg/cronscheduler` and `internal/pkg/services/control-core` do those. The file format users write is documented in `docs/cron.md`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/cronconfig`.

Callers:

- `internal/pkg/services/control-core/cron.go` calls `Load` once at startup when `PEEN_CRON` is on, with the controller's message and schema limits, its model names, and whether Telegram is enabled.
- `internal/pkg/cronscheduler` takes the resulting `[]Job` and uses `Job.Schedule` to find occurrences.

Inside Peen it depends on `internal/pkg/agent` for `MaxTurnTimeoutSeconds` and `ValidateOutputSchema`. Schedules are parsed by `github.com/robfig/cron/v3`, YAML by `go.yaml.in/yaml/v3`, and the reasoning effort names come from `github.com/psyb0t/elelem`.

## How it works

`Load(configDirectory, options)` reads `<configDirectory>/.agents/cron.yaml`. A missing file returns an empty job list and no error. The file must be a regular file: it is checked with `os.Stat`, opened with `O_NONBLOCK` so a FIFO cannot block startup, and checked again on the open handle. At most one byte over the 1 MiB limit is read, so `Parse` can refuse an oversized file without reading it all.

`Parse(data, options)` validates one document without touching the filesystem:

1. It refuses data over 1 MiB and negative option limits, and fills zero limits with the defaults (262144 message bytes, 65536 schema bytes).
2. `decodeYAMLDocument` decodes into a `yaml.Node` tree, refuses a second document, and walks the tree with `inspectYAMLNode`. The walk follows aliases and enforces at most 10000 nodes, 64 aliases, and 64 levels, refuses cycles, and requires every mapping key to be a unique string. Empty input is an empty job list. A syntax error wraps `commerr.ErrParseFailed`, and every other refusal wraps `commerr.ErrValidationFailed`.
3. The root must be a mapping whose only key is `jobs`, and `jobs` must be a sequence of at most 256 entries.
4. `parseJob` handles each entry: the name is checked first (1 to 64 characters of letters, digits, `_`, and `-`), then unknown fields, field types, and required fields (`name`, `schedule`, `workspace`, `message`), then the node is decoded into `rawJob` and `resolveJob` checks lengths and values.
5. A duplicate job name is refused.

`resolveJob` requires an absolute `workspace`, a non-blank `message` within `MaxMessageBytes`, a `model` that is in `Options.ModelIDs`, a `reasoningEffort` elelem knows, and `telegramChatId` only when `Options.TelegramEnabled`. `timeZone` defaults to `UTC`, must load with `time.LoadLocation`, and may not be `Local` or contain whitespace or control characters. `timeout` is a Go duration in whole seconds up to `agent.MaxTurnTimeoutSeconds`. `outputSchema` is converted to JSON and checked with `agent.ValidateOutputSchema`.

`parseSchedule` refuses a schedule that carries its own `CRON_TZ=` or `TZ=` prefix, requires an `@every` interval to be positive whole seconds, and parses `CRON_TZ=<timeZone> <schedule>` with a parser that accepts five fields, an optional leading seconds field, and descriptors such as `@daily`. A schedule with no occurrence after 2000-01-01, such as `0 0 31 2 *`, is refused. The package imports `time/tzdata`, so time zones load in an image with no zone database.

Error messages name the job and the field and never include a field's value. An unknown field name is echoed only when it is short and made of letters, digits, and `_`. Otherwise the message says `unknown`.

## Main types and functions

- `Load(configDirectory string, options Options) ([]Job, error)`: read and validate the file.
- `Parse(data []byte, options Options) ([]Job, error)`: validate one YAML document.
- `Options`: `MaxMessageBytes`, `MaxSchemaBytes`, `TelegramEnabled`, `ModelIDs`.
- `Job`: one validated job. `ScheduleText` is the text as written, `Schedule` is the parsed `cron.Schedule` bound to `TimeZone`, `Timeout` is zero when unset, and `OutputSchema` is JSON or nil.
- `rawJob`: the YAML shape. `outputSchema` is not in it and is read from the node directly.
- `newScheduleParser`: the robfig parser options.

## Files

| File | What is in it |
| --- | --- |
| `loader.go` | `Load`, `Parse`, the YAML inspection, and every field check. |
| `types.go` | `Options` and `Job`. |
| `cron.go` | `newScheduleParser`. |
| `constants.go` | The file name, the limits, the defaults, and the field names. |
| `loader_test.go` | Schedule forms, time zones, options, refusals, the alias limit, and the regular file check. |

## Rules for changing it

- `cron.yaml` sits in the configuration directory and is operator-owned, but treat it as untrusted input anyway: keep the size, node, alias, and depth limits, keep unknown fields refused, and keep values out of error messages. `.agents/rule-details/security.md` covers the `cron*/` packages.
- A new job field is a name Peen invents. It is camelCase, gets a constant, and goes into `knownJobField`, the type check, `rawJob`, `Job`, and the `definitionHash` in `internal/pkg/cronscheduler/scheduler.go`. A field left out of the hash does not reset the schedule baseline when it changes. Read `.agents/rule-details/naming.md` and `.agents/rule-details/constants.md`, and update `docs/cron.md` in the same change.
- The schedule's time zone comes only from `timeZone`. Keep the embedded prefix refused, or a schedule could override the zone the job declares.
- Job names are also validated by `internal/pkg/cronstore` and bounded by the `cron_runs.job_name` column. Keep the three rules the same.
- This package does not validate that `workspace` is inside `PEEN_WORKSPACE_ROOT` or that `agentSpace` exists. Do not assume a `Job` is safe to run without the scheduler's and control-core's checks.
- `.agents/rule-details/go.md` and `go-tests.md` apply. Test with `make test-unit`. `make lint` must be clean.
