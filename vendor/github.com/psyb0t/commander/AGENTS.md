# AGENTS.md

Commander is a Go library (`github.com/psyb0t/commander`) that wraps `os/exec` with process lifecycle management, real-time output streaming, graceful termination and a mock for tests. It is a single package at the repo root.

## Commands

Docker and Make are the only host requirements. Every Go command runs in the `Dockerfile.dev` image through `DEV_RUN` in the `Makefile`, as your user, with the repo at `/work`. Do not run `go` on the host.

- `make help` lists every target.
- `make dep` tidies and vendors dependencies. `vendor/` is committed, so commit it with `go.mod` and `go.sum`.
- `make lint`, `make lint-fix`, `make format` check, fix and format.
- `make test` runs `go test -race`.
- `make test-coverage` enforces the 85% floor and writes `coverage-percent.txt`.
- `make sec` runs govulncheck and semgrep and writes `sec.sarif`.

Run `make lint` and `make test-coverage` before sending a change. Lint must report zero issues.

## Agent setup

`CLAUDE.md` is a committed symlink to `AGENTS.md`, and `.claude` is a committed symlink to `.agents`, so Claude Code reads the same instructions and rules as Codex. Edit `AGENTS.md` and `.agents/` files directly.

## Rules

Rules for every change live in `.agents/rules/`, one file per topic: `code.md` for the package layout, tests and errors, and `docs-and-releases.md` for the README, the CHANGELOG and releases. Read the ones that match what you are touching before editing.
