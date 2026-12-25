# Agent instructions

papercuts-mcp is an MCP server written in Go. The design is in
[`docs/design/mvp.md`](docs/design/mvp.md). This file says how to build and test it, and what
verification a change owes before it is pushed.

## Prerequisites

| Tool | Needed for | Version |
|---|---|---|
| Go | everything | the toolchain `go.mod` selects |
| [Task](https://taskfile.dev) | running the targets below | 3.x |
| Docker, with Docker Compose | `task test:integration`, `task test:e2e`, `task test:e2e:vector`, `task test:e2e:kind`, and the deploy targets | Compose 2.20 or later |
| curl | `task deploy`, `task test:e2e`, `task test:e2e:vector`, and `task test:e2e:kind` poll the server's `/readyz` with it | any; Git Bash, macOS, and most Linux installs include it |
| [kind](https://kind.sigs.k8s.io) | `task test:e2e:kind` creates its cluster with it | v0.31.0 or later (the kind tier pins v0.31.0's `kindest/node` image) |
| kubectl | `task test:e2e:kind` deploys to its cluster, forwards ports, and reads logs with it | any current release |
| openssl | `task test:e2e:kind` generates its test CA with it | OpenSSL or LibreSSL; Git Bash, macOS, and most Linux installs include it |
| Git for Windows | Windows only: its Git Bash runs `scripts/*.sh` | any current release |

Install them with:

- **macOS:** `brew install go go-task kind kubernetes-cli` and `brew install --cask docker`
  (Docker Desktop). macOS ships `openssl` (LibreSSL).
- **Linux:** Go from <https://go.dev/doc/install>; Docker Engine and the Compose plugin from
  <https://docs.docker.com/engine/install/>; Task with
  `go install github.com/go-task/task/v3/cmd/task@latest` (or a package from
  <https://taskfile.dev/installation/>); kind with `go install sigs.k8s.io/kind@v0.31.0` (or a
  binary from <https://kind.sigs.k8s.io/docs/user/quick-start/#installation>); kubectl from
  <https://kubernetes.io/docs/tasks/tools/>; `openssl` from the distribution's package.
- **Windows:** `winget install GoLang.Go Task.Task Git.Git Docker.DockerDesktop Kubernetes.kind
  Kubernetes.kubectl`. Git Bash includes `openssl`, and Docker Desktop a `kubectl` too.
  `Taskfile.yml` finds Git for Windows' `bash.exe` itself, through `git --exec-path`, so it does
  not matter that WSL's `bash` in `C:\Windows\System32` may come first on `PATH`. `git` itself must
  be on `PATH`.

Then run `task setup` once. It checks the prerequisites (only a missing `go` fails it; Docker
problems and a missing kind, kubectl, or openssl are warnings), downloads the Go modules, and
builds the pinned golangci-lint.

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
| `task test:e2e:kind` | Runs the **kind tier**: creates a fresh **kind cluster** running Postgres, the server with auth enabled, and Keycloak as its OIDC issuer over TLS, runs the kind-tier tests (build tag `e2e_kind`, under `test/e2e/kind/`) against it through port forwards, prints the server's and Keycloak's logs when a test fails, and deletes the cluster; `KEEP=1` keeps it. Not part of `task verify` | Go, a reachable Docker daemon, curl, kind, kubectl, openssl; registry access for the node, Keycloak, and Postgres images, and about 2 GB of RAM per cluster |
| `task lint` | Runs golangci-lint, including the gofmt check, over the integration-, e2e-, e2e_vector-, and e2e_kind-tagged code too | Go |
| `task vulncheck` | Runs the pinned govulncheck once for each platform the release ships, reporting known vulnerabilities in code the server calls, from its dependencies and the Go standard library of `go.mod`'s version (which `deploy/Dockerfile`'s Go must equal). CI's `vulncheck` job runs it, so a release stops on one. Not part of `task verify` | Go, network access to vuln.go.dev |
| `task fmt` | Formats every Go file with gofmt | Go |
| `task docker:build` | Builds the server image from `deploy/Dockerfile` as `papercuts-mcp:local`; `IMAGE=` and `VERSION=` override the tag and the stamped version | a reachable Docker daemon |
| `task release:snapshot` | Builds the release archives and checksums into `dist/` with the pinned GoReleaser, as the release workflow does, but unsigned and unpublished; `SKIP=sign` also makes the SBOMs, which needs [syft](https://github.com/anchore/syft) on `PATH` | Go |
| `task release` | Publishes the GitHub release for the tag at HEAD. Run only by `.github/workflows/release.yml` (started by hand with a version); it fails outside GitHub Actions | Go, cosign, syft, `GITHUB_TOKEN` |
| `task deploy` | Builds the image and starts (or replaces) this checkout's instance, waits for `/readyz`, and prints its URL; embeddings are on unless `EMBEDDINGS=0` | a reachable Docker daemon, curl; the Ollama image (about 8.6 GB) and registry access unless `EMBEDDINGS=0` |
| `task deploy:fixed` | Builds the image and starts (or replaces) the instance named `fixed`, which every checkout shares, on `127.0.0.1:PORT` (default 28080) instead of a port Docker picks; `task deploy:fixed PORT=9000` picks another; embeddings are on unless `EMBEDDINGS=0` | as for `task deploy` |
| `task deploy:fixed:down` | Removes the instance published on `127.0.0.1:PORT` (default 28080), whichever checkout deployed it: containers, network, and image, but not the volumes (the database and, with embeddings, the model); `PORT=` matches `task deploy:fixed`'s | a reachable Docker daemon |
| `task deploy:down` | Removes this checkout's instance: containers, network, volumes (the database and, with embeddings, the model), and image | a reachable Docker daemon |
| `task deploy:list` | Lists every instance on the host, running or stopped, from every checkout | a reachable Docker daemon |
| `task verify` | Runs `lint`, `test`, `test:integration`, and `test:e2e` in that order, stopping at the first failure | everything above |

`Taskfile.yml` commands are one-liners run by Task's built-in shell, so they work on every
platform. Anything longer goes in `scripts/*.sh`, runs through the Taskfile's `BASH` variable, and
uses only bash builtins and flags that macOS, Linux, and Git Bash all support.

## Deployments

Several agents can work on this repository at once, each in its own worktree, and each can deploy
the server and run the e2e tests without colliding with the others.

- **Instance**: one isolated deployment of `deploy/docker-compose.yml` (Postgres, the server, and
  Ollama unless embeddings are off), the compose project `papercuts-<instance name>`. Its
  network, database volume, and image (`papercuts-<instance name>-papercuts`) are all named from
  the project, and its server port is a free one Docker picks, published on `127.0.0.1` only.
- **Instance name**: `PAPERCUTS_INSTANCE` when set, which must match `^[a-z0-9][a-z0-9-]{0,39}$`.
  Otherwise the checkout directory's base name, lowercased, with every character outside
  `a-z0-9-` replaced by `-`, cut to 40 characters. `task deploy:fixed` is the exception: it always
  uses the name `fixed` (see below). Otherwise a checkout always gets the same name, and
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
- **Kind tier**: the e2e tests of MCP authorization against a real OIDC issuer, under
  `test/e2e/kind/` (build tag `e2e_kind`), run by `task test:e2e:kind` (`scripts/e2e-kind.sh`)
  against a kind cluster. The cluster runs Postgres (the image `deploy/docker-compose.yml` pins),
  the server with `PAPERCUTS_AUTH_ENABLED=true`, and Keycloak, served over TLS with a certificate
  from a test CA the run generates, from the test-only manifests under `test/e2e/kind/manifests/`.
  The tests reach the server and Keycloak through `kubectl port-forward` on loopback ports, and
  the server's `PAPERCUTS_AUTH_RESOURCE` is the forwarded URL.
- **Kind cluster**: `papercuts-<instance name>-e2e-kind`. kind cannot create a cluster whose name is
  longer than 49 characters (its node's hostname, `<cluster>-control-plane`, is at most 63), so
  for a longer name the cluster is `papercuts-<first 23 characters of the instance name>-<6 hex
  digits of the instance name's cksum>-e2e-kind`; the target prints the name it uses, and
  `kind get clusters` lists it. Its kubeconfig goes to a temporary file, never `~/.kube/config`,
  and its server image is `<cluster>-papercuts:e2e`. A kept cluster (`KEEP=1`) is removed by the
  next run of the target, or with `kind delete cluster --name <cluster>` and
  `docker image rm <cluster>-papercuts:e2e`; `kind export kubeconfig --name <cluster>` gives
  `kubectl` access to it.

`task deploy` prints the instance name and the server URL, for example `http://127.0.0.1:55012`;
the MCP endpoint is that URL plus `/mcp`. To find the URL again, run `task deploy` again (it
rebuilds and replaces the server container, keeping the database) or
`docker compose -p papercuts-<instance name> port papercuts 8080`. Logs are in
`docker compose -p papercuts-<instance name> logs papercuts`. The deploy targets set
`PAPERCUTS_PUBLISH_HOST=127.0.0.1` and a fixed local-only database password themselves, and pass
`PAPERCUTS_LOG_LEVEL` and `PAPERCUTS_LOG_FORMAT` through from the shell.

`task deploy` and `task deploy:fixed` run the `embeddings` profile with the shipped embedding
settings. Each instance downloads the model into its own volume on its first deploy (not the model
volume, which only the vector tier reads), and needs about 1 GB of RAM. `EMBEDDINGS=0`
(`task deploy EMBEDDINGS=0`) deploys without Ollama, removing the instance's Ollama containers, and
search then uses full-text and trigram matching only. It applies to that deploy only. When the
model pull fails, the target fails and prints Ollama's logs; the server stays up without it.

`task deploy:fixed` deploys this checkout's code to the **fixed instance**, always named `fixed`
whichever checkout runs it (it ignores `PAPERCUTS_INSTANCE`), on `http://127.0.0.1:28080` (or
`PORT`), so an MCP client can point at one URL and keep one database across redeploys and
worktrees. There is one fixed instance on the host: deploying it from another checkout replaces the
running server, and deploying it with another `PORT` moves it there. When another instance already
publishes the port, the target names that instance and fails, so pick another `PORT` or remove it.
`task deploy:fixed:down` (with the same `PORT`) removes the instance on the port but keeps its
volumes, so deploying the instance again finds its data.
`PAPERCUTS_INSTANCE=fixed task deploy:down` removes the volumes too, from any checkout. A checkout
whose own instance name is `fixed` (a directory named `fixed`) shares the fixed instance, so its
`task deploy:down` deletes that database; set `PAPERCUTS_INSTANCE` there.

The fixed instance's database keeps every migration any checkout applied to it, so do not deploy a
branch with an unmerged migration to it; use `task deploy` for that. Afterwards:

- A checkout without the migration cannot start the server, which exits with `the database schema is
  newer than this binary`. Run `task deploy:fixed` from a checkout that has the migration. To go
  back instead, then roll back one migration at a time, which loses the data it added, with
  `docker exec papercuts-fixed-papercuts-1 /papercuts-mcp migrate down`, and run
  `task deploy:fixed` from the older checkout.
- When two branches each add a migration with the same number, only the first one deployed is
  applied. Goose records version numbers, not contents, so the second branch's server skips its own
  and reports ready on the wrong schema.

`task deploy:fixed` used to deploy the checkout's own instance. Records made then stay in that
instance's volume (`docker volume ls` shows `papercuts-<instance name>_pgdata`), and the fixed
instance does not see them. To copy them, before recording anything in the fixed instance, since
this replaces its whole database, run in bash (Git Bash on Windows):

```sh
PAPERCUTS_INSTANCE=<instance name> task deploy
task deploy:fixed
docker exec papercuts-<instance name>-postgres-1 pg_dump -U papercuts --clean --if-exists papercuts |
  docker exec -i papercuts-fixed-postgres-1 psql -U papercuts -d papercuts -q -v ON_ERROR_STOP=1 --single-transaction
task deploy:fixed
```

If the old instance still publishes the port, the first command moves it to a port Docker picks.

`task test:e2e` uses its own instance, `<instance name>-e2e`, and `task test:e2e:vector` its own,
`<instance name>-e2e-vector`, so neither touches the one `task deploy` started; `task test:e2e:kind`
deploys no compose instance, only its kind cluster.
`task deploy`, `task deploy:fixed`, and `task test:e2e:vector` deploy with Ollama; `task test:e2e`
deploys without it. Instances stay until `task deploy:down`;
`task deploy:list` shows the leftovers, and `PAPERCUTS_INSTANCE=<name> task deploy:down` removes
one from any checkout. None of these targets touch the default project `papercuts` that a bare
`docker compose up` uses.

## Releases

Releases are started by hand: run `.github/workflows/release.yml` on `main` with the version,
`<major>.<minor>.<patch>` (with a suffix such as `-rc.1` for a pre-release; a leading `v` is
accepted). It fails at once when run on another branch, for a version that is not a semantic
version, or when the tag `v<version>` already names another commit. It then reruns the CI workflow
on `main`'s head commit, pushes the annotated tag `v<version>` on it, pushes the multi-arch image to
`ghcr.io/tgrunnagle/papercuts-mcp`, and runs GoReleaser (`.goreleaser.yaml`) to publish the GitHub
release; the README's Releases section lists what a release ships and how to verify it. GoReleaser
and govulncheck are pinned in `Taskfile.yml`, and syft, cosign, BuildKit, and the SBOM scanner in
the workflow. CI's `release-snapshot` job runs `task release:snapshot SKIP=sign` on every pull
request, so a change that breaks the release build fails before a release, and its `vulncheck` job
runs `task vulncheck`, so a release stops on a known vulnerability in code the server calls. The
branch check only catches mistakes, since the branch supplies the workflow file; whoever can run
workflows (write access) can release. The workflow pushes the tag with its `GITHUB_TOKEN`, so a
ruleset on `v*` tags must let GitHub Actions create them.

```sh
gh workflow run release.yml --ref main -f version=0.1.0
```

Releases run one at a time: a second run waits for the first, and GitHub cancels a waiting run
when a third is started. Signatures name the workflow on `main` (`release.yml@refs/heads/main`),
not the tag.

Only the highest release version gets the image's `latest` tag and GitHub's Latest marker, so a
patch to an older line can be released without moving them; pre-releases never get them.

A release is not atomic. The image job pushes the image by digest, and tags it only after checking,
signing, and attesting it; the GitHub release comes after that. When a run fails:

- **Before the tag is pushed:** nothing was published; fix the problem and run the workflow again.
- **Before the image is tagged:** rerun the failed jobs; the tag job finds its own tag and pushes
  nothing. An untagged image may be left in the package; delete it from the package's settings if
  it bothers you.
- **In the release job:** rerun it. GoReleaser replaces the assets an earlier attempt uploaded,
  and a release left as a draft is published by the rerun.
- **To abandon the release:** delete the GitHub release, the tag (`git push origin :refs/tags/<tag>`),
  and the image versions the run tagged, then fix the problem and release the next patch version
  rather than reusing the tag.

## Verification

- Every change runs `task verify` before it is pushed.
- A non-trivial change also runs the e2e tier (`task test:e2e`) locally; `task verify` includes it.
- A change to `.goreleaser.yaml` or the release targets also runs `task release:snapshot`.
- A change to search, the duplicate check, embeddings, or the deploy stack (`deploy/`,
  `scripts/deploy.sh`, `test/e2e/compose.vector.yml`) also runs the vector tier
  (`task test:e2e:vector`) locally. `task verify` does not run it; CI does, in the `e2e-vector` job.
- A non-trivial change also runs the kind tier (`task test:e2e:kind`) locally. Neither
  `task verify` nor CI runs it: its CI job, `e2e-kind`, is disabled on purpose.
- A change is trivial only when it touches nothing but Markdown, comments, or `.github/` metadata
  other than workflows.
- The pull request description lists the tiers that ran (lint, unit, integration, e2e, e2e vector,
  e2e kind).
