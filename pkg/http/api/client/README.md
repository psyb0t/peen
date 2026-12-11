# client

Package `client` is generated. It is the public Go client for Peen's REST API under `/api/v1`, for a program that talks to a Peen controller running somewhere else. An in-process caller uses `pkg/peen` instead.

- Source: `api/api.yml`, the same document the server is generated from.
- Generator: `oapi-codegen`, configured in `config.yaml` and run by the directive in `gen.go`.
- Output: `client.gen.go`.
- Rebuild: `make generate`.

Never edit `client.gen.go`. Change `api/api.yml` and regenerate. The rules are in [`.agents/rule-details/generated-code.md`](../../../../.agents/rule-details/generated-code.md).
