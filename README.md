# papercuts-mcp

An [MCP](https://modelcontextprotocol.io) server written in Go.

Status: design phase — see [`docs/`](docs/).

## Development

- `make build` builds `bin/papercuts-mcp`.
- `make test` runs the unit tests. It needs no Docker.
- `make test-integration` also runs the integration tests (build tag `integration`) against a
  Postgres container started with testcontainers-go. It needs a reachable Docker daemon and fails
  without one.
- `make lint` runs golangci-lint, including the gofmt check.
