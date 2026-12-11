# control-telegram

`control-telegram` (Go package `controltelegram`) is the Servicepack service that runs the controller's Telegram polling. It is a thin lifecycle wrapper: it waits for `control-core`, and when `PEEN_TELEGRAM` is on it runs the bot that `control-core` built. It does not create the Telegram client, read the token, or decide which chats are allowed. That happens in `control-core`, `internal/pkg/telegram`, and `internal/pkg/telegrambot`.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/services/control-telegram`.

Only the generated `internal/pkg/services/services.gen.go` imports it, to register `controltelegram.New` under `control-telegram`.

It depends on `internal/pkg/control` for the shared handoff, the `Core`, and the service names.

## How it works

`New` takes the process-wide handoff from `control.SharedHandoff()`.

`Dependencies()` returns `control-core`, so the service manager starts this service after `control-core` is ready.

`Run` waits for the published core with `handoff.Await`. If `core.Config.Telegram` is false it blocks until the context ends and returns nil. In that case `core.Telegram` is nil, so the check must come before any use of it. Otherwise it logs `Telegram polling started` and calls `core.Telegram.Run(ctx)`. An error from the bot is wrapped and returned, which stops the controller.

`Stop` only logs. The bot is closed by `control-core` in `closeCore`, through `core.Telegram.Close()`.

The service has no `Ready` channel, so the service manager treats it as ready once its goroutine has started.

## Main types and functions

- `ServiceName`: `control-telegram`, from `control.TelegramServiceName`.
- `ControlTelegram`, `New()`: the service and its constructor.
- `(*ControlTelegram).Name`, `Dependencies`, `Run`, `Stop`: the service manager contract.

## Files

| File | What is in it |
| --- | --- |
| `controltelegram.go` | The whole service. There is no test file in this directory. |

## Rules for changing it

- Keep it a wrapper. The client, the policy, and the bot are built in `control-core`, before the core is published, so a bad Telegram setting fails startup.
- Keep the `core.Config.Telegram` check ahead of `core.Telegram`. The field is nil when Telegram is off.
- Never log the bot token. This service does not hold it and must not start to.
- Do not import a sibling service, and do not close the bot here.
- The bot is an outside-input entry point. Read `.agents/rule-details/security.md` and `.agents/rule-details/go.md` first. User documentation is `docs/telegram.md`.
- `make test-unit` covers the Telegram packages. This wrapper runs only in suites that start a whole controller, such as `make test-api`.
