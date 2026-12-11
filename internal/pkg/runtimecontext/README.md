# runtimecontext

`runtimecontext` carries an embedding program's logger through a `context.Context`. A Go program that embeds Peen through `pkg/peen` can supply its own `*slog.Logger`, and this package lets the agent runtime log to it without changing the process-wide logger. The controller and the workers inject no logger, so for them it falls through to `ctxscope`. Despite the package comment, the logger is the only dependency it carries today.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/runtimecontext`.

- Writers: `internal/pkg/agent` (`runtime.go`, `lifecycle.go`, `assemble.go`) and `pkg/peen/workflows.go` call `WithLogger` with the runtime's configured logger. `internal/pkg/agent/workflowcontrol.go` calls `WithLoggerFrom` to carry the logger onto a workflow context.
- Readers: about 40 files call `Logger(ctx)` instead of `ctxscope.GetLogger(ctx)`, in `internal/pkg/agent`, `internal/pkg/db`, `internal/pkg/events`, `internal/pkg/hooks`, `internal/pkg/mcptools`, and `internal/pkg/tools`.

It depends on nothing inside Peen. It uses `ctxscope`.

## How it works

`WithLogger(ctx, logger)` stores the logger under an unexported key type. A nil logger returns the context unchanged.

`WithLoggerFrom(ctx, source)` copies the injected logger from `source` onto `ctx`. The scope attributes of `ctx` stay as they are. If `source` has no injected logger, `ctx` is returned unchanged, so a logger already on `ctx` stays.

`Logger(ctx)` returns `ctxscope.GetLogger(ctx)` when no logger was injected. Otherwise it builds the same scope `ctxscope` would, the global scope overlaid with the context's scope, sorts the keys, and returns the injected logger with those attributes attached. An embedder's log lines therefore carry the same `session_id` and other scope fields as the controller's.

There is no locking and no state outside the context.

## Main types and functions

- `WithLogger(ctx context.Context, logger *slog.Logger) context.Context`
- `WithLoggerFrom(ctx, source context.Context) context.Context`
- `Logger(ctx context.Context) *slog.Logger`
- `loggerKey`: the unexported context key type.

## Files

| File | What is in it |
| --- | --- |
| `logging.go` | The three functions. |
| `logging_test.go` | `WithLoggerFrom` keeps the destination scope, uses the source logger when there is one, and keeps the destination logger when there is none. |

## Rules for changing it

- Code that an embedding program can reach must log through `Logger(ctx)`, not `ctxscope.GetLogger(ctx)`, or its records go to the process logger instead of the embedder's.
- `Logger` must keep applying the global and context scope to an injected logger, so the two paths log the same fields.
- Never replace the process-wide logger from here. Isolation between embedded runtimes depends on it.
- Read `.agents/rule-details/go.md` for the logging rules. `make test-unit` runs the tests.
