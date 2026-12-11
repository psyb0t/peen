# telegram

A small client for the Telegram Bot API. It long-polls for updates, sends text and documents, and downloads files, with every input and every response bounded and validated. It holds no bot logic: allowlists, commands, sessions and chat state live in `internal/pkg/telegrambot`. It never returns an error that carries the token, the request URL or a response body.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/telegram`.

Importers:

- `internal/pkg/services/control-core/telegram.go` builds the client with `telegram.New(core.Config.TelegramToken)` when `PEEN_TELEGRAM` is on.
- `internal/pkg/telegrambot` uses the wire types (`Update`, `Message`, `Document`, `PhotoSize`, `Voice`) and reaches the client through its own `Client` interface.

It imports nothing else from Peen. Outside the standard library it uses `github.com/psyb0t/aichteeteapee` for header and content type constants and `github.com/psyb0t/ctxerrors` for errors.

## How it works

`New` validates the token and builds a `Client` fixed to `https://api.telegram.org`. The unexported `newClient` takes the endpoint and an `*http.Client` so tests can point at a loopback server. It copies the HTTP client, sets its timeout to `clientTimeout` (65 seconds, the longest poll plus slack), and sets `CheckRedirect` to return `http.ErrUseLastResponse`, so a redirect is never followed and the token-bearing URL never reaches another host.

Every Bot API method goes through `call`:

1. It wraps the context in a per-call timeout: `regularTimeout` (30 seconds), or the poll seconds plus `pollSlack` (15 seconds) for a long poll.
2. `send` sends a `POST` to `<base>/bot<token>/<method>`, reads at most `maxJSONBytes + 1` bytes, closes the body, and fails on a read error, a close error, or an oversize body. It returns the HTTP status with the body.
3. `call` decodes the `{"ok":…,"result":…}` envelope. A status other than 200, or `ok: false`, becomes an `*APIError` carrying the envelope's `error_code` (the HTTP status when the body names none) and `parameters.retry_after`. A 200 whose body does not decode is an invalid response, and an empty `result` is a request failure. `Download` goes through `exchange`, which still treats any status other than 200 as a request failure.

Each method then decodes `result` into its own type and validates it. `GetUpdates` refuses a `null` result and any update whose ID is not in `1..MaxInt64-1` or whose message has a non-positive ID or a zero chat ID. `SendMessage` and `SendDocument` require the returned message to have a positive ID and the chat ID that was requested. `GetFile` requires a valid file ID, a non-negative size, and a file path made only of `/`-separated segments of letters, digits, `_`, `-` and `.`, with no empty, `.` or `..` segment.

`Download` calls `GetFile`, refuses a declared size over the caller's limit before downloading, then sends a `GET` to `<base>/file/bot<token>/<file_path>` with a 30 second timeout and a hard read limit of the caller's `maxBytes`. A file that declares no size is still cut off by the read limit.

Uploads are built in memory as `multipart/form-data` with a `chat_id` field and one file part.

The client has no state beyond the token, the base URL and the HTTP client, so it is safe for concurrent use. It keeps nothing on disk.

### Errors

`errors.go` builds every error from a fixed message and a `commerr` sentinel. Nothing from `net/http`, a `url.Error`, or a response body is ever wrapped, because `net/http` puts the request URL, which contains the token, into its errors.

| Function | Sentinel | When |
| --- | --- | --- |
| `invalidInput` | `commerr.ErrValidationFailed` | a bad token, argument, or request that could not be encoded |
| `sizeFailure` | `commerr.ErrOutOfRange` | an upload, download or JSON response over its limit |
| `invalidResponse` | `commerr.ErrInvalidState` | a response that does not decode or fails validation |
| `requestFailure` | the context's error when it has ended, otherwise `commerr.ErrUnavailable` | transport failure, a failed download, an empty `result` |
| `apiFailure` | `*APIError`, which unwraps to `commerr.ErrPermissionDenied` for 401 and 403, `commerr.ErrConflict` for 409, `commerr.ErrRateLimited` for 429, and `commerr.ErrUnavailable` otherwise | a non-200 status or `ok: false` from a Bot API method |

`APIError` holds only the integer code and the delay Telegram asked for. The envelope's `description` is never kept, because it can echo request data. `telegram.RetryAfter(err)` returns that delay, or zero.

## Main types and functions

- `New(token string) (*Client, error)`: the only exported constructor.
- `(*Client).GetUpdates(ctx, offset, timeoutSeconds)`: long poll for `message` updates only. `offset` may be `-1` (the newest update) or any non-negative value. `timeoutSeconds` is `0..50`.
- `(*Client).SendMessage(ctx, chatID, text)`: text must be valid UTF-8, not blank, and at most 4096 runes.
- `(*Client).SendDocument(ctx, chatID, name, data)`: up to 20 MiB. Empty data is allowed.
- `(*Client).GetFile(ctx, fileID)` and `(*Client).Download(ctx, fileID, maxBytes)`: `maxBytes` is `1..20 MiB`.
- `Update`, `Message`, `Chat`, `User`, `Document`, `PhotoSize`, `Voice`, `File`: the subset of Telegram's wire types Peen reads. Their JSON tags are Telegram's snake_case names, which is why each carries a `tagliatelle` lint exemption.
- `validToken`, `validFileID`, `validFilename`, `validFilePath`, `validEndpoint` (unexported): the input and response checks. `validToken` accepts `<positive decimal id>:<1 to 256 of A-Z a-z 0-9 _ ->`, at most 300 bytes in all.

## Files

| File | What is in it |
| --- | --- |
| `client.go` | `New`, `newClient`, `validEndpoint`, and the shared `call` and `exchange` request path. |
| `constants.go` | The API host, size limits, timeouts, method names and multipart field names. |
| `errors.go` | The error constructors, `APIError`, `RetryAfter`, and the rule against wrapping external errors. |
| `messages.go` | `GetUpdates`, `SendMessage`, `SendDocument`, the multipart body, and response validation. |
| `files.go` | `GetFile` and `Download`. |
| `types.go` | `Client`, the Telegram wire types, and the request bodies. |
| `validation.go` | Token, file ID, filename and file path validation. |
| `helpers_test.go` | The loopback test client, a fake transport, and a bounded multipart reader. |
| `errors_test.go`, `files_test.go`, `messages_test.go`, `validation_test.go` | Tests for error privacy, timeouts, size limits, redirects, path refusal, request shapes and input bounds. |

## Rules for changing it

- Never wrap or log an error from `net/http`, a response body, or the request URL. The token is part of every URL. `assertSafeError` in `errors_test.go` walks the error chain and is the test that holds this. A new failure path gets one of the four constructors in `errors.go`.
- Keep redirects off. `TestRedirectsAreNotFollowed` proves that neither an API call nor a download follows a `Location` header.
- `file_path` comes from Telegram's response and is spliced into a URL, so it is untrusted. Keep `validFilePath` strict. `TestDownloadRefusesUntrustedPaths` lists the shapes it must refuse.
- Every read stays behind a byte limit and every call behind a deadline. A new method goes through `call` or `exchange`, not through `c.http` directly.
- Validate inputs before sending. `TestInputBoundsDoNotSend` asserts that a refused input makes no request.
- The endpoint stays unexported. Production code can only reach `api.telegram.org`.
- Telegram updates are untrusted input. Read `.agents/rule-details/security.md` and `.agents/rule-details/go.md` before changing this package, and `.agents/rule-details/go-tests.md` before changing its tests.
- `make test-unit` runs these tests. They use only loopback HTTP servers and fake transports.
