# repositories

Package `repositories` is generated. It is the typed query layer over Peen's SQLite tables, and every `*.gen.go` file in it is written by gorm/gen.

- Source: the structs in `internal/pkg/db/models` and the querier interfaces in `cmd/repogen`.
- Generator: `cmd/repogen`, run by the directive in `gen.go`.
- Output: every `*.gen.go` file in this directory.
- Rebuild: `make generate`.

Never edit a `*.gen.go` file. A query the typed builder cannot express is added to `cmd/repogen`, not here. The rules are in [`.agents/rule-details/database.md`](../../../../.agents/rule-details/database.md) and [`.agents/rule-details/generated-code.md`](../../../../.agents/rule-details/generated-code.md).
