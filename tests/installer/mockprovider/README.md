# mockprovider

`mockprovider` is the OpenAI-compatible model provider the installer suite runs in a container. It lists one model, accepts one API key, and answers every chat completion with the same streamed text. It is a test fixture only. It is not the mock provider the other suites use, which lives in `tests/testinfra` and runs inside the test process.

## Where it sits

Import path `github.com/psyb0t/peen/tests/installer/mockprovider`, package `main`, build tag `installer`. Nothing imports it. `startMockProvider` in [`../provider_test.go`](../provider_test.go) builds it with `go build -tags installer` and `CGO_ENABLED=0`, bind-mounts the binary read-only into a container started from the suite image on the default Docker bridge, and uses it as the container's entrypoint. It runs in a container because controller containers, worker containers, and host processes all reach a container's bridge address, while a host firewall may drop container traffic to a port on the host. It imports no Peen package. Its only dependency outside the standard library is `github.com/psyb0t/ctxerrors`.

## How it works

`main` parses four flags and serves one handler until the process is killed:

| Flag | Default | Meaning |
| --- | --- | --- |
| `-listen` | `:8080` | Listen address. |
| `-key` | empty | The only API key accepted. |
| `-model` | empty | The only model listed. |
| `-answer` | empty | The text every completion streams. |

`provider.ServeHTTP` routes by path:

- `GET /stats` answers `{"completions": N}` without checking the key. The suite polls it for readiness and reads it before and after a turn to prove the turn reached the provider.
- Every other path requires `Authorization: Bearer <key>` and answers 401 otherwise. A completed turn therefore proves the configured key reached the process that made the call.
- `/models` and `/v1/models` answer an OpenAI model list with the one model.
- `/chat/completions` and `/v1/chat/completions` increment the counter and write a `text/event-stream` body with two chunks, the answer with role `assistant` and then an empty delta with `finish_reason` `stop`, followed by `data: [DONE]`.
- Anything else is 404.

The counter is an `atomic.Int64`. The handler does not read the request body, so it does not check the model, the messages, or the `stream` flag, and it has no scripted tool calls.

## Files

| File | What is in it |
| --- | --- |
| `main.go` | The whole program: flags, the handler, the JSON and stream writers. |

## Rules for changing it

- Read `.agents/rule-details/go-tests.md` first.
- Keep it statically linkable and free of Peen internal packages: it runs as a bare binary inside the suite image.
- Keep `/stats` unauthenticated and its `completions` field name, because `(*mockProvider).completions` and the readiness wait in `../provider_test.go` depend on both.
- Keep the key check on the model and completion paths. The installer suite relies on it to prove the `.env` key reaches host controllers, controller containers, and workers.
- It is built and exercised by `make test-installer`.
