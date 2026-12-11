# api

Package `api` holds Peen's two public wire contracts and embeds one of them. `api.yml` is the OpenAPI 3.1.0 document for the REST API mounted under `/api/v1`, and `asyncapi.yaml` is the AsyncAPI 3.0.0 document for the WebSocket at `/ws/v1`. The only Go in the directory is `spec.go`, which embeds `api.yml` as `Spec`. The directory holds no handlers, no generated code, and no Go types for the contract: those live in the packages generated from these two files.

## Where it sits

Import path: `github.com/psyb0t/peen/api`. It imports only `embed`.

One Go file imports the package: `internal/pkg/http/server/validation.go`, which loads `Spec` with kin-openapi and validates every request to a declared route against it.

Everything else reads the two files from disk, not through Go:

| Reader | File | What it produces |
| --- | --- | --- |
| `internal/pkg/http/api/gen.go` (oapi-codegen) | `api.yml` | `internal/pkg/http/api/api.gen.go`, the strict standard-library server and its models |
| `pkg/http/api/client/gen.go` (oapi-codegen) | `api.yml` | `pkg/http/api/client/client.gen.go`, the public Go client |
| `web/package.json` `generate:api` and `prebuild` (openapi-typescript, through `scripts/web/run.sh`) | `api.yml` | `web/src/lib/api/generated.ts` |
| `scripts/make/docs_prepare.py` and `docusaurus-plugin-openapi-docs` | `api.yml` | the REST reference pages on the documentation site and the downloadable `reference/api.yml` |
| `internal/pkg/http/wsapi/gen.go` (gen-asyncapi) | `asyncapi.yaml` | `internal/pkg/http/wsapi/wsapi.gen.go`, the frame types and strict codecs |
| `internal/pkg/http/server/webgen.go` (gen-asyncapi, TypeScript) | `asyncapi.yaml` | `web/src/lib/ws/generated.ts` |

## How it works

`api.yml` is hand-written. `.agents/rule-details/http-api.md` describes a planned move to a spec generated from Go in `cmd/apigen`; until that lands this file is the single source.

- `info.description` carries the rules every REST operation shares: the base path, bearer authentication, the `X-Session-ID` header, the JSON body rules, the error envelope and the table of error codes, and paging.
- `servers` has one entry, `/api/v1`. `security` lists `bearerAuth` and the empty requirement, because the token is required only when the deployment sets `PEEN_API_TOKEN`.
- `tags` has 10 entries, and every operation has exactly one.
- `paths` has 40 paths and 44 operations: 34 `GET`, 7 `POST`, 2 `DELETE`, and 1 `PUT`. Every operation has an `operationId`, a `summary`, a `description`, and an `x-codeSamples` curl example. Every operation declares `401`, `406`, and `500`, and every operation that takes `X-Session-ID` also declares `400` and `404`.
- `components` has 1 security scheme, 2 response headers (`SessionID`, `RequestID`), 13 parameters, 7 shared error responses that all carry the `Error` schema, and 76 schemas. Every object schema sets `additionalProperties: false`.

The server uses the document twice. The generator turns it into routes and types at build time, and `specValidator` in `internal/pkg/http/server/validation.go` checks each live request against the embedded copy. The generated binder does not enforce ranges, enums, or unknown body fields, so those checks come from the embedded spec at run time. A path or method the spec does not declare passes the validator untouched and is answered by the generated `http.ServeMux`.

`asyncapi.yaml` is also hand-written. It declares one server, one channel (`socket`, address `/ws/v1`), two channel messages, and two operations: `sendMessage` (the client sends `messageSend`) and `receiveEvents` (the client receives `serverEvent`). `components.schemas` has 100 schemas:

- `MessageSend` and `MessageSendData`, the only client frame.
- `ServerEvent`, a `oneOf` with `discriminator: type` over 38 frame schemas: the two unsequenced acknowledgements (`message.completed`, `message.failed`), the three `content_block_*` stream frames, the root turn and session frames, `notice.created`, and 16 `agent.run.*` frames.
- Shared payload shapes such as `Metadata`, `ToolUse`, `ToolResult`, `ProviderRetry`, `UserMessage`, `Notice`, and `SessionNotice`.

Each frame schema repeats the same envelope: `id`, `type` (a `const`), `data`, `timestamp`, `metadata`, and `triggeredBy`. The `content_block_*` payloads keep snake_case names because they follow the Anthropic Messages stream format, which Peen does not own.

`asyncapi.yaml` is not embedded. Nothing validates frames against the YAML at run time. The server checks its outgoing frames against the generated `wsapi` types instead.

## Main types and functions

- `Spec []byte`: `api.yml` exactly as written, embedded with `//go:embed`. It is plain text, not the generator's compressed blob (`embedded-spec: false` in the oapi-codegen config), so secret scanning and reviewers read the same bytes.

## Files

| File | What is in it |
| --- | --- |
| `api.yml` | The OpenAPI 3.1.0 REST contract and the source of the REST reference on the documentation site. |
| `asyncapi.yaml` | The AsyncAPI 3.0.0 WebSocket contract. |
| `spec.go` | The package clause and the embedded `Spec`. |

## Rules for changing it

- Read `.agents/rule-details/http-api.md` first. It holds the procedure for changing an endpoint and for changing a frame. `.agents/rule-details/generated-code.md` covers the outputs.
- Paths, schemas, status codes, error codes, frames, and event types are public. Removing or renaming one, or tightening what a request accepts, is a breaking change. See `.agents/rule-details/versioning.md`.
- After any edit, run `make generate` and commit both specs' outputs with the source. CI runs `make generate` and fails on a diff.
- Never put `description` or another key beside a `$ref` in `api.yml`. kin-openapi refuses sibling keys, and the server loads this document with kin-openapi to build its request validator.
- `api.yml` is the REST reference. Every operation needs one tag from the top-level list, a summary, a description that states ordering, paging, and each error status and code, and an `x-codeSamples` curl example in the shape the others use. Every parameter, body, response, schema, and property needs a `description`. Run `make docs-build` after changing it; a broken page or link fails that build.
- Keep `additionalProperties: false` on request bodies. The run-time validator is what rejects unknown fields, and it can only reject what the schema closes.
- A new server frame must be added to the `ServerEvent` `oneOf` in `asyncapi.yaml`, with a `const` `type`. The generated `wsapi.ServerEvent` rejects a `type` the union does not list, so a frame left out fails the server's outgoing contract check in `internal/pkg/http/server/framecontract.go`, which logs the mismatch and still sends the frame.
- Give every inline enum and inline object in `asyncapi.yaml` a `title`. gen-asyncapi names the Go type after the title, and falls back to a name built from the parent schema and property when there is none.
- Add no second spec source and no hand-written spec fragments. Do not add routes outside `api.yml`.
- Nothing in this directory has its own test. `make test-unit` covers the validator and the frame contract in `internal/pkg/http/server`, and `make test-api` exercises both contracts against the production image.
