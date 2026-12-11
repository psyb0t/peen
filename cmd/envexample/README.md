# envexample

Command `envexample` writes `.env.example` by rendering the env file template with no values. It is a build-time generator, not part of the `peen` binary, and it has no logic of its own beyond writing the file.

## Where it sits

Import path: `github.com/psyb0t/peen/cmd/envexample`.

`go.mod` registers it as a Go tool. The `go:generate` directive in `internal/pkg/config/envtemplate/gen.go` runs it as `go tool envexample -out=../../../../.env.example`, and `make generate` runs that directive in the dev image. Nothing imports it.

It depends on `internal/pkg/config/envtemplate`.

## How it works

`main` reads the `-out` flag (default `.env.example` in the current directory), calls `envtemplate.Render(envtemplate.Values{})`, and writes the result with mode `0644`. A render or write failure exits through `log.Fatalf`.

## Files

| File | What is in it |
| --- | --- |
| `main.go` | The whole command. |

## Rules for changing it

- The output is generated. Change `internal/pkg/config/envtemplate/env.tmpl`, run `make generate`, and commit the template and `.env.example` together. See `.agents/rule-details/generated-code.md`.
- The file mode stays `0644`, because `.env.example` is a tracked file with only fake values. The `0600` mode belongs to the `.env` that `peen config init` writes through `envtemplate.WriteNew`.
- There is no test in this directory. `TestRenderWithNoValuesMatchesTheCommittedExample` in `internal/pkg/config/envtemplate` fails when the committed `.env.example` differs from the render, and `make test-unit` runs it.
