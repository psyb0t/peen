# api

Package `api` is generated. It holds the Go model types, the `http.ServeMux` router, and the strict server interface for Peen's REST contract.

- Source: `api/api.yml`.
- Generator: `oapi-codegen`, configured in `config.yaml` and run by the directive in `gen.go`.
- Output: `api.gen.go`.
- Rebuild: `make generate`.

Never edit `api.gen.go`. Change `api/api.yml` and regenerate. The rules are in [`.agents/rule-details/generated-code.md`](../../../../.agents/rule-details/generated-code.md) and [`.agents/rule-details/http-api.md`](../../../../.agents/rule-details/http-api.md).
