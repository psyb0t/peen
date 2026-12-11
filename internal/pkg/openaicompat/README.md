# openaicompat

Package `openaicompat` translates the OpenAI Chat Completions wire format into one Peen conversation turn and back. It is an `http.Handler` for two paths, `GET /models` and `POST /chat/completions`, served under `/openai/v1` when `PEEN_OPENAI_API=true`. It is not a model proxy: every request runs a coding agent turn in a session's worker, with Peen's own tools. It does not authenticate, set deadlines, or check workspace policy itself, and it offers no client-executed tool calls. The user documentation is [docs/openai-api.md](../../../docs/openai-api.md).

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/openaicompat`.

Importers:

- `internal/pkg/services/control-api/controlapi.go` calls `New` with a `control.Conversation` as `Runner`, `core.Runtime` as `Models`, and the limits from configuration: `DefaultModel`, `OpenAIWorkspace`, `WebSocketReadLimit()` as the body limit, `MaxImagesPerMessage`, `MaxImageBytes`, and `MaxOutputSchemaBytes`.
- `internal/pkg/http/server/openai.go` mounts the handler behind `Server.authenticate` with the `/openai/v1` prefix stripped, after `prepareLongResponse` clears the write deadline. It calls `WriteInternalError` when that setup fails.
- `internal/pkg/http/server/middleware.go` calls `WriteUnauthorized` so a rejected request under `/openai/v1` gets the OpenAI error envelope.

Inside Peen the package depends on `internal/pkg/control` (`ConversationRequest`, `ConversationResult`), `internal/pkg/agent` (`MessageRequest`, `MessageImage`, `ModelAPI`, `ValidateOutputSchema`, `ErrTurnTimeout`), `internal/pkg/session` (`FeedItem`, `AgentSpaceConflictError`, `IsSessionBusy`), and `internal/pkg/http/api` (`TurnState`).

## How it works

A `POST /chat/completions` request goes through these steps in `handler.complete`:

1. `readRequest` requires `Content-Type: application/json` (else 415), wraps the body in `http.MaxBytesReader` (over the limit is 413), decodes one JSON value, and refuses trailing data.
2. `selectSession` picks the target. `X-Peen-Session-ID` must be a 36-character non-nil UUID and continues that session. Otherwise `X-Peen-Workspace`, or the configured default workspace, opens or resumes that workspace's session. A repeated header is refused. The agent space is never taken from the request.
3. `validateOptions` refuses any non-null `tools`, `tool_choice`, `functions`, or `logprobs`, an `n` other than 1, a model that is not in the configured catalogue, and an unknown `reasoning_effort`. Unknown fields are ignored.
4. `requestedSchema` maps `response_format`: `text` means none, `json_object` means `{"type":"object"}`, and `json_schema` is validated with `agent.ValidateOutputSchema` against the byte limit.
5. `mapMessages` builds the turn message. The last message must have role `user` and non-blank text. `developer` is treated as `system`. It always runs with only the last message, stored as `Message`. For a workspace request, `ConversationRequest.CreatedMessage` is a builder that runs it again with the whole history. `control.Conversation` calls the builder only when the open is about to create the session, inside the store transaction, so a history problem (returned as `historyError`, which `runnerError` turns back into the field's 400) refuses the request and creates no session, and an existing session never checks the history. With the history, system messages are joined into an appended system prompt, and earlier user and assistant messages are XML-escaped into a `<priorConversation>` block placed before the last message.
6. `Runner.Run` runs the turn with the request's context, so a client disconnect cancels the wait.
7. `streamWriter.answer` writes the result, or `streamWriter.fail` writes the error.

Images are accepted only as base64 `data:` URLs on user messages. `decodeImage` checks the declared type against PNG, JPEG, GIF, and WebP, bounds the encoded length before decoding, decodes strictly, bounds the decoded size, and requires `http.DetectContentType` to agree with the declared type. Each image leaves an `[Attached image N]` placeholder in the text. `MaxImages` counts every image parsed for the request.

Streaming (`"stream": true`) sets `ConversationRequest.OnEvent` to `streamWriter.observe`. It forwards only root-session `content_block_delta` events whose delta type is `text_delta`, as `chat.completion.chunk` frames. It ignores child agent events and thinking deltas. When a response format was requested it forwards nothing during the turn, so no unvalidated draft reaches the client, and the validated JSON is sent as one chunk at the end. `finish` sends the final chunk with `finish_reason` and `usage`, then `data: [DONE]`. The `X-Peen-Session-ID` response header is set before the first byte is written.

Errors use the OpenAI envelope `{"error":{"message","type","code"}}` with fixed messages. `runnerError` maps the runner's error class to a status: 403, 404, 409 for a busy session or an agent space conflict, 504 for a timeout, 400 for validation, and 500 otherwise. Before the stream starts, a failure is a plain JSON response with that status. After it starts, the status is already 200, so the failure is a last chunk with `finish_reason: "error"` and the envelope under `x-peen`.

The handler is stateless. `streamWriter` is one value per request, and `control.Conversation` calls `OnEvent` on the goroutine that called `Run`, so the writer needs no lock.

## Main types and functions

| Name | What it is |
| --- | --- |
| `New(Dependencies) (http.Handler, error)` | Builds the handler. Refuses a nil `Runner` or `Models`, a non-positive body or image byte limit, and negative counts. |
| `Dependencies` | `Runner`, `Models`, `DefaultModel`, `DefaultWorkspace`, and the four limits. |
| `Runner` | Runs one turn. `*control.Conversation` implements it. |
| `WriteUnauthorized`, `WriteInternalError` | The 401 and 500 envelopes for the mounting server. |
| `handler.serve` | Routes the two paths and answers 405 with `Allow`, or 404. |
| `handler.mapRequest` | Builds the `ConversationRequest`, including `CreatedMessage`. |
| `handler.mapMessages`, `assembleHistory`, `parseMessage`, `parseParts` | Message and history mapping. |
| `handler.decodeImage`, `imageDataURLParts` | Image validation. |
| `requestedSchema` | `response_format` mapping. |
| `runnerError`, `invalidField` | Error mapping. `invalidField` names the offending field and nothing else. |
| `resultText`, `resultFinishReason`, `resultUsage` | Result mapping. A turn that is neither completed nor length-limited is `turnFailed`. A structured request without valid output is `outputValidationFailed`. |
| `streamWriter` | Per-request SSE writer: `observe`, `text`, `finish`, `fail`, `write`, `frame`. |

## Files

| File | What is in it |
| --- | --- |
| `handler.go` | `New`, routing, `complete`, `listModels`, `writeJSON`, the exported error writers, `streamWriter.answer`. |
| `request.go` | Body reading, session selection, option validation, `response_format`. |
| `messages.go` | Message, history, and content part mapping. |
| `images.go` | Data URL parsing and image checks. |
| `stream.go` | SSE streaming. |
| `response.go` | Result text, finish reason, usage. |
| `errors.go` | `invalidField` and `runnerError`. |
| `types.go` | `Runner`, `Dependencies`, and the OpenAI wire types. |
| `constants.go` | Paths, header names, roles, error codes and messages, SSE framing. |
| `helpers_test.go`, `constants_test.go` | A function-backed `Runner`, a fixed model catalogue, and request helpers. |
| `handler_test.go`, `request_test.go`, `images_test.go`, `stream_test.go`, `structuredoutput_test.go` | Handler tests through `httptest`, including one real server test for client disconnect. |

## Rules for changing it

- Read `.agents/rule-details/security.md` and `.agents/rule-details/http-api.md` first. OpenAI requests are untrusted input.
- Reach sessions only through the `Runner`, which goes through the `control.Registry` paths that refuse the system session and recheck workspace policy. Do not resolve a workspace or session here, and never take a session selector from message text. Selectors come from the two headers only.
- Never set `System`, `To`, or `Origin` on the mapped `agent.MessageRequest`, and never accept an agent space, image, mount, network, or capability from the client.
- Error responses carry fixed messages. Do not put an error's text into a response. The one exception is `AgentSpaceConflictError`, whose text is written for clients. The tests assert that a private path and a token-like string in the runner's error never reach the body.
- Never fetch a remote image. Only `data:` URLs are accepted, and the detected content type must match the declared one.
- Do not stream text for a request with a response format. Only the validated output may reach the client.
- Forward only root-session text deltas. Thinking and child agent text stay out of the stream.
- The JSON names here are OpenAI's snake_case names. Peen's own names on this surface (error codes, `x-peen`, the `X-Peen-` headers) follow Peen's naming rule.
- A change to accepted fields, error codes, or streaming behavior updates `docs/openai-api.md`, `docs/troubleshooting.md` for a new error code, and the CHANGELOG in the same change.
- Tests run with `make test-unit`. The mounted route, with authentication and the real conversation runner, is covered by `make test-api`.
