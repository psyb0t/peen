# publicerror

`publicerror` turns an error into text that is safe to show a client. Peen wraps errors with `ctxerrors`, which appends a `[file:line in func]` source location to every wrap. This package removes those locations and lets an error carry its own public text. It does not classify errors, map them to API codes, or redact secrets inside a message.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/publicerror`.

It is imported by:

- `internal/pkg/agent` (`providerrefusal.go`, `rootcallbackfinish.go`, `runtime.go`, `turnlimits.go`, `workflowcontinuation.go`, `workflowsentinels.go`, `workflowstructured.go`), for failure text stored on turns and for limits and refusals written for the reader.
- `internal/pkg/harness/resolver.go`, for the reason of a harness warning that reaches clients in `harness.warning` frames.
- `internal/pkg/http/server` (`responses.go`, `websocket.go`), for REST error bodies and WebSocket error frames.
- `internal/pkg/worker/protocol/errors.go`, for errors that cross the worker boundary.

It imports only the standard library. Its test uses `ctxerrors`.

## How it works

`Message(err)` returns an empty string for nil. Otherwise it looks for a `Public` error in the chain with `errors.As`. If it finds one it returns that error's `PublicMessage()` and nothing else, so a limit or a refusal reads the same wherever it is reported. If there is none it returns `Text(err.Error())`.

`Text(message)` cuts the string at the first occurrence of `" ["` and trims white space. `ctxerrors` formats an error as `message: wrapped [file:line in func]`, and nested wraps append their own marker, so every marker sits after the readable chain and the first one is where the text stops being safe to publish.

`WithMessage(text, cause)` returns an error whose `Error()` and `PublicMessage()` are `text` and that still matches `cause` under `errors.Is` and `errors.As`.

## Main types and functions

- `Public`: an error with a `PublicMessage() string` method. Any package can implement it.
- `WithMessage(text string, cause error) error`: wraps `cause` with public text.
- `Message(err error) string`: the public text of an error.
- `Text(message string) string`: `Message` for error text that was already rendered, such as a failure detail a record kept.
- `messageError`: the unexported type behind `WithMessage`.
- `locationMarker`: the `" ["` that opens the `ctxerrors` location suffix.

## Files

| File | What is in it |
| --- | --- |
| `publicerror.go` | The interface, `WithMessage`, `Message`, and `Text`. |
| `publicerror_test.go` | `Message` on nil, plain, and wrapped errors, and `Text` on rendered error text. |

## Rules for changing it

- The output reaches clients. It must never contain a source file path, a line number, or a function name. `TestMessage` asserts that.
- `Text` depends on the exact format `ctxerrors` uses. If that format changes, change `locationMarker` and the tests with it.
- A `Public` error replaces the whole chain, so write its text to stand alone.
- This package does not remove secrets. Never put a token or key into an error message. Read `.agents/rule-details/security.md` and `.agents/rule-details/go.md` first.
- `make test-unit` runs the tests.
