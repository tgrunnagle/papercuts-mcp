# Agent instructions

papercuts-mcp is an MCP server written in Go. The design is in
[`docs/design/mvp.md`](docs/design/mvp.md). This file says how to build and test it, and what
verification a change owes before it is pushed.

## Prerequisites

| Tool | Needed for | Version |
|---|---|---|
| Go | everything | the toolchain `go.mod` selects |
| [Task](https://taskfile.dev) | running the targets below | 3.x |
| Docker, with Docker Compose | `task test:integration`, `task test:e2e`, and the deploy targets | Compose 2.20 or later |
| curl | `task deploy` and `task test:e2e` poll the server's `/readyz` with it | any; Git Bash, macOS, and most Linux installs include it |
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
| `task test:e2e` | Deploys a fresh `<instance name>-e2e` instance, runs the e2e tests (build tag `e2e`, under `test/e2e/`) against it, and removes it; `KEEP=1` keeps it (`task test:e2e KEEP=1` works in every shell) | Go, a reachable Docker daemon, curl; fails without Docker |
| `task lint` | Runs golangci-lint, including the gofmt check, over the integration- and e2e-tagged code too | Go |
| `task fmt` | Formats every Go file with gofmt | Go |
| `task docker:build` | Builds the server image from `deploy/Dockerfile` as `papercuts-mcp:local`; `IMAGE=` and `VERSION=` override the tag and the stamped version | a reachable Docker daemon |
| `task deploy` | Builds the image and starts (or replaces) this checkout's instance, waits for `/readyz`, and prints its URL | a reachable Docker daemon, curl |
| `task deploy:down` | Removes this checkout's instance: containers, network, database volume, and image | a reachable Docker daemon |
| `task deploy:list` | Lists every instance on the host, running or stopped, from every checkout | a reachable Docker daemon |
| `task verify` | Runs `lint`, `test`, `test:integration`, and `test:e2e` in that order, stopping at the first failure | everything above |

`Taskfile.yml` commands are one-liners run by Task's built-in shell, so they work on every
platform. Anything longer goes in `scripts/*.sh`, runs through the Taskfile's `BASH` variable, and
uses only bash builtins and flags that macOS, Linux, and Git Bash all support.

## Deployments

Several agents can work on this repository at once, each in its own worktree, and each can deploy
the server and run the e2e tests without colliding with the others.

- **Instance**: one isolated deployment of `deploy/docker-compose.yml` (Postgres and the server),
  the compose project `papercuts-<instance name>`. Its network, database volume, and image
  (`papercuts-<instance name>-papercuts`) are all named from the project, and its server port is
  a free one Docker picks, published on `127.0.0.1` only.
- **Instance name**: `PAPERCUTS_INSTANCE` when set, which must match `^[a-z0-9][a-z0-9-]{0,39}$`.
  Otherwise the checkout directory's base name, lowercased, with every character outside
  `a-z0-9-` replaced by `-`, cut to 40 characters. A checkout always gets the same name, and
  worktrees in this repository's layout get distinct ones. Two checkouts whose directory names
  normalize to the same name (two clones named alike, `Foo_Bar` and `foo-bar`, or two long names
  that share their first 40 characters) share an instance unless one of them sets
  `PAPERCUTS_INSTANCE`. `task test:e2e` appends `-e2e`, and `PAPERCUTS_INSTANCE` accepts such a
  name too, so `PAPERCUTS_INSTANCE=<instance name>-e2e task deploy:down` removes a kept e2e
  instance.

`task deploy` prints the instance name and the server URL, for example `http://127.0.0.1:55012`;
the MCP endpoint is that URL plus `/mcp`. To find the URL again, run `task deploy` again (it
rebuilds and replaces the server container, keeping the database) or
`docker compose -p papercuts-<instance name> port papercuts 8080`. Logs are in
`docker compose -p papercuts-<instance name> logs papercuts`. The deploy targets set
`PAPERCUTS_PUBLISH_HOST=127.0.0.1`, `EMBEDDING_ENABLED=false`, and a fixed local-only database
password themselves, and pass `PAPERCUTS_LOG_LEVEL` and `PAPERCUTS_LOG_FORMAT` through from the
shell.

`task test:e2e` uses its own instance, `<instance name>-e2e`, so it never touches the one
`task deploy` started. Instances stay until `task deploy:down`; `task deploy:list` shows the
leftovers, and `PAPERCUTS_INSTANCE=<name> task deploy:down` removes one from any checkout. None
of these targets touch the default project `papercuts` that a bare `docker compose up` uses.

## Verification

- Every change runs `task verify` before it is pushed.
- A non-trivial change also runs the e2e tier (`task test:e2e`) locally; `task verify` includes it.
- A change is trivial only when it touches nothing but Markdown, comments, or `.github/` metadata
  other than workflows.
- The pull request description lists the tiers that ran (lint, unit, integration, e2e).
