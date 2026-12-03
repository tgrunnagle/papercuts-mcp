# Agent instructions

papercuts-mcp is an MCP server written in Go. The design is in
[`docs/design/mvp.md`](docs/design/mvp.md). This file says how to build and test it, and what
verification a change owes before it is pushed.

## Prerequisites

| Tool | Needed for | Version |
|---|---|---|
| Go | everything | the toolchain `go.mod` selects |
| [Task](https://taskfile.dev) | running the targets below | 3.x |
| Docker, with Docker Compose | `task test:integration` and the e2e tier | Compose 2.20 or later |
| Git for Windows | Windows only: its Git Bash runs `scripts/*.sh` | any current release |

Install them with:

- **macOS:** `brew install go go-task` and `brew install --cask docker` (Docker Desktop).
- **Linux:** Go from <https://go.dev/doc/install>; Docker Engine and the Compose plugin from
  <https://docs.docker.com/engine/install/>; Task with
  `go install github.com/go-task/task/v3/cmd/task@latest` (or a package from
  <https://taskfile.dev/installation/>).
- **Windows:** `winget install GoLang.Go Task.Task Git.Git Docker.DockerDesktop`.
  `Taskfile.yml` finds Git for Windows' `bash.exe` itself, through `git --exec-path`, so it does
  not matter that WSL's `bash` in `C:\Windows\System32` may come first on `PATH`. `git` itself must
  be on `PATH`.

Then run `task setup` once. It checks the prerequisites (only a missing `go` fails it; Docker
problems are warnings), downloads the Go modules, and builds the pinned golangci-lint.

**Windows checkouts made before `.gitattributes` landed** still have CRLF files, and `task lint`
reports every Go file as unformatted. Refresh the checkout once, on a clean tree (commit or set
aside your changes first):

```sh
git rm --cached -r . -q && git reset --hard
```

Clones and worktrees made since then check out every text file with LF and need nothing.

## Targets

Run `task --list` to see them. Use these targets rather than raw `go`, `docker`, or
`golangci-lint` commands, so local runs and CI run the same commands with the same flags and
pinned tools.

| Target | What it does | Needs |
|---|---|---|
| `task setup` | Checks prerequisites, downloads Go modules, builds the pinned golangci-lint | Go; bash (Git Bash on Windows) |
| `task build` | Builds `bin/papercuts-mcp` (`.exe` on Windows), stamped with `git describe` | Go |
| `task test` | Runs the unit tests | Go |
| `task test:integration` | Runs the unit and integration tests (build tag `integration`) against a Postgres container | Go, a reachable Docker daemon; fails without one |
| `task lint` | Runs golangci-lint, including the gofmt check, over the integration-tagged code too | Go |
| `task fmt` | Formats every Go file with gofmt | Go |
| `task verify` | Runs `lint`, `test`, and `test:integration` in that order, stopping at the first failure | everything above |

`Taskfile.yml` commands are one-liners run by Task's built-in shell, so they work on every
platform. Anything longer goes in `scripts/*.sh`, runs through the Taskfile's `BASH` variable, and
uses only bash builtins and flags that macOS, Linux, and Git Bash all support.

## Verification

- Every change runs `task verify` before it is pushed.
- A non-trivial change also runs the e2e tier (`task test:e2e`) locally, once that tier exists.
- A change is trivial only when it touches nothing but Markdown, comments, or `.github/` metadata
  other than workflows.
- The pull request description lists the tiers that ran (lint, unit, integration, e2e).
