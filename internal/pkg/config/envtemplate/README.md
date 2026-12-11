# envtemplate

Package `envtemplate` renders Peen's commented env file from one embedded template. The same template produces the committed `.env.example` and the `.env` that `peen config init` writes, so the two cannot drift apart. It does not parse or validate a deployment's configuration. That is `internal/pkg/config`, which this package does not import.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/config/envtemplate`.

Callers:

- `cmd/envexample` calls `Render` with no values to write `.env.example`.
- `cmd/commands.go` (`peen config init`) fills a `Values` from flags and calls `WriteNew`.

Inside Peen it depends on `internal/pkg/worker` for the agent space names and the profile name rule (`worker.AgentSpace.Validate`).

## How it works

`env.tmpl` is a `text/template` embedded with `go:embed`. Most of it is literal text: comments and settings with their defaults. Eleven settings are template actions. Each one renders `KEY=value` when the matching `Values` field is set, and otherwise the template's default or a commented placeholder, so the zero `Values` renders `.env.example` exactly.

`Render` validates the values, parses the template with `missingkey=error`, and executes it. `Values.Validate` refuses a line break in any value, a relative `PEEN_CONFIG_DIR`, `PEEN_STATE_DIR`, `PEEN_WORKSPACE_ROOT`, or `PEEN_HOST_HOME`, a `PEEN_DEFAULT_AGENT_SPACE` that is not `control` or `docker:<profile>` with a valid profile name, a `PEEN_CONTROL_SPACE` other than `host` or `docker`, and a container name Docker would reject. Every refusal wraps `commerr.ErrValidationFailed`. The line break rule matters because each value becomes one `KEY=value` line of a Docker `--env-file`, and a line break would let a value add a setting of its own.

`WriteNew` requires an absolute, single-line path, renders, and returns `commerr.ErrAlreadyExists` when `os.Lstat` finds anything at the path, a dangling symlink included. It then writes the content to a `.env-*.tmp` file in the same directory with mode `0600`, syncs it, and hard links it to the path. A link never replaces an existing name, so a file created between the `Lstat` and the link is also left unchanged and reported as existing. The temporary name is removed on every path, and a failed removal is logged as a warning and does not fail the call.

`gen.go` holds the `go:generate` directive that runs `go tool envexample -out=../../../../.env.example`. `make generate` runs it.

## Main types and functions

- `Values`: the settings an installer knows before Peen first starts: `ConfigDirectory`, `StateDirectory`, `WorkspaceRoot`, `DefaultAgentSpace`, `WorkerImage`, `HTTPListenAddress`, `HostUsername`, `HostHome`, `ControlSpace`, `Image`, `ContainerName`.
- `Values.Validate`: the checks above. `Render` calls it, so callers do not need to.
- `Render(values) ([]byte, error)`: the rendered file.
- `WriteNew(ctx, path, values) error`: writes a new private file and never overwrites.
- `ControlSpace`, `ControlSpaceHost`, `ControlSpaceDocker`: the values of `PEEN_CONTROL_SPACE`, which the `peen` command reads and the controller ignores.
- `FileMode`: `0600`, because an operator fills the file with the API token and provider keys.

## Files

| File | What is in it |
| --- | --- |
| `env.tmpl` | The template: every documented setting with its comment, default, or placeholder. |
| `envtemplate.go` | `Values`, `Validate`, `Render`, and the embedded template. |
| `write.go` | `WriteNew` and the temporary file handling. |
| `gen.go` | The `go:generate` directive for `.env.example`. |
| `envtemplate_test.go`, `write_test.go` | Rendering, validation, and write behavior. `TestRenderWithNoValuesMatchesTheCommittedExample` compares the zero render with the committed `.env.example`. |

## Rules for changing it

- `.env.example` at the repository root is generated from `env.tmpl`. Never edit it by hand. Edit the template, run `make generate`, and commit both. The test above fails when they differ. See `.agents/rule-details/generated-code.md`.
- A new or changed `PEEN_` setting gets its template entry in the same change as the `Config` field and the `docs/configuration.md` row. See `.agents/rule-details/config.md`.
- The template holds only obviously fake values. Never put a real key, token, or host in it. See `.agents/rule-details/security.md`.
- A new `Values` field needs an entry in `settings()` so the line break check covers it, a template action that renders a placeholder when the field is empty, and a line in `fullValues` and the placeholder test.
- Keep `WriteNew` from replacing an existing file. The hard link is what makes that hold without a race, and it needs the temporary file in the same directory as the target.
- The text in `env.tmpl` follows `.agents/rule-details/docs-and-prose.md`.
- Test with `make test-unit`. `make lint` must be clean.
