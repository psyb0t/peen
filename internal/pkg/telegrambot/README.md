# telegrambot

The Telegram bot's engine. It polls Telegram for updates, drops everything outside the chat and user allowlists, gives each allowed chat its own workspace directory and session, runs chat commands, turns text and attachments into a turn on that session, and sends the answer back. It also delivers cron notifications and routes a reply to one of them into that cron run's session. It does not talk HTTP to Telegram itself (`internal/pkg/telegram` does), it does not store chat state (`internal/pkg/telegramstore` does), and it does not run turns (it calls a `Runner`).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/telegrambot`.

Importers:

- `internal/pkg/services/control-core/telegram.go` builds the `Engine` in `prepareTelegram` and stores it in `control.Core.Telegram` as a `control.TelegramController`. `closeCore` in `controlcore.go` calls `Close`.
- `internal/pkg/services/control-telegram` calls `core.Telegram.Run(ctx)`.
- `internal/pkg/cronscheduler` calls `NotifyCron` through the `control.CronNotifier` interface.

It depends on `internal/pkg/telegram` (wire types), `internal/pkg/telegramstore`, `internal/pkg/control` (`ConversationRequest`, `ConversationResult`, `OpenResult`, workspace file types, `CronNotification`), `internal/pkg/config` (`TelegramPolicy`), `internal/pkg/agent` (`MessageRequest`, `MessageImage`, `MessageSystemPrompt`), `internal/pkg/session` (`IsSessionBusy`) and `internal/pkg/db/models`.

In production the `Client` is `*telegram.Client`, the `Runner` is a `control.Conversation`, `Sessions` is the `control.Registry`, and `SessionReader` is the session store.

## How it works

### Construction

`New` requires every dependency and at least one allowed chat. It resolves the configured workspace through `Sessions.ResolveWorkspace` and keeps the canonical path, clones the allowlist maps and the model list, and fills limits that are zero or negative with defaults: 262144 message bytes, 65536 system prompt bytes, 20 MiB files (also the hard ceiling), 5 MiB images. A message carries at most one photo, so there is no image count limit.

### Polling

`Run` may be called once. It first calls `GetUpdates(ctx, -1, 0)` and sets the offset past whatever comes back, so updates queued while Peen was down are discarded. A failure of that first call ends `Run` with an error. After that it long-polls with a 30 second timeout. A failed poll is logged with `reason=pollFailed` and retried after one second, or after the delay Telegram asked for when it rate limited the bot (`telegram.RetryAfter`), capped at one minute. `Run` returns nil when its context ends.

`consumeUpdates` advances the offset past each update and passes it to `Handle`. A rejected update is logged with `reason=updateRejected` and nothing else, so the log never carries message content.

### Admission

`Handle` runs on the polling goroutine and must stay fast:

1. `allowed` drops a nil message, a non-positive message ID, a missing sender, any bot, a chat that is not in `Policy.Chats`, and, when `Policy.Users` is not empty, a sender that is not in it. With an empty user list the sender only needs a positive ID. A dropped update gets no reply and no log line.
2. A message whose text plus caption exceeds `MaxMessageBytes` is rejected with an error and no reply.
3. `/cancel` and `/status` are answered here, under the mutex, from the `active` map: `/cancel` calls the chat's cancel function.
4. A chat that already has a task gets the busy reply.
5. Otherwise the chat's cancel function goes into `active`, and `process` starts on its own goroutine.

So each chat has at most one task, and turns never block polling.

### One task

`process` runs `handleMessage`, recovers a panic, and always removes the chat from `active`. On an error with a live context it replies "The workspace session already has a running turn." when `session.IsSessionBusy` matches, and "The request failed." otherwise. The underlying error is not logged, only `reason=requestFailed`.

`handleMessage`:

1. `/help` is answered at once.
2. `chat` loads or creates the chat's state. `chatWorkspace` re-resolves the configured workspace and refuses it if the canonical path changed, opens it with `os.OpenRoot`, creates `chat_<chat id>` with mode `0750` (the sign of the ID stays in the name), refuses anything that is not a real directory, and resolves the result through the workspace policy again. An existing chat row is validated with `Sessions.ValidateWorkspaceSession` and must still match that workspace and the configured agent space. A new chat opens a session with `Sessions.Open` and saves the row.
3. The command is the first space-separated token with any `@botname` suffix removed, so `/cancel@botname`, as a group chat sends it, matches `/cancel`. Any other text starting with `/` goes to `command`: `/model`, `/effort`, `/system`, `/fetch`, or the unknown command reply.
4. `messageSession` picks the session. A reply to a message bound by `NotifyCron` selects that cron run's session, after `ValidateWorkspaceSession`. Anything else uses the chat's own session.
5. `messageRequest` uses the caption when there is one, otherwise the text, then `attachUploads` downloads each attachment, writes it to `uploads/<uuid>-<sanitized name>` through `Sessions.WriteWorkspaceFile`, and appends `Saved file: <path>` to the message. A photo is also attached as an image after `http.DetectContentType` confirms an `image/` type. `applySettings` adds the chat's model, reasoning effort and system prompt. The system prompt is always appended, never a replacement, so Peen's base prompt stays in every turn.
6. `Runner.Run` runs the turn. The result text, or "The turn completed without text." when it is empty, goes back through `sendText`, which splits at the last newline within each 4096 runes.

### Cron notifications

`NotifyCron` refuses a chat outside the allowlist or a nil run or session ID, validates the session, sends the text in chunks, and binds every delivered message ID to the run with `Store.BindNotification`.

### Lifecycle and locking

One mutex guards `active`, `started`, `closed` and `cancel`. `workers` counts `Run`, every `process` goroutine and every in-flight `NotifyCron`. `Close` sets `closed`, cancels the poll and every active task, and waits for `workers`. After `Close`, `Run`, `Handle` and `NotifyCron` return an error.

## Main types and functions

- `Options`: dependencies, the allowlist policy, the workspace, the agent space, the model list and the limits.
- `Client`, `Runner`, `Sessions`, `SessionReader`: the interfaces the engine needs, so tests can use a fake Telegram client and a fake runner with the real registry and stores.
- `New(options) (*Engine, error)`, `(*Engine).Run(ctx)`, `(*Engine).Close()`.
- `(*Engine).Handle(ctx, update)`: admission for one update. Exported for tests and for `consumeUpdates`.
- `(*Engine).NotifyCron(ctx, notification)`: implements `control.CronNotifier`.
- `allowed`: the allowlist check. Every path into a session passes it or `NotifyCron`'s chat check.
- `chatWorkspace`, `createChatDirectory`, `validateChat`: the per-chat directory and the checks that it and its session are still what the operator configured.
- `messageSession`: the only place a session other than the chat's own is selected.
- `attachFile`, `safeFilename`: attachment limits and the filename sanitizer (letters, digits, `.`, `_`, `-`, at most 128 bytes, `attachment` when nothing is left).
- `splitText`: rune-based chunking for the 4096 limit.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | The package comment, the four interfaces, `Options` and `Engine`. |
| `constants.go` | Limits, directory names, reply texts, command names and the help text. |
| `engine.go` | `New`, limit defaults, `Run`, startup discard, `Close`, `allowed`, `Handle`, `process`, `consumeUpdates`. |
| `messages.go` | `handleMessage`, chat load and validation, session selection, `sendText`, `splitText`, `messageRequest`, `applySettings`. |
| `commands.go` | `/model`, `/effort`, `/system`, `/fetch` and saving a setting. |
| `files.go` | The chat directory, incoming attachments and filename sanitizing. |
| `notifications.go` | `NotifyCron` and the reply binding. |
| `helpers_test.go` | The fake Telegram client and a fixture with a real SQLite database, session store and registry. |
| `messages_test.go`, `files_test.go`, `notifications_test.go`, `security_test.go` | Settings, allowlists, busy and cancel, uploads and `/fetch` confinement, symlinked chat directories, text splitting, startup discard, cron replies, and refusal of a stored system session. |

## Rules for changing it

- Telegram updates are untrusted input. The allowlists are the only key to this door and there is no allow-all mode: `New` refuses an empty chat list. Keep `allowed` first in `Handle`, and keep dropped updates silent.
- Never take a session selector from message text. A session is chosen only from the chat's stored row or from a (`chat_id`, `message_id`) binding the controller wrote, and both pass `ValidateWorkspaceSession`, which refuses the system session and rechecks workspace policy. `TestTelegramStoredSystemSessionIsRefused` holds this.
- Reach files only through `Sessions.ReadWorkspaceFile` and `Sessions.WriteWorkspaceFile`. `TestTelegramUploadsAndFetchUseWorkspaceConfinement` proves traversal and escaping symlinks are refused.
- Keep the chat directory checks: re-resolve the workspace on every message, create under `os.Root`, refuse a symlink (`TestTelegramRefusesRedirectedChatDirectories`), and keep the sign in the directory name so a group and a user never share a directory.
- Keep the chat's system prompt in `PromptModeAppend`. Replacing the base prompt would remove the line that marks tool output as untrusted.
- Do not log message text, file names, or the errors of a failed request. The existing log lines carry a `reason` only.
- `Handle` runs on the polling goroutine. Anything slow belongs in `process`.
- Register every new goroutine or externally called method with `workers` under the mutex, or `Close` will return while it still runs.
- Reply texts and the commands are user-visible and listed in `docs/telegram.md`. Change both together, with the CHANGELOG.
- Read `.agents/rule-details/security.md`, `.agents/rule-details/go.md` and `.agents/rule-details/go-tests.md` first.
- `make test-unit` runs the tests. They need no Docker and no network.
