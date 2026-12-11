# modeljson

`modeljson` encodes JSON that a model reads as text. It has one function, `Marshal`, which behaves like `json.Marshal` but leaves `<`, `>`, and `&` unescaped. It is not for JSON sent to browsers or stored for other programs. Use `encoding/json` there.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/modeljson`.

It is imported by `internal/pkg/agent` (`agentmessages.go`, `childrecoverytools.go`, `childworkflowquestion.go`, `executiontools.go`, `filerecovery.go`, `injectedtags.go`, `numberedresults.go`, `objectresults.go`, `tools.go`, `workflowrepeat.go`) and by `internal/pkg/events` (`agentresult.go`, `prompt.go`). These build tool results, injected blocks, and event prompts.

It depends on nothing inside Peen. Outside the standard library it uses only `ctxerrors`.

## How it works

`Marshal` writes the value through a `json.Encoder` with `SetEscapeHTML(false)` and removes the trailing newline the encoder adds. An encoding failure is wrapped with `ctxerrors`.

The reason is in the function comment: a model that was shown an escaped `<` in a file copies the escape into an edit, where it no longer matches the file, and every escape costs tokens.

`Marshal` does not make its output safe to place inside a tagged block. A caller that wraps the result in tags escapes that block's own tags itself.

## Main types and functions

- `Marshal(value any) ([]byte, error)`: the only export.

## Files

| File | What is in it |
| --- | --- |
| `modeljson.go` | `Marshal`. |
| `modeljson_test.go` | Markup stays unescaped, the output has no trailing newline and decodes back to the input, and an unencodable value fails. |

## Rules for changing it

- The output must stay valid JSON that `json.Unmarshal` decodes to the same value.
- Do not add tag escaping here. Callers that place the result in a tagged block own that escaping, and escaping twice corrupts the text the model sees.
- A change here changes text a model reads. Read `.agents/rule-details/model-facing-text.md` and `.agents/rule-details/go.md` first. `make test-unit` runs the tests.
