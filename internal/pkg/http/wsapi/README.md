# wsapi

Package `wsapi` is generated, apart from one small hand-written file. It holds the Go types for Peen's WebSocket contract, with strict JSON decoding and validation.

- Source: `api/asyncapi.yaml`.
- Generator: `gen-asyncapi`, configured in `config.yaml` and run by the directive in `gen.go`.
- Output: `wsapi.gen.go`.
- Rebuild: `make generate`.

Never edit `wsapi.gen.go`. Change `api/asyncapi.yaml` and regenerate. The rules are in [`.agents/rule-details/generated-code.md`](../../../../.agents/rule-details/generated-code.md) and [`.agents/rule-details/http-api.md`](../../../../.agents/rule-details/http-api.md).

## Hand-written files

| File | What is in it |
| --- | --- |
| `messageschema.go` | `MessageSendData.MarshalJSON`, which keeps an explicitly supplied empty schema object. |
| `messageschema_test.go` | Tests for `messageschema.go`. |
