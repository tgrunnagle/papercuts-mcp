# papercuts-mcp

An [MCP](https://modelcontextprotocol.io) server that AI agents use to **record** and **retrieve**
workflow papercuts: gotchas, recurring workarounds, flaky tools, misleading docs, and other friction
that keeps costing time across sessions. It also records **bugs** that agents find outside their
task, each papercut being of type `friction` or `bug`. It remembers bugs for other agents and does
not replace your project's issue tracker.

An agent uses the retrieved papercuts in one of two ways, depending on why the session exists:

- **Workaround mode.** At the start of a task, or on hitting an error, the agent searches for known
  papercuts that match its context and applies the documented workarounds instead of rediscovering
  them.
- **Fix mode.** In a session meant to pay down papercuts, the agent lists the highest-impact active
  ones, plans fixes, links issues and PRs, and resolves papercuts once they are fixed.

A papercut is one **report** (title, description, optional workaround, and context such as the
repository) plus **addendums**: each **occurrence** of it, later notes, workarounds, and root
causes, and state changes. Reports and addendums are never edited or deleted; type, status,
severity, and links are metadata that can be. The server stores everything in Postgres with pgvector
and searches it with full-text, trigram, and semantic vector matching. Embeddings come from any
OpenAI-compatible embeddings API, by default a local Ollama.

> **Local use only, unless you turn on authentication.** Authentication is off by default, and
> then anyone who can reach the port can read and write every papercut, so the server is meant to
> run on your own machine. The compose stack publishes the server's port on the loopback address
> `127.0.0.1` only, by default, and nothing else in the stack is published. Keep it that way unless
> you understand the trade-off (see [Publishing on another address](#publishing-on-another-address)),
> or set up [Authentication](#authentication) and a TLS-terminating proxy in front of the server.

The design, with every decision behind it, is in [`docs/design/mvp.md`](docs/design/mvp.md).

## Quickstart

**Prerequisites:** Docker with **Docker Compose 2.20 or later** (`docker compose -f deploy/docker-compose.yml version` prints it), which
the stack needs to start without Ollama. Run every command below from the repository root.

1. Create the environment file from the example. Compose reads `deploy/.env`, the file next to
   the compose file; a `.env` at the repository root is not read. `deploy/.env` is ignored by git.

   ```sh
   cp deploy/.env.example deploy/.env
   ```

2. **Set the Postgres password now, before the first `up`.** Edit `POSTGRES_PASSWORD` in
   `deploy/.env`. The postgres image applies the password only when it initializes an empty data
   volume, so changing the file afterwards does not change the database's password (see
   [Changing the Postgres password](#changing-the-postgres-password)). The example's value is a
   local-only default; the database is not published outside the stack's network either way.

3. Start the stack: Postgres, Ollama, a one-shot container that pulls the embedding model, and the
   server. The first `up` builds the server image and downloads the model, a few hundred
   megabytes.

   ```sh
   docker compose -f deploy/docker-compose.yml up -d
   ```

4. Check that the server is ready:

   ```sh
   curl http://127.0.0.1:8080/readyz
   ```

   It prints `ready` once the database is reachable and migrated. `GET /healthz` says only that the
   process is alive. The MCP endpoint is `http://127.0.0.1:8080/mcp`.

Other everyday commands:

```sh
docker compose -f deploy/docker-compose.yml ps -a              # what is running, and health
docker compose -f deploy/docker-compose.yml logs -f papercuts  # the server's JSON logs
docker compose -f deploy/docker-compose.yml down               # stop; the data volumes stay
```

### Changing the Postgres password

The password in `deploy/.env` is applied to the database only once, when the `postgres` container
initializes its empty volume. To change it later, pick one:

- **Keep the data.** Change the password inside the database, then update `deploy/.env` to match
  and recreate the containers:

  ```sh
  docker compose -f deploy/docker-compose.yml exec postgres psql -U papercuts -d papercuts -c "ALTER USER papercuts PASSWORD 'new-password'"
  # edit POSTGRES_PASSWORD=new-password in deploy/.env, then:
  docker compose -f deploy/docker-compose.yml up -d
  ```

  Use your `POSTGRES_USER` and `POSTGRES_DB` if you changed them.

- **Start over.** Remove the stack with its volumes, set the new password in `deploy/.env`, and
  start again. **This deletes every papercut**, and the downloaded model, which the next `up`
  pulls again.

  ```sh
  docker compose -f deploy/docker-compose.yml down -v
  docker compose -f deploy/docker-compose.yml up -d
  ```

The server receives the password as `PGPASSWORD`, separately from `PAPERCUTS_DATABASE_URL`, so any
character works in it without URL encoding.

### Running without Ollama

To skip Ollama and the model download, start the stack with the `embeddings` profile off and
embeddings disabled, either for one command, in bash or zsh (Git Bash on Windows):

```sh
COMPOSE_PROFILES= EMBEDDING_ENABLED=false docker compose -f deploy/docker-compose.yml up -d
```

or for good, and in any shell, by setting `COMPOSE_PROFILES=` (empty) and adding
`EMBEDDING_ENABLED=false` in `deploy/.env`. A value set in the shell overrides `deploy/.env`. Only `postgres` and `papercuts`
start.

Search then uses **full-text and trigram matching only**: it still finds papercuts that share words
or close spellings with the query, but no longer ones that mean the same thing in other words, and
the duplicate check on a new report relies on title matches alone. If you leave
`EMBEDDING_ENABLED=true` without Ollama, the server still starts and stores reports without
vectors, and each search says `"degraded": ["vector"]`. Once an embedder is reachable, the server's
background worker embeds every papercut it skipped.

## Connect a client

The URLs below are for the [Quickstart](#quickstart) stack, on port 8080. A server started from a
checkout of this repository with `task deploy:fixed` is at `http://127.0.0.1:28080/mcp` instead (or
the port its `PORT=` set); `AGENTS.md` describes the deploy targets.

**Claude Code:**

```sh
claude mcp add --transport http papercuts http://127.0.0.1:8080/mcp
```

To give everyone who works in a repository the server, check it in there instead: `claude mcp add
--scope project …` writes it to `.mcp.json` at the repository root, or write the file yourself:

```json
{
  "mcpServers": {
    "papercuts": {"type": "http", "url": "http://127.0.0.1:8080/mcp"}
  }
}
```

Claude Code asks each person to approve a server from `.mcp.json` the first time. To skip that,
also add this to the repository's `.claude/settings.json`:

```json
{"enabledMcpjsonServers": ["papercuts"]}
```

**Any other client** that supports streamable HTTP takes this server entry, under whatever key the
client uses for its MCP servers (for example `"mcpServers": {"papercuts": …}`):

```json
{"type": "http", "url": "http://127.0.0.1:8080/mcp"}
```

The client then offers:

- **Six tools.**

  | Tool | Use it to |
  |---|---|
  | `papercuts_search` | Find papercuts by query and context, or browse them by type, state, severity, and recency |
  | `papercuts_get` | Read papercuts in full, with their addendums |
  | `papercuts_report` | Report a new papercut, friction or a bug; it returns `possible_duplicates` instead when one already exists |
  | `papercuts_record_occurrence` | Record that you hit a known papercut again (`reopen: true` for a fixed one that came back) |
  | `papercuts_add_addendum` | Add a better workaround, the root cause, or a note |
  | `papercuts_update` | Change the type or severity, resolve, reactivate, or link issues and PRs |

- **Four prompts** with the usage guidance agents need: `papercuts-overview` (what a papercut is,
  and the two modes), `papercuts-check` (the task-start search), `papercuts-filing` (when and how to
  report), and `papercuts-fix` (planning and resolving fixes). Claude Code offers each one as a
  slash command, for example `/mcp__papercuts__papercuts-check`. The same guidance is readable as
  resources at `skill://<name>/SKILL.md`, laid out for the MCP Skills extension (SEP-2640), together
  with the context-keys reference. v1 does not declare that extension, so
  clients list these as prompts and resources.

The server's instructions, sent in the MCP handshake, tell agents to search before non-trivial work
and to report friction that cost them time and bugs they find outside their task, but never security
vulnerabilities.

### Reaching sub-agents

In Claude Code, sub-agents get the server's tools but not its handshake instructions, so they
don't use papercuts unless something else tells them to. Project instructions do reach them, so put
the guidance in your project's `AGENTS.md` (or `CLAUDE.md`):

```markdown
## Papercuts

If a papercuts MCP server is connected (tools named `papercuts_*`), use it:

- Before non-trivial work, call `papercuts_search` with this repository's context
  (`repo_name: <owner/repo>`) to learn known gotchas and workarounds.
- When something costs you time (a flaky tool, a misleading error, a setup snag),
  search first, then call `papercuts_record_occurrence` on a match or `papercuts_report`
  for a new one, and carry on with your task. Never include secrets.
- When you find a bug outside your task, do the same, and report it with `type: "bug"`.
  Never report a security vulnerability: reports are permanent, and redaction does not
  catch such details.

If no such tools are available, ignore this section.
```

The section names the tools without the `mcp__<server>__` prefix, which depends on the name you
register the server under. Its last line makes it safe to commit for contributors who don't run the
server.

How we checked this, with Claude Code 2.1.337 and a headless `claude -p` session that started a
`general-purpose` sub-agent:

- **Handshake instructions.** With the server connected, the main agent could quote the server's
  instructions and listed the six `papercuts_*` tools. The sub-agent listed the same six tools but
  found no papercuts instructions in its context.
- **Project instructions.** In a checkout whose `CLAUDE.md` imports `AGENTS.md`, both agents
  answered two questions that only `AGENTS.md` answers, without calling any tools (file-reading
  tools were disabled). So the sub-agent had `CLAUDE.md` and the `AGENTS.md` it imports in its
  context.

Both checks rest on the agents' own reports of their context, not on a dump of the prompt. They
cover only the `general-purpose` sub-agent. Other built-in agents, custom agents, and forks were
not tested.

**Never put secrets in papercuts**: no tokens, passwords, keys, or credentials, in any field,
context, or search query. Reports and addendums can't be edited or deleted. The server redacts
likely secrets on every write (`PAPERCUTS_REDACT=true`) and says what it replaced, but redaction is
a safety net, not a guarantee.

### Worked example

An agent starts a task in `acme/web` and checks for known papercuts (workaround mode):

```json
papercuts_search {"query": "make dev port 5432 already allocated", "context_prefer": {"repo_name": "acme/web"}}
→ {"results": []}
```

Nothing is known yet. `make dev` then fails because a Postgres on the host holds port 5432.
After getting past it, the agent reports the papercut:

```json
papercuts_report {
  "title": "make dev fails: port 5432 is already allocated",
  "description": "Running make dev in acme/web fails with \"Bind for 0.0.0.0:5432 failed: port is already allocated\" when a Postgres installed on the host is running.",
  "workaround": "Stop the host Postgres (brew services stop postgresql) before make dev.",
  "severity": "medium",
  "context": {"repo_name": "acme/web", "tool": "make"}
}
→ {"status": "created", "papercut": {"id": 1, "type": "friction", "occurrence_count": 1, "current_workaround": "Stop the host Postgres …", …}}
```

A later session hits the same thing and tries to report it again. The server finds the existing
papercut and creates nothing:

```json
papercuts_report {
  "title": "make dev: port 5432 already allocated",
  "description": "make dev failed because port 5432 was taken by a local Postgres.",
  "context": {"repo_name": "acme/web", "tool": "make"}
}
→ {"status": "possible_duplicates", "candidates": [{"id": 1, "match_kind": "duplicate", …}], "next_steps": {…}}
```

So the agent records an occurrence on papercut 1 instead:

```json
papercuts_record_occurrence {"id": 1, "body": "Hit again on a fresh laptop with Postgres.app running.", "context": {"repo_name": "acme/web"}}
→ {"papercut": {"id": 1, "occurrence_count": 2, …}}
```

Later, in a session meant to pay down papercuts (fix mode), an agent browses the repository's
papercuts by how often they happen, reads the top one, and fixes it. When its pull request opens,
the agent links it, and the papercut stays active:

```json
papercuts_search {"context_filter": {"repo_name": "acme/web"}, "sort": "occurrences"}
→ {"results": [{"id": 1, "occurrence_count": 2, …}]}

papercuts_get {"ids": [1]}
→ {"papercuts": [{"id": 1, "report": {…}, "addendums": [{"kind": "occurrence", …}], …}]}

papercuts_update {"id": 1, "context_patch": {"github": {"pr_url": "https://github.com/acme/web/pull/123"}}}
→ {"metadata": {"active": true, …}, "papercut": {"id": 1, "fix_pr_url": "https://github.com/acme/web/pull/123", …}}
```

Until the papercut is resolved, every search result for it carries `fix_pr_url`, so other agents
can see the fix in flight instead of starting a second one. Once the pull request merges, the agent
resolves the papercut:

```json
papercuts_update {
  "id": 1,
  "active": false,
  "resolution": "fixed",
  "resolution_note": "The dev Postgres now listens on 5433 (acme/web#123).",
  "context_patch": {"fix": {"kind": "code"}}
}
→ {"metadata": {"active": false, "resolution": "fixed", …}, "papercut": {…}}
```

If the problem comes back, `papercuts_record_occurrence` with `"reopen": true` records the
regression and reactivates the papercut.

## Configuration

The server reads only environment variables, validates them at startup, and exits with a message
naming each invalid one. Only an unset variable takes its default; one set to the empty string is
validated as empty.

With the compose stack, set them in `deploy/.env`. The stack builds `PAPERCUTS_DATABASE_URL` and
`PGPASSWORD` from `POSTGRES_USER`, `POSTGRES_DB`, and `POSTGRES_PASSWORD` in `deploy/.env` (see
[Quickstart](#quickstart)), sets `PAPERCUTS_PUBLISH_HOST` from the variable of the same name
(default `127.0.0.1`), uses `nomic-embed-text:v1.5` as the default `EMBEDDING_MODEL`, and passes every other variable in the
table through from `deploy/.env` (or the shell) when it is set there. The image fixes
`PAPERCUTS_HTTP_ADDR` at `0.0.0.0:8080`.

| Variable | Default | Notes |
|---|---|---|
| `PAPERCUTS_HTTP_ADDR` | `127.0.0.1:8080` | `host:port` to listen on. The Docker image sets `0.0.0.0:8080`. `serve` logs a warning on a non-loopback bind, unless `PAPERCUTS_PUBLISH_HOST` is a loopback address. |
| `PAPERCUTS_PUBLISH_HOST` | unset | The host address the container's port is published on, an IP literal (`127.0.0.1`, not `localhost`). Compose uses it for the port mapping and passes it to the server; the stack's default is `127.0.0.1`. |
| `PAPERCUTS_DATABASE_URL` | — (required) | A `postgres://` URL or libpq keyword/value string. Keep the password out of it and pass it as `PGPASSWORD`. |
| `PAPERCUTS_AUTO_MIGRATE` | `true` | Apply pending database migrations when `serve` starts. |
| `PAPERCUTS_ALLOWED_ORIGINS` | `http://localhost:*,http://127.0.0.1:*` | Browser origins allowed to call `/mcp`; requests without an `Origin` header are always allowed. Empty allows none. |
| `PAPERCUTS_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. Logs go to stderr. |
| `PAPERCUTS_LOG_FORMAT` | `json` | `json` or `text`. |
| `EMBEDDING_ENABLED` | `true` | `false` turns semantic search off; search uses full-text and trigram matching only. |
| `EMBEDDING_BASE_URL` | `http://ollama:11434/v1` | An OpenAI-compatible embeddings API. The default is the stack's Ollama. |
| `EMBEDDING_MODEL` | `nomic-embed-text` | The compose stack sets `nomic-embed-text:v1.5`, the tag it pulls. |
| `EMBEDDING_DIMENSIONS` | `768` | 1 to 2000. Must match the model's output; see [Changing the embedding model or dimension](#changing-the-embedding-model-or-dimension). |
| `EMBEDDING_REQUEST_DIMENSIONS` | `false` | Send `dimensions` in embedding requests, for models that shorten their output on request (OpenAI `text-embedding-3-*`). |
| `EMBEDDING_API_KEY` | empty | Sent as a bearer token. Never logged. |
| `EMBEDDING_DOCUMENT_PREFIX` | `search_document: ` | Prepended to embedded papercut text. Set it empty for OpenAI models. |
| `EMBEDDING_QUERY_PREFIX` | `search_query: ` | Prepended to embedded search queries. Set it empty for OpenAI models. |
| `EMBEDDING_TIMEOUT` | `5s` | Per embedding request, a Go duration. |
| `EMBEDDING_BACKFILL_INTERVAL` | `30s` | How often the background worker embeds papercuts that have no current vector. |
| `SEARCH_TRIGRAM_THRESHOLD` | `0.3` | Word-similarity threshold for the search trigram list, in (0, 1]. |
| `DEDUP_VECTOR_THRESHOLD` | `0.85` | Vector similarity at which a new report is an outright duplicate, in (0, 1]. |
| `DEDUP_TRIGRAM_THRESHOLD` | `0.6` | Title similarity at which a new report is an outright duplicate, in (0, 1]. |
| `DEDUP_REGRESSION_WINDOW_DAYS` | `90` | How many days back fixed papercuts are checked for regressions. |
| `PAPERCUTS_REDACT` | `true` | Redact likely secrets on every write. A safety net, not a guarantee. |
| `PAPERCUTS_AUTH_ENABLED` | `false` | `true` makes `POST /mcp` require a bearer token; see [Authentication](#authentication). With `false`, the other `PAPERCUTS_AUTH_*` variables are ignored. |
| `PAPERCUTS_AUTH_ISSUER` | unset | Required with auth. The authorization server's issuer identifier, exactly as its tokens' `iss` claim has it: an `https://` URL, or `http://` with a loopback host, with no query, fragment, or user info. |
| `PAPERCUTS_AUTH_RESOURCE` | unset | Required with auth. The exact URL clients put in their MCP config, such as `https://papercuts.example/mcp`; the same URL rule, with a path. |
| `PAPERCUTS_AUTH_AUDIENCE` | the resource | The value a token's `aud` claim must contain, for issuers that cannot put a URL there. Never a client ID. |
| `PAPERCUTS_AUTH_SCOPES` | empty | Space- or comma-separated scope names; a token must carry every one. |
| `PAPERCUTS_AUTH_TOKEN_PROFILE` | `lenient` | `lenient` or `rfc9068`, the rules a token must meet. `rfc9068` accepts only tokens whose `typ` header is `at+jwt`; see [Authentication](#authentication). |

**Where papercut text goes.** The embedder receives the text of every papercut (title,
description, root cause, and current workaround) and every search query, after redaction. With the default
Ollama setup it never leaves your machine. With a hosted `EMBEDDING_BASE_URL`, such as OpenAI's
`https://api.openai.com/v1`, it is sent to that provider. To use OpenAI, set `EMBEDDING_BASE_URL`,
`EMBEDDING_API_KEY`, `EMBEDDING_MODEL` (for example `text-embedding-3-small`, 1536 dimensions),
`EMBEDDING_DIMENSIONS`, and both prefixes empty (`EMBEDDING_DOCUMENT_PREFIX=` and
`EMBEDDING_QUERY_PREFIX=`) in `deploy/.env`, and set `COMPOSE_PROFILES=` so Ollama does not start.

### Publishing on another address

The server's port is published on `PAPERCUTS_PUBLISH_HOST`, `127.0.0.1` by default. To publish it
on another address, set `PAPERCUTS_PUBLISH_HOST` in `deploy/.env` to that IP address (an IP literal:
compose rejects `localhost` in a port mapping), for example `0.0.0.0` for every interface. The
server then logs a warning at startup: without authentication, that it is reachable from other
hosts; with [authentication](#authentication), that bearer tokens cross plain HTTP unless a
TLS-terminating proxy fronts it.

Do **not** add a `ports` entry in a compose override file instead. Compose appends override ports
to the ones already mapped rather than replacing them, so the server would be published on an
address that `PAPERCUTS_PUBLISH_HOST`, and therefore the server's warning, knows nothing about.
`PAPERCUTS_HOST_PORT` changes the host port (default `8080`).

### Changing the embedding model or dimension

Stored vectors are only comparable with vectors from the same model and dimension, which is why the
model is pinned by tag. Changing the model is deliberate:

- **Another model, same dimension.** Change `EMBEDDING_MODEL` (and, for Ollama, the `ollama-pull`
  tag in `deploy/docker-compose.yml` to match) and restart. At startup the server marks every
  vector from another model stale, and its background worker re-embeds them; search works
  throughout, without vectors for the stale rows.
- **Another dimension.** The vector column has to change, which needs the server stopped. Set
  `EMBEDDING_DIMENSIONS=N` in `deploy/.env` (plus the model, if it changes, and
  `EMBEDDING_REQUEST_DIMENSIONS=true` for a model that shortens its output on request), then:

  ```sh
  docker compose -f deploy/docker-compose.yml stop papercuts
  docker compose -f deploy/docker-compose.yml run --rm papercuts reembed --dims N
  docker compose -f deploy/docker-compose.yml up -d papercuts
  ```

  `reembed --dims N` refuses to run while a server is running, and `N` must equal
  `EMBEDDING_DIMENSIONS`. It changes the column and re-embeds every papercut before it exits.

## Authentication

With `PAPERCUTS_AUTH_ENABLED=true` the server is an OAuth 2.1 resource server, as the
[MCP authorization specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)
describes. `POST /mcp` accepts only a JWT access token from your authorization server (the
**issuer**), issued for this server, in an `Authorization: Bearer` header. `/healthz` and
`/readyz` never need one. The server does not issue tokens or register clients: those are the
issuer's job, and any issuer that publishes OAuth or OpenID Connect discovery metadata and signs
JWT access tokens with an asymmetric key works (Keycloak, Dex, Auth0, Okta, Entra ID, and others).

```sh
# deploy/.env
PAPERCUTS_AUTH_ENABLED=true
PAPERCUTS_AUTH_ISSUER=https://idp.example/realms/papercuts
PAPERCUTS_AUTH_RESOURCE=https://papercuts.example/mcp
# Optional: require a scope the issuer grants for this server.
PAPERCUTS_AUTH_SCOPES=papercuts
```

**How a client finds the issuer.** A request without a token gets `401` with a
`WWW-Authenticate: Bearer resource_metadata="…"` header naming the server's protected resource
metadata (RFC 9728), at `/.well-known/oauth-protected-resource` followed by the resource's path,
for the example above `https://papercuts.example/.well-known/oauth-protected-resource/mcp`. It
names the issuer, and the client signs the user in there and comes back with a token. In Claude
Code, add the server by its resource URL and run `/mcp` to sign in:

```sh
claude mcp add --transport http papercuts https://papercuts.example/mcp
```

Other clients that implement the MCP authorization specification work the same way. Register the
client with your issuer as it requires (some issuers accept dynamic client registration; others
need a client ID configured in the client).

**What the server checks.** The token must be signed with RS, PS, ES, or EdDSA by a key in the
issuer's JWKS; its `iss` must equal `PAPERCUTS_AUTH_ISSUER`; its `aud` must contain the audience
(`PAPERCUTS_AUTH_AUDIENCE`, by default the resource; one trailing `/` does not matter); `exp`
must be present and in the future, and `nbf`, when present, passed, each with 60 seconds of
leeway; `sub` must be present; and every scope in `PAPERCUTS_AUTH_SCOPES` must appear in its
`scope` or `scp` claim. A token that fails gets `401` with `error="invalid_token"`, and a missing
scope gets `403` with `error="insufficient_scope"`. When the server cannot fetch the issuer's
keys, the request gets `503`, so the client keeps its token and retries. The request log names the
token's subject on each request, and never the token.

- **The resource must match exactly.** Set `PAPERCUTS_AUTH_RESOURCE` to the exact URL clients put
  in their MCP config, scheme, host, port, and path, with no trailing `/`. Clients compare the
  metadata's `resource` with that URL byte for byte and refuse the server when they differ.
- **The audience is never a client ID.** Override `PAPERCUTS_AUTH_AUDIENCE` only for an issuer
  that cannot put the resource URL in `aud`, such as Entra ID's `api://` identifiers. An OpenID
  Connect ID token from the same issuer carries the client ID as its `aud`, so an audience set to
  a client ID would let ID tokens through. The server refuses tokens that look like ID tokens (a
  `nonce`, `at_hash`, or `c_hash` claim, or a `typ` other than `at+jwt` or `JWT`), but that check
  cannot catch every one; the `rfc9068` token profile, below, closes the gap for issuers that type
  their access tokens.
- **The issuer must be reachable at its own name.** The server fetches the issuer's metadata from
  `PAPERCUTS_AUTH_ISSUER` at startup, and exits if it cannot within 10 seconds or the metadata
  names another issuer. An issuer reached at one URL but stamping another in its tokens is not
  supported. An issuer outage at startup leaves the server stopped until it is started again.
- **Put TLS in front of it.** The server speaks plain HTTP, and a bearer token crosses plain HTTP
  in cleartext. Publish it beyond loopback only behind a reverse proxy that terminates TLS, and
  set `PAPERCUTS_AUTH_RESOURCE` to the proxy's `https://` URL. Until then the server logs a
  warning at startup on a non-loopback bind.

**Token profile.** `PAPERCUTS_AUTH_TOKEN_PROFILE` picks the rules above. The default, `lenient`,
accepts a `typ` header of `at+jwt` or `JWT`, or none, so issuers that send `typ: JWT` work (Entra
ID, and Keycloak unless a client opts in). `rfc9068` adds one rule: the `typ` header must be
`at+jwt` (case-insensitive, with an optional `application/` prefix), as
[RFC 9068 § 4](https://www.rfc-editor.org/rfc/rfc9068#section-4) asks of a resource server.
Every other rule, the ID-token check included, stays the same. Use it when your issuer types its
access tokens: an ID token is then refused by its type, not only by the heuristic. Every client
that calls the server must get typed tokens, or its requests get `401`; the startup line
`bearer token authentication enabled` names the profile in use. Issuers known to type their
access tokens `at+jwt`:

- **Keycloak 26.2 and later**, per client: turn on "Use 'at+jwt' as access token header type"
  (client attribute `access.token.header.type.rfc9068`) under the client's Advanced tab, Fine grain
  OpenID Connect configuration, on every client that calls the server. It is off by default
  ([Keycloak 26.2.0 release notes](https://www.keycloak.org/docs/latest/release_notes/index.html#new-client-configuration-for-access-token-header-type)).
  The e2e kind tier turns it on and checks that its access tokens carry `typ: at+jwt`.
- **Auth0**, per API: set the API's access token profile to RFC 9068; the default Auth0 profile
  sends `typ: JWT`
  ([Access Token Profiles](https://auth0.com/docs/secure/tokens/access-tokens/access-token-profiles)).
- **Duende IdentityServer**, by default: its `AccessTokenJwtType` option defaults to `at+jwt`
  ([IdentityServer options](https://docs.duendesoftware.com/identityserver/reference/options/)).

Any valid token can read and write every papercut: there are no per-user permissions, and
papercuts do not record who reported them.

## Run without compose

The image runs on its own against any Postgres 17 with pgvector 0.8 or later that the container can
reach. Always publish its port on loopback, `-p 127.0.0.1:8080:8080`, and tell the server so with
`PAPERCUTS_PUBLISH_HOST`:

```sh
docker network create papercuts
docker run -d --name papercuts-db --network papercuts \
  -e POSTGRES_USER=papercuts -e POSTGRES_DB=papercuts -e POSTGRES_PASSWORD=change-me \
  -v papercuts-db:/var/lib/postgresql/data pgvector/pgvector:0.8.4-pg17
docker build -f deploy/Dockerfile -t papercuts-mcp .
docker run -d --name papercuts-mcp --network papercuts -p 127.0.0.1:8080:8080 \
  -e PAPERCUTS_PUBLISH_HOST=127.0.0.1 \
  -e PAPERCUTS_DATABASE_URL='postgres://papercuts@papercuts-db:5432/papercuts?sslmode=disable' \
  -e PGPASSWORD=change-me -e EMBEDDING_ENABLED=false \
  papercuts-mcp
curl http://127.0.0.1:8080/readyz
```

Start the server once Postgres accepts connections (a few seconds after its first start); the
server exits if it cannot connect. To use embeddings, point `EMBEDDING_BASE_URL` at a reachable
embedder instead of disabling them.

> **Warning:** with authentication off (the default), never publish the port as `-p 8080:8080`.
> That publishes the unauthenticated server on every interface of the host, and Docker's port
> publishing bypasses host firewalls such as ufw, so anyone on your network can read and write your
> papercuts. With [authentication](#authentication) on, publish it only behind a TLS-terminating
> proxy.

The image's `HEALTHCHECK` runs `papercuts-mcp healthcheck`, which sends `GET /healthz` to the
server inside the container, so `docker ps` shows the container's health.

## Releases

Each [GitHub release](https://github.com/tgrunnagle/papercuts-mcp/releases) ships:

- the server image, `ghcr.io/tgrunnagle/papercuts-mcp:<version>` (also `:<major>.<minor>` and
  `:latest` for releases that are not pre-releases), for `linux/amd64` and `linux/arm64`. Use it in
  place of `docker build` in [Run without compose](#run-without-compose);
- the `papercuts-mcp` binary for Linux, macOS, and Windows on amd64 and arm64, one archive each,
  with an SPDX SBOM per archive (`<archive>.sbom.json`);
- `checksums.txt`, listing every archive and SBOM, and its Sigstore bundle
  `checksums.txt.sigstore.json`.

The release workflow signs `checksums.txt` and the image (its multi-platform index and each
platform's manifest) with keyless cosign, so the signing identity is the workflow itself, run on
`main`, and records GitHub build provenance attestations for every archive and the image. It
releases only a commit on which CI passes, including `govulncheck` against the Go vulnerability
database. The image also carries a BuildKit SBOM and SLSA provenance. To
verify a download (the release notes give the same commands with the version and digest filled
in):

```sh
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/tgrunnagle/papercuts-mcp/.github/workflows/release.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --ignore-missing -c checksums.txt
gh attestation verify papercuts-mcp_<version>_linux_amd64.tar.gz --repo tgrunnagle/papercuts-mcp \
  --signer-workflow tgrunnagle/papercuts-mcp/.github/workflows/release.yml --source-ref refs/heads/main
```

The image's tags can move, so verify and run it by the digest the release notes give:

```sh
cosign verify ghcr.io/tgrunnagle/papercuts-mcp@<digest> \
  --certificate-identity "https://github.com/tgrunnagle/papercuts-mcp/.github/workflows/release.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify oci://ghcr.io/tgrunnagle/papercuts-mcp@<digest> --repo tgrunnagle/papercuts-mcp \
  --signer-workflow tgrunnagle/papercuts-mcp/.github/workflows/release.yml --source-ref refs/heads/main
docker pull ghcr.io/tgrunnagle/papercuts-mcp@<digest>
```

## Commands

The binary's subcommands, for example through
`docker compose -f deploy/docker-compose.yml run --rm papercuts <command>`:

| Command | What it does |
|---|---|
| `serve` | Runs the MCP server (the default). |
| `migrate up\|down\|status` | Applies, rolls back, or lists database migrations. `serve` applies them itself unless `PAPERCUTS_AUTO_MIGRATE=false`. |
| `reembed [--dims N] [--all]` | Re-embeds stale papercuts and those from another model (`--all`: every papercut); `--dims N` first changes the vector dimension. Needs the server stopped. |
| `reindex` | Rebuilds the derived search data from the record. Needs the server stopped. |
| `healthcheck` | Exits 0 when the local server answers `GET /healthz`; reads only `PAPERCUTS_HTTP_ADDR`. |
| `version` | Prints the version. |

## Development

Builds and tests run through [Task](https://taskfile.dev) targets on macOS, Linux, and Windows.
[`AGENTS.md`](AGENTS.md) lists the prerequisites, every target, and the verification a change owes.

- `task setup` checks the prerequisites and installs the project's pinned tools.
- `task build` builds `bin/papercuts-mcp`.
- `task test` runs the unit tests. It needs no Docker.
- `task test:integration` also runs the integration tests (build tag `integration`) against a
  Postgres container started with testcontainers-go, the image `deploy/docker-compose.yml` pins. It
  needs a reachable Docker daemon and fails without one.
- `task test:e2e` deploys a throwaway instance of the stack and runs the e2e tests against it.
- `task test:e2e:vector` does the same with the `embeddings` profile, so semantic search runs
  against the real Ollama model. The first run on a host downloads the model into the shared
  Docker volume `papercuts-ollama-models`; `AGENTS.md` says how to remove it.
- `task lint` runs golangci-lint, including the gofmt check.
- `task vulncheck` checks the code against the Go vulnerability database with govulncheck, for
  every platform a release ships. It needs the network.
- `task docker:build` builds the server image.
- `task release:snapshot` builds the release archives into `dist/`, unsigned and unpublished.
- `task verify` runs lint, unit, integration, and e2e tests, stopping at the first failure.

## Security

Report vulnerabilities privately, as [`SECURITY.md`](SECURITY.md) describes, not in a public issue.

## License

papercuts-mcp is licensed under the [Apache License 2.0](LICENSE).
