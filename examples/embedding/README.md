# embedding

A runnable program that embeds [`pkg/peen`](../../pkg/peen) and runs one turn against any OpenAI-compatible endpoint, then prints the answer. It shows the smallest working `peen.Options`. It is not a library, has no tests, and does not show sessions, replay, subscriptions, custom tools, hooks, or virtual filesystems. The [embedding guide](https://psyb0t.github.io/peen/embedding/) covers those.

## Where it sits

The package is `main` at `github.com/psyb0t/peen/examples/embedding`. Nothing imports it. It imports `pkg/peen`, `github.com/psyb0t/elelem` with its `drivers/openai` driver, and `ctxerrors`. It uses no internal Peen package, which is the point: it compiles against the public API only.

## How it works

1. `execute` parses four flags, installs a context that is cancelled on an interrupt signal, calls `run`, prints the answer to stdout or the error to stderr, and returns the exit code. `main` passes that code to `os.Exit`, so the deferred cleanup in `execute` and `run` has already run.
2. `run` refuses an empty `-model`. It creates a temporary config directory named `peen-embedding-*` and removes it when it returns.
3. It builds an elelem client with the OpenAI driver, the `-base-url` value, and the key from the `OPENAI_API_KEY` environment variable. It registers the client under the model reference `example/<model>`.
4. It calls `peen.New` with that config directory, the `-workspace` value, `InMemoryStore: true`, the one model, and the reference as `DefaultModel`. Every other option keeps its default, so the agent is Peen's general-purpose root agent with the full tool set, and no transcript is kept after the process exits.
5. It calls `Runtime.Message` with the `-message` text, closes the runtime with a context that ignores cancellation, and returns the answer.

The agent works in the workspace directory with the access of the account that runs the program. The header comment in `main.go` says so, and the workspace is not a jail.

## Flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `-base-url` | `https://api.openai.com/v1` | The OpenAI-compatible API base URL. |
| `-model` | none, required | The model ID at that endpoint. |
| `-workspace` | `.` | The directory the agent works in. |
| `-message` | `What is the project in this directory?` | What to ask the agent. |

## Files

| File | What is in it |
| --- | --- |
| `main.go` | The whole program: flags, the model client, `peen.New`, one `Message` call, and cleanup. |

## Rules for changing it

- Use only the exported API of `pkg/peen`. An import of `internal/` here defeats the example.
- Keep it one small file that a reader can copy. Put new API demonstrations in `pkg/peen/example_test.go`, where `go test` runs them.
- Never print or log the API key. The program reads it from the environment and passes it only to the driver.
- [`pkg/peen/README.md`](../../pkg/peen/README.md) and [`docs/embedding.md`](../../docs/embedding.md) link this program. Keep the flags in the header comment of `main.go` and in the guide's quick start in step with the code.
- The area rule is [`go.md`](../../.agents/rule-details/go.md). `make lint` compiles the program. `make test-coverage` leaves `examples/` out of the coverage gate, and no test tier runs it, because it needs a live provider.
