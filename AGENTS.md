# Agent instructions

papercuts-mcp is an MCP server written in Go. The design is in
[`docs/design/mvp.md`](docs/design/mvp.md). This file says how to build and test it, and what
verification a change owes before it is pushed.

## Prerequisites

| Tool | Needed for | Version |
|---|---|---|
| Go | everything | the toolchain `go.mod` selects |
| [Task](https://taskfile.dev) | running the targets below | 3.x |
| Docker, with Docker Compose | `task test:integration`, `task test:e2e`, `task test:e2e:vector`, and the deploy targets | Compose 2.20 or later |
| curl | `task deploy`, `task test:e2e`, and `task test:e2e:vector` poll the server's `/readyz` with it | any; Git Bash, macOS, and most Linux installs include it |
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
| `task test:e2e:vector` | Runs the **vector tier**: deploys a fresh `<instance name>-e2e-vector` instance with the `embeddings` profile (Ollama serving the pinned model, read from the **model volume**), runs the vector-tier tests (build tag `e2e_vector`, under `test/e2e/vector/`) against it, and removes it; `KEEP=1` keeps it. Not part of `task verify` | Go, a reachable Docker daemon, curl; the Ollama image (about 8.6 GB), registry access the first time it fills the model volume, and about 1 GB of RAM per instance |
| `task lint` | Runs golangci-lint, including the gofmt check, over the integration-, e2e-, and e2e_vector-tagged code too | Go |
| `task fmt` | Formats every Go file with gofmt | Go |
| `task docker:build` | Builds the server image from `deploy/Dockerfile` as `papercuts-mcp:local`; `IMAGE=` and `VERSION=` override the tag and the stamped version | a reachable Docker daemon |
| `task deploy` | Builds the image and starts (or replaces) this checkout's instance, waits for `/readyz`, and prints its URL | a reachable Docker daemon, curl |
| `task deploy:fixed` | Like `task deploy`, but publishes the server on `127.0.0.1:PORT` (default 28080) instead of a port Docker picks; `task deploy:fixed PORT=9000` picks another | a reachable Docker daemon, curl |
| `task deploy:fixed:down` | Removes the instance published on `127.0.0.1:PORT` (default 28080), whichever checkout deployed it, as `task deploy:down` would; `PORT=` matches `task deploy:fixed`'s | a reachable Docker daemon |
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
  `PAPERCUTS_INSTANCE`. `task test:e2e` appends `-e2e` and `task test:e2e:vector` appends
  `-e2e-vector`, and `PAPERCUTS_INSTANCE` accepts such names too, so
  `PAPERCUTS_INSTANCE=<instance name>-e2e task deploy:down` (or `-e2e-vector`) removes a kept e2e
  instance.
- **Vector tier**: the e2e tests that need a real embedder, under `test/e2e/vector/` (build tag
  `e2e_vector`), run by `task test:e2e:vector` against an instance with the `embeddings` profile,
  through the test-only override `test/e2e/compose.vector.yml`. The embedding settings are the
  shipped defaults. The default e2e tier stays embeddings-off.
- **Model volume**: the host-wide Docker volume `papercuts-ollama-models`, holding the model the
  shipped compose file pins. `task test:e2e:vector` fills it once, from a one-shot container named
  `papercuts-ollama-models-fill` (a second checkout filling at the same moment waits for it), and
  mounts it read-only into every vector-tier instance, so later runs download nothing. No target
  removes it, since every checkout shares it; remove it with
  `docker volume rm papercuts-ollama-models` when no vector-tier instance is running, and the next
  run fills it again.

`task deploy` prints the instance name and the server URL, for example `http://127.0.0.1:55012`;
the MCP endpoint is that URL plus `/mcp`. To find the URL again, run `task deploy` again (it
rebuilds and replaces the server container, keeping the database) or
`docker compose -p papercuts-<instance name> port papercuts 8080`. Logs are in
`docker compose -p papercuts-<instance name> logs papercuts`. The deploy targets set
`PAPERCUTS_PUBLISH_HOST=127.0.0.1`, `EMBEDDING_ENABLED=false`, and a fixed local-only database
password themselves, and pass `PAPERCUTS_LOG_LEVEL` and `PAPERCUTS_LOG_FORMAT` through from the
shell.

`task deploy:fixed` deploys the same instance as `task deploy`, keeping its database, but on
`http://127.0.0.1:28080` (or `PORT`), so an MCP client can point at one URL across redeploys. Only
one instance on the host can hold a port: when another instance already publishes it, the target
names that instance and fails, so pick another `PORT` or remove it. A later `task deploy` moves the
instance back to a port Docker picks. `task deploy:fixed:down` (with the same `PORT`) removes the
instance on the port from any checkout, and `task deploy:down` in the checkout that deployed it
works too.

`task test:e2e` uses its own instance, `<instance name>-e2e`, and `task test:e2e:vector` its own,
`<instance name>-e2e-vector`, so neither touches the one `task deploy` started.
`task test:e2e:vector` sets `COMPOSE_PROFILES=embeddings` and `EMBEDDING_ENABLED=true` itself;
every other target deploys without Ollama. Instances stay until `task deploy:down`;
`task deploy:list` shows the leftovers, and `PAPERCUTS_INSTANCE=<name> task deploy:down` removes
one from any checkout. None of these targets touch the default project `papercuts` that a bare
`docker compose up` uses.

## Verification

- Every change runs `task verify` before it is pushed.
- A non-trivial change also runs the e2e tier (`task test:e2e`) locally; `task verify` includes it.
- A change to search, the duplicate check, embeddings, or the deploy stack (`deploy/`,
  `scripts/deploy.sh`, `test/e2e/compose.vector.yml`) also runs the vector tier
  (`task test:e2e:vector`) locally. `task verify` does not run it; CI does, in the `e2e-vector` job.
- A change is trivial only when it touches nothing but Markdown, comments, or `.github/` metadata
  other than workflows.
- The pull request description lists the tiers that ran (lint, unit, integration, e2e, e2e vector).
