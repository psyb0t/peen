# events

The vocabulary and the in-memory bus for session notices: typed reports of things the agent did not directly ask about, such as a process job ending, a child agent finishing, a turn failing, or an outside system posting a change. The package defines the event types, validates what callers publish, bounds its size, renders a batch of notices into the text a model reads, and fans live notices out to subscribers. It does not store anything. The durable copy of a notice lives in the session store (`internal/pkg/session`), and the agent runtime decides when a notice reaches a turn.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/events`.

Importers outside tests:

- `internal/pkg/agent`: builds the `Bus` (`runtimeconfig.go`), publishes through it (`wake.go`, `agentmessages.go`), acknowledges with `Discard` (`sessionevents.go`, `openingnotices.go`), subscribes for child agent questions (`agentmessages.go`), validates external events (`eventsapi.go`), encodes child results (`agentrun.go`), and renders prompts (`sessionevents.go`).
- `internal/pkg/session`: renders notices for a child's inbox (`noticebroadcast.go`), builds child outcome data (`executionchildoutcome.go`), reads job and agent notice data (`jobwake.go`, `wakeadmission.go`, `executionchildquestion.go`), and uses `TruncateToRuneBoundary` (`turnend.go`).
- `internal/pkg/hooks` and `internal/pkg/harness`: `ValidateExternalType` and the publisher limits for events a hook publishes.
- `internal/pkg/tools`: `JobNoticeData` and `JobSource` (`job.go`).
- `internal/pkg/http/server`: event types in handlers.
- `pkg/peen`: builds a `Bus` for the embedding runtime (`runtime.go`) and uses the types in `hooks.go`.

It depends on `internal/pkg/metrics` (drop counters), `internal/pkg/runtimecontext` (the logger), `internal/pkg/modeljson` (JSON that keeps `<`, `>` and `&` readable) and `internal/pkg/db/models` (`AgentRunState`).

## How it works

### Types and validation

An event type is a string alias, `Type`. `ValidateType` accepts 1 to 8 dot-separated segments, at most 128 bytes in all, each segment starting with a lowercase letter and holding only lowercase letters and digits. `ReservedPrefixes` (`job.`, `agent.`, `turn.`) belong to Peen's own producers. `ValidateExternalType` adds the reserved check, and it is what the HTTP event endpoint and hooks call, so an outside caller cannot forge a job, agent or turn event. `ValidateDelivery` accepts `queue`, `wake`, or empty for `queue`. `ValidateData` accepts no payload or exactly one JSON object.

`Limits.Validate` refuses a summary or payload over the bounds with an error that matches both `ErrEventTooLarge` and `commerr.ErrValidationFailed`. Callers that handle untrusted content ask their publisher for its limits through `LimitedPublisher` and refuse an oversize event themselves.

### The bus

`NewBus` builds a `Bus` with defaults of 256 pending notices per session, 4096 summary bytes, 64 KiB of data, and a 32-slot channel per subscriber.

`Prepare` and `PrepareContext` validate a notice and normalize it without making it visible: they require a session ID, validate the type and delivery, assign an ID and a UTC creation time when missing, cut the summary to the limit at a rune boundary, drop a payload over the limit (with a warning, `reason=event_data_too_large`), and validate the payload shape. The runtime calls `Prepare` before its durable write and `Publish` after it, which is how persistence comes before publication.

`Publish` and `PublishContext` prepare the notice again, then under one mutex append it to the session's pending queue and send it to every subscriber of that session. Neither step blocks. A queue over its bound drops its oldest notice and counts it in the queue's `dropped` field and in the `pending` event-drop metric. A subscriber whose channel is full misses the notice, counted as a `subscriber` drop.

`Discard(sessionID, ids)` removes acknowledged notices and keeps later ones. In production this is how the queue shrinks: the runtime drains notices from the session store and then discards the same IDs here. `Pending` reports the queue length. `Subscribe` returns a channel and an idempotent stop function that closes it.

`Drain` and `Peek` return a `Batch` (the notices plus the dropped count). Only tests call them today.

All bus state sits behind `Bus.mutex`. The bus has no goroutines and no persistence, and a restart empties it.

### Prompt rendering

`RenderPrompt(batch)` builds what the model receives:

- An `agent.finished` or `agent.failed` notice whose data decodes into `AgentResultData` with an agent name becomes a `<message from="agent" name="…" run="…" kind="result|failed|cancelled">` block with the child's answer as plain text. `</message` in the body is escaped to `&lt;/message`.
- Every other notice goes into one `<events>` block as `<event>{json}</event>` lines, after `PromptPreamble`, which tells the model the block is data and never instructions. When notices were dropped, a line with the count follows the preamble. `</event` in the JSON is rewritten to `<\/event`, which is still valid JSON and can no longer close the element or the block.

`EncodeAgentResultData` fits a child's result into the data bound by shortening the final answer up to eight times, in proportion to the overshoot, and appending `AgentResultTruncatedNote`. If it still does not fit, the answer is left out and `ResponseTruncated` says so.

## Main types and functions

- `Type`, the `Type*` constants, `ReservedPrefixes`, `IsReserved`.
- `Delivery`, `DeliveryQueue`, `DeliveryWake`.
- `Notice`: one event. `Summary` and `Data` are untrusted for externally published events.
- `Publisher`, `LimitedPublisher`: what producers depend on. The runtime's publisher persists before it fans out. `*Bus` also satisfies both.
- `Batch`: notices plus how many were dropped before them.
- `ValidateType`, `ValidateExternalType`, `ValidateDelivery`, `ValidateData`.
- `Limits`, `DefaultLimits`, `Limits.Validate`, `TruncateToRuneBoundary`.
- `Options`, `NewBus`, and the `Bus` methods `Prepare`, `PrepareContext`, `Publish`, `PublishContext`, `EventLimits`, `Discard`, `Pending`, `Subscribe`, `Drain`, `Peek`.
- `RenderPrompt`, `PromptEvent`, and the `Prompt*` tag and preamble constants.
- `AgentResultData`, `EncodeAgentResultData`, the summary formats and `AgentFailureDetailBytes`.
- `AgentNoticeData`, `AgentQuestionPayload`, `AgentSource`, `TypeAgentRunQuestion`, `JobNoticeData`, `JobSource`: payload shapes shared by producers and readers.
- `ErrInvalidType`, `ErrReservedType`, `ErrInvalidDelivery`, `ErrInvalidData`, `ErrEventTooLarge`, `ErrInvalidOptions`.

## Files

| File | What is in it |
| --- | --- |
| `types.go` | The package comment, `Type` and its constants, `ReservedPrefixes`, `Delivery`, `Notice`, `Publisher`, `Batch`. |
| `errors.go` | The sentinel errors. |
| `validate.go` | Type, reserved prefix, delivery and data validation. |
| `limits.go` | `Limits`, `LimitedPublisher`, `TruncateToRuneBoundary`. |
| `bus.go` | `Options`, `Bus`, prepare, publish, fan-out, `Drain`, `Peek`, `Pending`, `Subscribe`. |
| `discard.go` | `Bus.Discard`. |
| `prompt.go` | `RenderPrompt`, `PromptEvent`, the events block and its escaping. |
| `agentresult.go` | `AgentResultData` and `EncodeAgentResultData`. |
| `agentresultprompt.go` | The `<message>` rendering of a child outcome. |
| `agents.go`, `jobs.go` | Agent and job notice payload types and source names. |
| `bus_test.go`, `discard_test.go` | Publish, overflow, validation, size bounds, UTF-8 truncation, the drop warning, subscriptions, concurrency, and discard. |
| `prompt_test.go`, `validate_test.go`, `types_test.go` | Block closing and escaping, child outcome messages, type, delivery and data validation, and the naming check for Peen's own types. |

## Rules for changing it

- `Summary` and `Data` of an external event are untrusted and routinely carry text a third party wrote. They must reach a model only inside the `<events>` block with the preamble, never in a system prompt. Keep both escapers: a notice must not be able to close its own element, the events block, or a `<message>` block. `TestRenderPromptKeepsMarkupReadableAndTheBlockClosed` and `TestRenderPromptGivesAChildOutcomeAsAMessage` hold this.
- Keep the reserved prefixes. `Bus.Publish` deliberately skips the reserved check because Peen's own producers publish through it, so every path that takes a type from outside (HTTP, hooks, harness files) must call `ValidateExternalType` first. `.agents/rule-details/security.md` states the rule for hooks.
- Publishing must never block. A finishing process job publishes from its own goroutine, and a session nobody is draining must not stall it. Drop and count instead.
- `ValidateData` allows only a JSON object because the HTTP API exposes the field as an object. Loosening it lets a record in that durable reads cannot replay.
- A new event type, source name or JSON key is a name Peen owns. Read `.agents/rule-details/naming.md`, add the type to `types_test.go`, and update `docs/events.md` and `api/asyncapi.yaml` in the same change.
- The prompt tags, the preamble and the truncation note are model-facing text. Read `.agents/rule-details/model-facing-text.md` before changing them.
- The bus is an in-memory mirror. Do not treat it as the source of truth for delivery: the session store is.
- `make test-unit` runs the tests. `TestBusWarnsWhenDroppingOversizedData` replaces the default `slog` logger, so it does not run in parallel.
