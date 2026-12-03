# papercuts-mcp

An [MCP](https://modelcontextprotocol.io) server written in Go.

Status: design phase — see [`docs/`](docs/).

## Development

Builds and tests run through [Task](https://taskfile.dev) targets on macOS, Linux, and Windows.
[`AGENTS.md`](AGENTS.md) lists the prerequisites, every target, and the verification a change owes.

- `task setup` checks the prerequisites and installs the project's pinned tools.
- `task build` builds `bin/papercuts-mcp`.
- `task test` runs the unit tests. It needs no Docker.
- `task test:integration` also runs the integration tests (build tag `integration`) against a
  Postgres container started with testcontainers-go. It needs a reachable Docker daemon and fails
  without one.
- `task lint` runs golangci-lint, including the gofmt check.
- `task verify` runs lint, unit, and integration tests, stopping at the first failure.
