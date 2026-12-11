# telegramstore

The durable state of the Telegram bot: which session each chat talks to, the chat's model, reasoning effort and appended system prompt, and which delivered notification message belongs to which cron run. It is a thin layer over two SQLite tables. It decides nothing about who may use a chat or a session. `internal/pkg/telegrambot` does that with the allowlists and the session registry.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/telegramstore`.

Importers:

- `internal/pkg/services/control-core/telegram.go` calls `telegramstore.New(core.Handle)`.
- `internal/pkg/telegrambot` holds the `*Store` in `Options.Store` and calls every method.

It depends on `internal/pkg/db` (the `*db.Handle`), `internal/pkg/db/models` (`TelegramChat`, `TelegramMessage`, `CronRun`) and the generated `internal/pkg/db/repositories`.

## How it works

`New` wraps the handle's gorm connection in the generated query set. The store has no state of its own and no locking. Every method is one or two queries on the controller's main SQLite database.

Tables, created by migrations `0000029` and `0000030` in `internal/pkg/db/migrations/sqlite`:

- `telegram_chats`: primary key `chat_id`, a `session_id` foreign key to `sessions`, and `model`, `reasoning_effort`, `system_prompt`, `updated_at`.
- `telegram_messages`: primary key (`chat_id`, `message_id`), and a nullable `cron_run_id` foreign key to `cron_runs`.

Errors come back wrapped with `ctxerrors`. A missing row matches `commerr.ErrNotFound` and a duplicate key matches `commerr.ErrAlreadyExists`, because `internal/pkg/db/errormap.go` maps gorm's errors to those sentinels and the database opens with `TranslateError`.

Nothing in the package deletes rows.

## Main types and functions

- `New(handle *db.Handle) (*Store, error)`: refuses a nil handle with `commerr.ErrRequiredFieldNotSet`.
- `(*Store).Chat(ctx, id)`: reads one chat row. A zero ID is refused.
- `(*Store).SaveChat(ctx, chat)`: upserts a copy of the row with `UpdatedAt` set to now. It refuses a nil chat, a zero chat ID, or a nil session ID. The caller's struct is not modified.
- `(*Store).BindNotification(ctx, chatID, messageID, runID)`: inserts one (`chat_id`, `message_id`) to cron run binding. It uses `Create`, not an upsert, so an existing pair is never rebound to another run and the call fails with `commerr.ErrAlreadyExists`.
- `(*Store).ReplySession(ctx, chatID, messageID)`: finds the binding for the pair, loads its cron run, and returns that run's session ID. It returns `commerr.ErrNotFound` when the pair is unbound, the binding has no run, or the run has no session.

## Files

| File | What is in it |
| --- | --- |
| `store.go` | The whole package: `Store`, `New`, and the four methods. |

The package has no test files of its own. `internal/pkg/telegrambot/notifications_test.go` exercises every method against a real SQLite file (`TestTelegramCronRepliesUseSavedChatMessagePair`, `TestTelegramBindingAndChatStoreValidateKeys`).

## Rules for changing it

- `BindNotification` must stay insert-only. A reply to a notification selects a session, and the bot trusts that the pair it looks up was written once by the controller. Rebinding would let a later message redirect an earlier one.
- `ReplySession` looks up by chat ID and message ID together. Never look up by message ID alone: message IDs repeat across chats, and the chat ID is what keeps one chat from reaching another chat's run.
- The store returns a session ID without checking policy. Callers must pass it through `control.Registry.ValidateWorkspaceSession` before using it, as `telegrambot` does.
- Callers tell "not found" from a real failure with `errors.Is(err, commerr.ErrNotFound)`. Keep the wrapped gorm error in the chain.
- The repositories are generated. Change a model or the schema through `.agents/rule-details/database.md` and `make generate`, not by editing `internal/pkg/db/repositories`.
- Read `.agents/rule-details/security.md` before changing how bindings resolve.
- `make test-unit` runs the `telegrambot` tests that cover this package.
