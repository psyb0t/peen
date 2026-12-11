# pathglob

`pathglob` matches slash-separated relative paths against glob patterns. Hook matchers and scoped rules share it, so one pattern means the same thing in both. It translates a pattern into a Go regular expression. It does not walk a filesystem, expand patterns into file lists, or handle absolute paths or Windows separators.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/pathglob`.

- `internal/pkg/harness/hooks.go` calls `Validate` on a hook matcher's `path`.
- `internal/pkg/harness/rules.go` calls `Validate` on a scoped rule's patterns when it loads them and `Match` when it selects rules for a path.
- `internal/pkg/hooks/runner.go` calls `Match` with the hook's `path` and the tool's path made relative and converted with `filepath.ToSlash`.

It depends on nothing inside Peen. It uses `ctxerrors` and `ctxerrors/commerr`.

## How it works

The syntax follows the patterns that Claude Code rules, Cursor rules, and GitHub Copilot instructions document:

| Pattern | Matches |
| --- | --- |
| `*` | Any run of characters inside one path segment. |
| `**` as a whole segment followed by `/` | Zero or more segments, so `**/*.go` matches `main.go` and `cmd/app/main.go`. |
| Any other `**` | Any text, including `/`. `src/**` matches everything under `src/`. |
| `?` | One character other than `/`. |
| `[abc]`, `[a-z]` | One character from the set. |
| `[!abc]`, `[^abc]` | One character not in the set and not `/`. |
| `{a,b}` | Either alternative. Alternatives may nest. |
| `\x` | The character `x`, literally. |

A brace group with no top-level comma, such as `{a}`, is literal text. Outside a group, `,` and `}` are literal.

`Compile` runs a small recursive descent parser over the pattern bytes. `parser.sequence` reads elements until the end, or inside a brace group until the `,` or `}` that ends the alternative. `parser.element` dispatches on the first byte to `star`, `class`, `group`, the escape case, or a quoted literal. The pieces are joined and wrapped in `^` and `$`, so a pattern must match the whole path.

A `**` counts as a whole segment when it sits at the start of the pattern or after `/`, `{`, or `,`, and is followed by `/`.

`Compile` fails with `commerr.ErrValidationFailed` for an unclosed `[` or `{`, a trailing `\`, or a body the `regexp` package refuses, such as a reversed range.

`Match` compiles the pattern on every call and returns false for an invalid one. Nothing is cached.

## Main types and functions

- `Compile(pattern string) (*regexp.Regexp, error)`: translates a pattern into an anchored expression.
- `Validate(pattern string) error`: reports whether the pattern compiles.
- `Match(pattern, path string) bool`: compiles and matches. An invalid pattern matches nothing.
- `parser`: holds the pattern and the current index. Its methods are `sequence`, `element`, `star`, `class`, and `group`.
- `isSegmentStart`, `classMember`: the helpers that decide where a `**` starts a segment and how a bracket member is escaped.

## Files

| File | What is in it |
| --- | --- |
| `pathglob.go` | The syntax description, the three exported functions, and the parser. |
| `pathglob_test.go` | A match table, malformed patterns that must fail validation, and well-formed patterns that must pass. |

## Rules for changing it

- Hook matchers and scoped rules are formats users write. A change to what a pattern matches changes which hooks fire and which rules load. Update `docs/hooks.md` and `docs/rules.md` in the same change.
- Every literal byte goes through `regexp.QuoteMeta` or `classMember`. A new element must not let pattern text reach the expression unescaped.
- A hook `path` and a rule pattern come from harness files, which are outside input. Read `.agents/rule-details/security.md` and `.agents/rule-details/go.md` first.
- Callers pass slash-separated relative paths. Convert with `filepath.ToSlash` before calling.
- `make test-unit` runs the tests.
