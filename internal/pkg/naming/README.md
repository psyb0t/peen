# naming

`naming` holds the shape rule for names Peen invents and owns: tool names, hook event names, and session event types. It only answers whether a string has the right shape. It does not register names, check for duplicates, or know which names exist.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/naming`.

- `pkg/peen/extensions.go` calls `IsValid` on the name of a tool an embedding program registers.
- Tests in `internal/pkg/agent` (`tools_test.go`, `types_test.go`), `internal/pkg/events` (`types_test.go`), and `internal/pkg/harness` (`types_test.go`) call it to hold Peen's own names to the rule.

It imports only the standard library.

## How it works

`IsValid` splits the name on `.` and checks each part. A part must start with a lowercase ASCII letter and hold only ASCII letters and digits after that. So each part is camelCase, and an underscore, a hyphen, a space, an empty part, a leading digit, or a leading uppercase letter makes the name invalid. The empty string is invalid.

Examples that pass: `readFile`, `userMessage.created`, `agent.run.started`, `sha256Sum`. Examples that fail: `read_file`, `read-file`, `ReadFile`, `agent..run`, `agent.`.

## Main types and functions

- `IsValid(name string) bool`: the only export.
- `isValidPart`, `isLowerLetter`, `isUpperLetter`, `isDigit`: the byte checks behind it.

## Files

| File | What is in it |
| --- | --- |
| `naming.go` | `IsValid` and its helpers. |
| `naming_test.go` | A table of valid and invalid names. |

## Rules for changing it

- This function is the code form of `.agents/rule-details/naming.md`. Change the two together, and read that file before adding any name.
- Loosening the rule lets embedders register tool names that Peen's own names never use. Tightening it refuses tools that embedders already register through `pkg/peen`.
- The checks are byte based and ASCII only on purpose. A non-ASCII letter is invalid.
- `make test-unit` runs the tests.
