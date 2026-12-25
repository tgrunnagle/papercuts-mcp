# papercuts-mcp — Design (v1 / MVP)

Status: v1 implemented (#10 and its sub-issues; packaging and docs in #26; optional OAuth resource server in #60) · Last updated: 2026-12-24

## 1. Summary

`papercuts-mcp` is an MCP server that AI agents use to **record** and **retrieve** workflow
papercuts: gotchas, recurring workarounds, flaky tools, misleading docs, and other friction
that keeps costing time across sessions. It also records **bugs** that agents find in software
outside their task. Every papercut has a **type**, `friction` or `bug` (§4.5).

An agent uses the retrieved papercuts in one of two ways, depending on why the session exists:

1. **Workaround mode.** At the start of a task (or on hitting an error), the agent searches for
   known papercuts that match its context and applies the documented workarounds instead of
   rediscovering them.
2. **Fix mode.** In a session meant to pay down papercuts, the agent lists the highest-impact
   active ones, plans fixes, links issues and PRs, and resolves papercuts once they are fixed.

v1 is a single Go binary that serves MCP over **streamable HTTP only**. It stores data in **Postgres
(with pgvector)**, gets embeddings from any **OpenAI-compatible embeddings API** (Ollama by
default), and ships as a **Docker** image with a docker-compose stack. It is meant for local
deployment: **auth is optional and off by default**. With `PAPERCUTS_AUTH_ENABLED=true` it is an
OAuth 2.1 resource server that accepts only JWT access tokens from one configured issuer (§8.1,
§9), which, behind a TLS-terminating proxy, allows a non-localhost deployment.

### 1.1 Goals (v1)

- Agents can report a papercut with free-form, nested **context** (repo, skills, GitHub links, …).
- **Append-only record, editable metadata.** A papercut's report (title, description, original
  workaround, context) and its **addendums** are insert-only and never change. Type, status,
  severity, and links live in a separate metadata table that can be edited directly.
- **Efficient queries over the record.** Reports and addendums are indexed so that searches and
  common queries (e.g. every papercut seen in a given repo) stay fast.
- **State tracking.** Each papercut's metadata says whether it is `active`. Deactivating one
  requires a resolution and a reason. Every state change is also recorded as an insert-only
  `state_change` addendum, so the history of fixes and regressions survives metadata edits.
- **Duplicate-aware reporting.** Agents search first. The server also checks a new report for
  likely duplicates and steers the agent to record an **occurrence** on the existing papercut.
- **Hybrid search.** Full-text, trigram (fuzzy title), and semantic vector search, combined with
  Reciprocal Rank Fusion, with filters on context.
- **Built-in skills.** The server exposes usage guidance as static `skill://` **resources**, laid
  out for the MCP Skills extension, and as MCP **prompts** (§8.4).
- **Basic secret redaction on write.** Reports and addendums can't be edited, so a leaked token
  would otherwise be permanent.
- One-command local deployment: after a one-time `cp deploy/.env.example deploy/.env`,
  `docker compose -f deploy/docker-compose.yml up`.

### 1.2 Non-goals (v1)

- Per-principal authorization and multi-tenancy (v2). Authentication is optional and off by
  default; any valid token can read and write everything (§8.1).
- Being an authorization server: issuing tokens or registering clients is the issuer's job.
- stdio or SSE transports.
- Editing or deleting reports and addendums, and merging duplicates (v2).
- Replacing a project's issue tracker. The server remembers bugs for agents; it has no assignees,
  priorities, or other issue workflow.
- A UI of any kind.
- Automatic GitHub integration (v2).

---

## 2. Key decisions

| # | Decision | Rationale |
|---|----------|-----------|
| D1 | **Go + official `github.com/modelcontextprotocol/go-sdk`** | It is the official SDK. It has streamable HTTP, typed tool handlers that generate JSON Schemas, and prompts and resources. |
| D2 | **Streamable HTTP, stateless mode, single `/mcp` endpoint** | No tool needs server-to-client requests or sessions. Stateless mode makes restarts simple and lets several `serve` processes share one database (migrations, the backfill worker, the duplicate check, and the maintenance commands coordinate through Postgres advisory locks). |
| D3 | **Postgres 17 + pgvector + pg_trgm** | One datastore covers relational data, JSONB context, full-text, fuzzy, and vector search. |
| D4 | **pgx/v5 with hand-written SQL; goose for embedded migrations** | Search queries are dynamic (optional filters and sorts), which fits code generators like sqlc badly. goose migrations are embedded with `go:embed`, so the binary is self-contained. |
| D5 | **Insert-only record, editable metadata, rebuildable search projection** | `papercuts` (the original report) and `addendums` are insert-only; a DB trigger rejects updates. Type, status, severity, and links live in `papercut_metadata`, which is edited directly through `papercuts_update`. Values derived from the record (current workaround, current root cause, occurrence count, last seen, search vectors) live in `papercut_search`, are updated in the same transaction as each write, and can be rebuilt from the record (`papercuts-mcp reindex`, which recomputes everything but the vectors; §4.6). The record stays trustworthy, mistakes in type, status, or severity can be corrected, and derived data can't drift permanently. |
| D6 | **`active` boolean plus a structured resolution, in metadata** | Simple to query. A resolution (`fixed` \| `obsolete` \| `duplicate` \| `wont_fix` \| `invalid`) and a reason are required to deactivate. `invalid` closes noise without skewing fix metrics the way `wont_fix` would. |
| D7 | **Soft-block duplicate check on report** | If a new report closely matches an active papercut, or a recently fixed one (a possible regression), the server **does not create it**. It returns the candidates, and the agent either records an occurrence or retries with `confirm_new: true`. In practice agents don't go back and clean up duplicates after creating them, so the check happens before creation. |
| D8 | **One OpenAI-compatible `/v1/embeddings` client** | Works with Ollama (the compose default, fully local), OpenAI, vLLM, LM Studio, and others. If the embedder is unavailable, search falls back to full-text plus trigram. |
| D9 | **Skills authored once as embedded markdown** | Each skill is served as a static `skill://<name>/SKILL.md` resource with frontmatter, laid out as the MCP Skills extension (SEP-2640) maps skills to resources, and as an MCP prompt, where arguments are templated in. v1 does not declare the extension or serve `skills/list` and `skills/get`: no released go-sdk supports it natively and Claude Code 2.1.337 does not call it (§8.4, Outcome C). It is added, without changing content or URIs, once a client uses it. The server's `instructions` point agents to both. |
| D10 | **Integer IDs** | Short IDs (`42`) cost agents fewer tokens and are harder to mistype than UUIDs. Exposing them is fine while there is no multi-tenancy (revisit in v2). Optional auth without multi-tenancy does not change this: every principal with a valid token may read and write every papercut. |
| D11 | **`simple` full-text configuration** | Papercut text is mostly commands, flags, and paths, which English stemming mangles. Trigram and vector search cover fuzzy and semantic matching. |

---

## 3. Architecture

```mermaid
flowchart LR
  A[Agent / MCP client] -- streamable HTTP POST /mcp --> H[HTTP server<br/>origin check, bearer check, logging]
  H -. metadata, JWKS, when auth is on .-> I[OAuth issuer]
  H --> M[MCP server<br/>tools · prompts · resources]
  M --> S[papercuts service<br/>validation, dedup, state rules]
  S --> Q[search<br/>FTS · trigram · vector · RRF]
  S --> ST[store<br/>pgx, transactions]
  Q --> ST
  S --> E[embedder<br/>OpenAI-compatible client]
  W[embedding backfill worker] --> E
  W --> ST
  ST --> PG[(Postgres + pgvector + pg_trgm)]
  E --> O[Ollama / OpenAI / …]
```

### 3.1 Repository layout

```
cmd/papercuts-mcp/        main: subcommands serve | migrate | reembed | reindex | healthcheck | version
internal/config/          env parsing + validation
internal/store/           pgx pool, queries, transactions, duplicate-check scoring
internal/store/migrations/ goose migrations (SQL via go:embed, plus Go migration 0002) and their runner
internal/testdb/          integration-test helper: a fresh migrated Postgres database per call (build tag `integration`)
internal/embed/           Embedder interface, OpenAI-compatible client, fake for tests
internal/search/          FTS / trigram / vector queries, RRF fusion
internal/papercuts/       domain types, validation, service (business rules), duplicate-check rule
internal/redact/          secret redaction (§4.4); depends on nothing else in the module
internal/mcpserver/       tool/prompt/resource registration + handlers
internal/skills/          embedded skill markdown + templating
internal/httpserver/      mux, /mcp, /healthz, /readyz, protected resource metadata, origin and bearer
                          middleware, shutdown
internal/auth/            OAuth resource server: issuer discovery, JWT verifier and JWKS cache, protected
                          resource metadata (RFC 9728); depends only on internal/config in the module
test/e2e/                 e2e tests against a deployed instance over HTTP (build tag `e2e`; run by `task test:e2e`)
test/e2e/harness/         the e2e tiers' shared client: tool calls, run tags, cleanup
test/e2e/vector/          the e2e vector tier (build tag `e2e_vector`; run by `task test:e2e:vector`),
                          deployed with the compose override test/e2e/compose.vector.yml (the
                          shared read-only model volume)
test/e2e/kind/            the e2e kind tier (build tag `e2e_kind`; run by `task test:e2e:kind`): MCP
                          authorization against Keycloak in a kind cluster, with the test-only
                          manifests under test/e2e/kind/manifests/
deploy/                   Dockerfile, docker-compose.yml
.dockerignore             limits the image build context to the Go sources
.github/                  CI workflow (ci.yml), Dependabot config
scripts/                  shell scripts the Taskfile runs through Git Bash or bash (check-prereqs.sh, deploy.sh,
                          e2e-kind.sh)
Taskfile.yml              setup, build, test, test:integration, test:e2e, test:e2e:vector, test:e2e:kind, lint,
                          fmt, verify, deploy, deploy:down, deploy:list; pins golangci-lint
AGENTS.md                 targets, prerequisites, and the verification a change owes
CLAUDE.md                 imports AGENTS.md for Claude Code
```

### 3.2 Process and binary

- `papercuts-mcp serve` (default). With auth enabled, first discovers the authorization server's
  metadata (§9) and exits 1 naming the issuer when it cannot. Runs pending migrations unless
  `PAPERCUTS_AUTO_MIGRATE=false`,
  checks that the embedding config matches the DB, starts the backfill worker, and serves HTTP.
  Migrations run through goose's Postgres session locker (an advisory lock), so two processes
  starting together don't run them concurrently. `serve` exits 1 before any later startup step
  when a migration fails, when the database is ahead of the binary (it has an applied migration
  this binary does not embed), or when `PAPERCUTS_AUTO_MIGRATE=false` and migrations are pending
  (the message says to run `papercuts-mcp migrate up`). It logs one info line per migration it
  applies, or one saying none were pending.
- `papercuts-mcp migrate [up|down|status]`. Explicit migration control: `up` applies every pending
  migration, `down` rolls back exactly one, and `status` prints one line per embedded migration
  with its version, name, and `applied` or `pending` state.
- `papercuts-mcp reembed [--dims N] [--all]`. Re-embeds papercuts under the exclusive serve lock,
  so it refuses to run while `serve` is up (§6.4). Plain `reembed` embeds the stale rows and the
  rows whose `embedding_model` differs from `EMBEDDING_MODEL`, for example after changing the
  model; rows already embedded by the configured model keep their vectors, so a rerun resumes.
  `--all` marks every row stale first, for a same-named model whose build changed (§10) or a
  changed prefix. With `--dims N`, which must equal `EMBEDDING_DIMENSIONS`, it first changes the
  vector column dimension (see §6.4). It exits 1 when `EMBEDDING_ENABLED=false`, and when it stops
  with rows still stale, naming their count: it stops when no row is stale, or when its passes
  stop making progress (§6.4), for example because the embedder is down or rejects the rows left.
- `papercuts-mcp reindex`. Rebuilds `papercut_search` from `papercuts` and `addendums`, except the
  vectors, which are kept and marked stale only where the embedded text changed (§4.6). Like
  `reembed`, it refuses to run while `serve` is up.
- `papercuts-mcp healthcheck`. GETs the local server's `/healthz`, for the Docker `HEALTHCHECK` (§10).
- `papercuts-mcp version`. Prints `papercuts-mcp <version>`, set at link time.
- **Exit codes.** 0 on success; 1 on a runtime or configuration failure, in every subcommand
  (including `healthcheck`, because Docker reserves `HEALTHCHECK` status 2); 2 on a usage error
  (unknown subcommand, argument, or flag).
- **Configuration scope.** Each subcommand validates only the variables it needs: `version` and
  `healthcheck` validate every variable except `PAPERCUTS_DATABASE_URL`, `EMBEDDING_*`, and
  `PAPERCUTS_AUTH_*`, so a malformed `PAPERCUTS_LOG_LEVEL`, for example, still fails them;
  `migrate down`, `migrate status`, and `reindex` also skip the `EMBEDDING_*` variables (§6.4);
  `migrate up` and `reembed` skip only the `PAPERCUTS_AUTH_*` variables; `serve` validates all of
  them. In `internal/config` this is `Scope`: `Database`, `Embedding`, and `Auth`, which only
  `serve` sets. A configuration error prints one line per
  invalid variable on stderr and exits 1.
- Graceful shutdown on SIGINT/SIGTERM: stop accepting connections, drain in-flight requests
  (15 s timeout), stop the worker, close the pool. A second signal during shutdown kills the
  process at once. If requests are still running when the drain times out, `serve` cancels their
  contexts (MCP tool handlers included), closes their connections, waits at most 5 s for the pool
  to close, and exits 1, because it abandoned requests. A complete drain exits 0.

---

## 4. Domain model

A papercut is stored in four tables:

- **`papercuts`** (insert-only): the original report.
- **`addendums`** (insert-only): everything learned later (notes, updated workarounds, root causes,
  occurrences) and a history of state changes.
- **`papercut_metadata`** (editable, one row per papercut): type, status, severity, and links.
- **`papercut_search`** (derived, one row per papercut): values computed from the two insert-only
  tables, kept for fast search and sorting. It can be rebuilt from the two insert-only tables with
  `reindex` (§4.6), with `serve` stopped.

```mermaid
erDiagram
  PAPERCUT ||--o{ ADDENDUM : has
  PAPERCUT ||--|| PAPERCUT_METADATA : has
  PAPERCUT ||--|| PAPERCUT_SEARCH : has
  PAPERCUT {
    bigint id PK
    text title
    text description
    text workaround "original"
    jsonb context
    timestamptz created_at
  }
  ADDENDUM {
    bigint id PK
    bigint papercut_id FK
    addendum_kind kind
    text body
    jsonb context
    timestamptz created_at
  }
  PAPERCUT_METADATA {
    bigint papercut_id PK
    papercut_type type
    severity severity
    bool active
    resolution resolution
    text resolution_note
    bigint duplicate_of
    timestamptz resolved_at
    jsonb context
    timestamptz updated_at
  }
  PAPERCUT_SEARCH {
    bigint papercut_id PK
    text current_workaround
    text current_root_cause
    int occurrence_count
    timestamptz last_seen_at
    tsvector search_tsv
    vector embedding
    text embedding_model
    int embedding_version
    int embedded_version
  }
```

### 4.1 Papercut (insert-only)

| Field | Type | Notes |
|-------|------|-------|
| `id` | int | Server-assigned. |
| `title` | string, 1–200 chars | Short and searchable, phrased as the symptom (e.g. "`go test ./...` hangs when Docker is not running"). |
| `description` | string, 1–8000 chars | What happens, when it happens, and why (if known). |
| `workaround` | string, ≤ 8000, optional | The workaround known when the papercut was reported. |
| `context` | JSON object | The context of the original report. See §4.3. |
| `created_at` | timestamp | Set by the server. It is a column, not a context key. |

The report's `type` and `severity` are stored as the initial values in `papercut_metadata` (§4.5).

Lengths here and in §4.2 and §4.5 are counted in characters (Unicode code points, as Postgres
`char_length` counts them), not bytes. A `title` or `description` that is empty or whitespace-only
is rejected; accepted values are stored as given, untrimmed. U+0000 is rejected in every free-text
field and in every context key and string, because Postgres `text` and `jsonb` cannot store it.

### 4.2 Addendum (insert-only)

Addendums are immutable, timestamped entries attached to a papercut.

**Order.** A papercut's addendums are ordered by `id`, never by `created_at`. Every addendum write
holds the papercut's metadata row lock (§4.5) from before its insert until it commits, so `id`
order is commit order for each papercut. `created_at` is the transaction's start time; a writer
that started earlier can insert later, and the two addendums a `reopen: true` call writes share one
`created_at`. "Newest first" is `ORDER BY id DESC`, and "latest" means the highest `id`.

| Kind | Body | Effect on `papercut_search` |
|------|------|-----------------------------|
| `note` | required | `search_tsv` |
| `workaround` | required (the new or updated workaround) | `current_workaround`, `search_tsv`; the embedding is marked stale |
| `root_cause` | required, 1–300 chars: a one-line statement of what actually causes the papercut, written once it is known | `current_root_cause`, `search_tsv`; the embedding is marked stale |
| `occurrence` | optional (what happened this time) | `occurrence_count += 1`, `last_seen_at` |
| `state_change` | none; the details are in its context | none |

`state_change` addendums are written only by the server, never by an agent (`papercuts_add_addendum`
accepts `note`, `workaround`, and `root_cause`). One is appended in the same transaction as any change to
`active`, `resolution`, or `duplicate_of` (§4.5), so the record keeps every fix, closure, and
regression even though metadata is editable. Its context is
`{"from": {…}, "to": {…}, "cleared": {…}?}`:

- `from` and `to` hold `active`, `resolution`, `duplicate_of`, and `resolved_at` before and after
  the change. `from` also holds the `resolution_note` current when the change happened, which the
  change replaced or cleared; the new note is in metadata, so `to` omits it. Edits to the note
  between two state changes are not recorded, so only the version current at each state change is
  kept.
- `cleared` holds the metadata context keys a reactivation removed (§4.5).
- The context is built by the server. It is run through §4.4 redaction before insert (as every
  write is), and it is exempt from the §4.3 size and depth limits, which apply to agent-supplied
  contexts; a close or reopen must never fail on them.
- `state_change` contexts are not matched by `context_filter` or `context_prefer`, so keys such as
  `from` and `cleared.github.pr_url` don't make a papercut match a filter.

Rules (the service enforces them):

- `occurrence` and `workaround` on an **inactive** papercut return an error. For an occurrence, the
  agent passes `reopen: true` to `papercuts_record_occurrence`, which reactivates the papercut and
  records the occurrence in one transaction (this is the regression flow in §7.4). That call
  writes the `state_change` addendum first and the `occurrence` second, so the occurrence has the
  higher `id` and lands on an active papercut. `reopen: true` on a papercut that is already active
  is a plain occurrence: it appends no `state_change`, so an agent acting on a stale view doesn't
  fail. For a workaround, the agent reactivates the papercut first with `papercuts_update`.
- `note` is allowed on inactive papercuts, so agents can add post-mortem detail.
- `root_cause` is allowed on inactive papercuts too, for post-mortem relabelling, and leaves them
  inactive.

**Root cause.** A papercut's title is insert-only, so it keeps naming the symptom its first reporter
hit even after the cause turns out to be broader (a title naming one failing test, say, when a
server bug fails every test that polls it). A `root_cause` addendum states the cause in one line.
The body of the highest-`id` one is the papercut's **current root cause** (§4.6): every summary
shows it as `root_cause` (§8.3), full-text search weights it like the title, and it is part of the
embedded text (§6.2), so search and the duplicate check (§7.4) find the papercut by its cause. A
newer `root_cause` supersedes an older one, which stays in the history; root causes are never edited
or deleted. Its 300-character limit keeps it a label: the longer explanation goes in a `note`.

### 4.3 Context

`context` is an optional, nested JSON object of contextual key-value data. Reports and addendums
each carry an immutable one, and metadata carries an editable one (§4.5).

Validation:
- Must be a JSON object. Values can be strings, numbers, booleans, arrays of scalars, or nested
  objects.
- Keys match `^[A-Za-z0-9_-]{1,64}$`. Dots are not allowed, so dotted paths such as
  `github.pr_url` in docs and filters are unambiguous and always mean nesting.
- Maximum nesting depth is 5. Depth counts objects: the top-level object is depth 1, so five
  nested objects are accepted and a sixth is rejected. Arrays add no depth, since they hold only
  scalars.
- Maximum serialized size is 16 KB: 16384 bytes of the compact JSON serialization.
- A `null` value is rejected in a stored context (in a `context_patch` it deletes a key, §4.5).
- The rules are checked in this order: object at the top level, keys, value types, depth, size.
  An error names the rule and the dotted path to the offending key or value (for example
  `github.pr-url!`).

**Well-known keys.** These are documented in the skills and in the
`papercuts://reference/context-keys` resource. They are conventions, not enforced:

| Key | Example | Meaning |
|-----|---------|---------|
| `repo_name` | `"tgrunnagle/papercuts-mcp"` | `owner/name` of the repo where the papercut was seen. |
| `branch` | `"main"` | |
| `paths` | `["Makefile", "internal/store"]` | Files and directories involved. |
| `skills` | `["dev:review-pr"]` | Skills in use when the papercut was hit. |
| `tools` | `["go test", "docker compose"]` | CLIs, MCP tools, or commands involved. |
| `mcp_servers` | `["github"]` | |
| `agent` | `{"name": "claude-code", "model": "claude-opus-5-5"}` | The reporting agent. |
| `os` | `"darwin"` | |
| `github.issue_url` | `{"github": {"issue_url": "…"}}` | Issue that tracks the fix (typically in metadata context). |
| `github.pr_url` | `{"github": {"pr_url": "…"}}` | PR that fixes it (in metadata context, set when the fixing PR opens). While the papercut is active it marks a fix in flight (§4.5), which summaries show as `fix_pr_url` (§8.3). |
| `session_id` | `"7f3c…"` | The agent session's ID. Lets v2 count distinct sessions (§13). |
| `evidence` | `{"cmd": "go test ./...", "exit_code": 1, "error_excerpt": "…"}` | What actually failed. Keep `error_excerpt` under about 4 KB. Redaction (§4.4) applies. |
| `fix.kind` | `{"fix": {"kind": "test"}}` | In metadata context when resolving as `fixed`: what kind of change removed the papercut (`doc` \| `skill` \| `guard` \| `test` \| `tool` \| `process` \| `code`). |
| `related` | `[41, 57]` | In a report or addendum context: ids of papercuts that overlap this one without being duplicates, as JSON integers (never strings, since containment does not match `"42"` against `42`). `context_filter: {"related": [42]}` finds the papercuts that point at 42. |
| `versions` | `{"gh": "2.80.0", "claude-code": "2.1.337"}` | In a report or occurrence context: the version in use of each tool, plugin, or client the papercut involves, as a string. A CLI's key is its command name, a plugin's key is its name, and the agent client's key is its `agent.name`, each lowercased with every character outside `a-z0-9_-` replaced by `-` (`docker compose` becomes `docker-compose`), so every key passes the key rule above. `papercuts_get` returns the recorded versions (below) as `recorded_versions` (§8.3). |
| `commit` | `"5ccaf3247176aec103f6271fcf12c0da3c3024a9"` | In a report or occurrence context, always beside `repo_name`: the full SHA of `HEAD` in `repo_name` when the papercut was seen. `papercuts_get` returns the recorded commits (below) as `recorded_commits` (§8.3). |

**Recorded versions and commits.** They tell an agent which versions the friction was observed
with, so it can spot a papercut that a later release or commit may have removed (§8.4). They are
read from the insert-only record (D5) and never stored separately.

- The **recorded version** of one key under `versions` is the string value in the latest report or
  `occurrence` context that holds that key as a string. Contexts are compared by addendum `id`
  (§4.2), with the report first. It means "the friction was observed with this version", so `note`
  and `workaround` contexts never count (a note saying the friction is gone must not become the
  latest observation), and neither do `state_change` contexts or the metadata context. A
  `versions` that is not an object, and a value under it that is not a string, are ignored.
- The **recorded commit** of one `repo_name` is the `commit` value in the latest report or
  `occurrence` context that holds `repo_name` as a string and `commit` as a string matching
  `^[0-9a-f]{7,40}$`, compared the same way. Agents pass it to `git`, so a value that could be read
  as an option or a shell expression (`--output=/tmp/x`, `$(id)`) is never returned.

**Filtering semantics.** A `context_filter` object matches a papercut if the report's context,
**any of its addendums' contexts**, or its metadata context contains the filter, using JSONB
containment (`@>`). Each of the three is GIN-indexed (§5). Array
containment works naturally: `{"skills": ["x"]}` matches any context whose `skills` array includes
`"x"`. Because addendum contexts count, a papercut first reported in repo A and later seen in repo
B (through an occurrence addendum with `repo_name: B`) is found by filtering on either repo.

### 4.4 Secret redaction

Reports and addendums can't be edited, so the service redacts likely secrets in every free-text
field (`title`, `description`, `workaround`, addendum `body`, `resolution_note`), every string value
in any `context` (including a search's `context_filter` and `context_prefer`, so a filter on a
sensitive key matches the stored placeholder), and every search `query`. Matches are replaced
with `[REDACTED:<kind>]`.

**Kinds.** There are exactly eight, and because they are written into the immutable record a kind
is never renamed: `authorization` (rule 1), `secret` (rule 2 and sensitive context keys),
`github_token`, `aws_access_key`, `api_key` (`sk-` keys), `slack_token`, `private_key` (rule 3),
and `password` (rule 4).

**Placeholders are complete values.** A value that already is a `[REDACTED:<kind>]` placeholder is
never extended or replaced again, so redaction is idempotent: a second pass, such as over a
`state_change` context that copies an already redacted `resolution_note`, changes nothing.

**Order.** Redaction is the **first** step of every tool call, before validation, the duplicate
check, embedding, logging, and the write. Raw secrets never reach the embedder, the duplicate-check
queries, or the logs, including when a report returns `possible_duplicates` and writes nothing.
Length validation runs on the redacted text, so a replacement that pushes a field past its limit
returns the usual actionable `isError`, never a database constraint error.

**Sensitive names.** Both rules below share one predicate, implemented once. A name is sensitive
when its lowercased form, with `_`, `-`, and `.` removed, **ends with** one of: `password`,
`passwd`, `passphrase`, `secret`, `secretkey`, `token`, `apikey`, `accesskey`, `privatekey`,
`authorization`, `credential`, `credentials`. It is also sensitive when its **last word** is
`pass`, `pwd`, or `pat` and at least one word comes before it; words split at `_`, `-`, `.`, and a
lowercase-to-uppercase change. These three are too common inside other words (`bypass`, `compass`)
and as names on their own (`PWD`, the working directory) for the suffix rule.

- Sensitive: `DB_PASSWORD`, `PGPASSWORD`, `GITHUB_TOKEN`, `clientSecret`, `SECRET_KEY`,
  `AWS_SECRET_KEY`, `aws_secret_access_key`, `Proxy-Authorization`, `GPG_PASSPHRASE`, `MYSQL_PWD`,
  `SMTP_PASS`, `dbPass`, `GITLAB_PAT`.
- Not sensitive: `max_tokens`, `token_count`, `tokenizer`, `credential_helper`, `secret_scanning`,
  `PWD`, `OLDPWD`, `cache_bypass`.

**Names and values.** Rules 1 and 2 below find a name and its value the same way. Everywhere in
these rules, a **quote** is `"` or `'`, and a value or string closes only on the same character
that opened it, so Python reprs such as `{'password': 'a b'}` match like JSON does.

- **Name:** an identifier (`[\w.-]+`) that passes the predicate, either bare or quoted. A quote
  may have any number of backslashes before it, so `\"password\"` in escaped JSON inside a log
  line matches. A name can also be a CLI flag: `-` or `--` before it (`--password`).
- **Separator:** `=`, `:`, or `=>` (Ruby, PHP, and Perl hashes), with optional whitespace on both
  sides. For a CLI flag, whitespace alone also separates; in that form a value that starts with
  `-` isn't taken, so `--no-password --verbose` keeps `--verbose`.
- **Value end.** The first of these forms that applies decides where the value ends:
  - **Quoted** (a quote, with any backslashes before it, right after the separator): the value
    runs to the matching closing quote at the same escape level, so `\"hunter2\"` ends at the next
    `\"`, and spaces, `;`, `,`, and `&` inside are redacted. Only a quote opened right after the
    separator can close a value.
  - **Bracketed** (`[` or `{` right after the separator): the value runs to the matching close
    bracket, counting nesting and skipping brackets inside quoted strings, so
    `"Authorization":["Bearer x"]` and `"credentials": {"user": "a", "pass": "b"}` are replaced
    whole. With no matching bracket, it runs to the end of the field.
  - **URL query** (the name follows `?` or `&`): the value stops at `&`, `#`, or whitespace.
  - **Line start** (the name begins a line of a multi-line field, after optional indentation,
    `- `, `export `, or curl's `> ` and `< ` prefixes: the YAML, `.env`, and header forms): the
    value runs to the end of the line, so
    `db_password: correct horse battery staple` is redacted whole. A ` #` after the value starts a
    comment, which is kept. A YAML block indicator (`|` or `>`, with an optional `-`, `+`, or
    indentation digit) also redacts the following lines that are indented deeper than the name's
    line. Multi-line fields are `description`, `workaround`, addendum `body`, `resolution_note`, and
    string context values. A `title` or search `query` never uses this form, even at its start,
    so the title `GITHUB_TOKEN: not forwarded into devcontainer` loses only `not` instead of
    everything after the colon.
  - **Inside a quoted string** (the name follows an opening quote, as in
    `-H "Authorization: Bearer x" https://…` or `-H 'Authorization: Bearer x' https://…`): the
    value runs to that string's closing quote, so the URL after it is kept.
  - **Otherwise** (mid-line: prose, log fields, CLI flags): the value stops at whitespace.

**Value patterns** (free text and context values), applied in this order:

1. **Authorization values**, for a name ending in `authorization`. The value ends as above, except
   in the Otherwise (mid-line) form, where it covers at least two words, the scheme and the
   credential after it, so an unlisted scheme (`ApiKey abc`, `Bot x`, `SSWS x`) still loses its
   credential. A mid-line value that starts with a known scheme (`Bearer`, `Basic`, `Digest`,
   `token`, `Negotiate`, `AWS4-HMAC-SHA256`) runs to the end of the line, so a header in a log line
   loses everything after it; in a `title` or search `query` it stops at the two words instead, so
   the title `authorization: token refresh fails after laptop sleep` loses only `token refresh`.
   The other forms are unchanged, so a quoted `-H` argument keeps the URL after it. A mid-line
   mention in prose, such as the title `OAuth authorization: callback port 8080 already in use`,
   loses two words (`callback port`).
2. **Assignments to a sensitive name** (`GITHUB_TOKEN=…`, `?access_token=…`, `CLIENT_SECRET: …`,
   `"password": "…"`, `--password …`). Only the value is replaced. In prose, a mid-line
   `name: word` matches too, so `invalid token: signature mismatch` loses `signature`. Losing one
   word is the accepted cost: requiring the value to look like a credential would miss real
   passwords.
3. **Well-known key formats:** GitHub tokens (`ghp_`, `gho_`, `ghs_`, `github_pat_`), AWS access key
   IDs, Anthropic and OpenAI keys (`sk-…`), Slack tokens (`xox…`), and PEM private-key blocks.
4. **Passwords in connection strings and user arguments:** `scheme://user:PASSWORD@host`, and the
   part after the first `:` in the argument to `-u` or `--user` (`curl -u admin:hunter2`).

One exception to the order: PEM private-key blocks (rule 3) are replaced first, whole, as
`private_key`. Otherwise rule 2 would replace only the first line or word of a block assigned to a
sensitive name (`SSH_PRIVATE_KEY=-----BEGIN …` in an `env` dump), removing the BEGIN marker rule 3
needs and leaving the key body in the clear.

**Key names** (context only). When a context key is a sensitive name, its string and number
values, or every string and number under it, are replaced with `[REDACTED:<kind>]`, whatever they
look like (a number becomes that string). Booleans and `null` are left alone: they can't hold a
secret, and in a `context_patch` a `null` is a key delete.

The write response includes `redacted: ["<kind>", …]` when anything was replaced, so the agent
knows. Redaction is on by default (`PAPERCUTS_REDACT=true`). It is a safety net, not a guarantee;
the skills still tell agents never to include secrets in any field or search query. Operator-driven
redaction of existing rows is v2.

`resolution_note` and metadata context are editable, but the next state change copies the note
current at that moment, and any fix links it removes, into an insert-only `state_change` addendum
(§4.2). Intermediate note edits aren't recorded. The skills warn that a resolution note becomes
part of the permanent record, like any report or addendum text.

### 4.5 Metadata and state (editable)

`papercut_metadata` holds the parts of a papercut that people and agents need to correct or update.
It is edited directly through `papercuts_update`. Changes are last-writer-wins. State changes are
recorded as `state_change` addendums (§4.2), along with the note current at each one. Other edits
keep no history in v1 (§13): type, severity, context, and note edits between state changes.

| Field | Type | Notes |
|-------|------|-------|
| `type` | `friction` \| `bug`, default `friction` | What the papercut records. **Bug**: software that does not do what it is meant to do, whoever ships it. **Friction**: any other problem in the workflow around the work, such as a misleading doc, a setup trap, a flaky test, or a command that needs a non-obvious flag. The definition does not depend on `repo_name`, because one papercut can be seen in several repositories (§4.3) and has one type. |
| `severity` | `low` \| `medium` \| `high`, default `medium` | Defined by consequence. `low`: a minor detour. `medium`: costs real time or needs a non-obvious workaround. `high`: blocks the task, or risks bad output, without the workaround. For a bug, it measures the consequence for whoever hits the bug. Used to rank papercuts for fixing. |
| `active` | bool | `true` on create. |
| `resolution` | enum | Required when inactive, null when active. |
| `resolution_note` | string, ≤ 8000 | Why or how it was resolved. Required when inactive. |
| `duplicate_of` | int | Required when, and only when, `resolution = duplicate`. |
| `resolved_at` | timestamp | Set by the server when the papercut becomes inactive, and reset to now when `resolution` changes on an inactive papercut (below); cleared when it is reactivated. |
| `context` | JSON object | Editable links and annotations, such as `github.issue_url`, `github.pr_url`, and `fix.kind` (§4.3). Updated with `context_patch` (below). |
| `updated_at` | timestamp | Set by the server when anything changes. |

**Update semantics** (`papercuts_update`):

- An omitted field is unchanged. `null` is rejected for every field; it is only meaningful inside
  `context_patch`, as a key delete. A call that sets no field returns an `isError`.
- **Locking.** Every `papercuts_update`, `papercuts_record_occurrence`, and
  `papercuts_add_addendum` first reads the papercut's metadata row with `SELECT … FOR UPDATE`
  (together with the `duplicate_of` target, if one is named, locked in id order). The diff, the
  no-op check, the inactive-only rules (§4.2), and the `state_change` before-values are all
  computed from that locked read, so concurrent writes serialize instead of recording wrong
  history, hitting a CHECK constraint, or landing a workaround on a papercut that was just closed.
- **Lock order.** Every write path takes its locks in one order: the shared serve lock (§6.4),
  then the duplicate-check lock (`papercuts_report` only, §7.4), then metadata rows in id order,
  then the projection row. Holding to it keeps the write paths from deadlocking one another.
- `resolution`, `resolution_note`, and `duplicate_of` are accepted only when the result is
  inactive: either the call passes `active: false`, or the papercut is already inactive. Otherwise
  the call returns an `isError` that says to pass `active: false`. `active: true` together with
  any of them is also an `isError`.
- On a papercut that is **already inactive**, `active: false` counts as unchanged and doesn't
  require the resolution fields; a call can pass any subset of them. Changes behave as follows:
  - Changing `resolution` sets `resolved_at` to now, so a papercut moved to `fixed` enters the
    regression pool (§7.4) and sorts by its new fix date. Changing only `resolution_note` or
    `duplicate_of` keeps `resolved_at`.
  - When the resulting resolution isn't `duplicate` and the call doesn't pass `duplicate_of`, the
    server clears the stored `duplicate_of` itself (since `null` can't be sent), so
    `duplicate` → `wont_fix` works in one call. A call that passes `duplicate_of` when the
    resulting resolution isn't `duplicate` returns an `isError` ("duplicate_of requires
    resolution: duplicate"); a passed value is never dropped silently.
- A field set to the value it already has is not a change. A call that changes nothing is a no-op:
  it returns the current metadata and touches neither `updated_at` nor the record. Repeating a call
  therefore leaves the same state as making it once, which is what `idempotentHint` claims (§8.3).
- **`context_patch`** is a JSON merge patch (RFC 7396): `null` deletes a key, objects merge, and
  arrays and scalars replace. Redaction (§4.4) runs on the patch first. Then, in this order: the
  reactivation removal (below) if the call reactivates the papercut, the merge, and §4.3
  validation (keys, depth, 16 KB size) of the **merged** document. Because the removal runs before
  the merge, a patch that sets `github.pr_url` in the same call as `active: true` keeps it, and a
  repeat of that call is a no-op. A patch that is not a JSON object, or a merged result that fails
  validation, returns an `isError` that names the rule and leaves the metadata unchanged.

State rules:

- Setting `active = false` requires `resolution` and `resolution_note`. Setting `active = true`
  clears `resolution`, `resolution_note`, `duplicate_of`, and `resolved_at`. It also removes the
  `fix` and `github.pr_url` keys from metadata context, since they describe a fix that didn't hold.
  `github.issue_url` is kept, because the issue usually still tracks the work.
- **Fix in flight.** An active papercut whose metadata context holds `github.pr_url` as a string
  has a fix in flight: the fix skill sets the key when the fixing PR opens and leaves the papercut
  active until the PR merges (§8.4). Summaries show it as `fix_pr_url` when it is a GitHub pull
  request URL (§8.3). Because reactivation removes `github.pr_url`, it also ends a fix in flight,
  so a reopened papercut never advertises a PR that didn't hold.
- Any change to `active`, `resolution`, or `duplicate_of` appends a `state_change` addendum (§4.2)
  in the same transaction, holding the before and after values and any context keys the change
  removed. This covers `papercuts_update` and `papercuts_record_occurrence` with `reopen: true`.
- Resolution values: `fixed` (a change removed the friction or fixed the bug), `obsolete` (the tool
  or code is gone), `duplicate`, `wont_fix` (real, but intentionally accepted), `invalid` (noise:
  not a papercut, a one-off mistake, or a report that fails the filing bar in §8.4).
- `duplicate_of` must name a different papercut that is **not itself a duplicate**. It may be
  active or inactive (for example, a papercut already closed as `fixed` or `wont_fix`). If the
  target is a duplicate, the error names the root it resolves to (following `duplicate_of`), so the
  agent can retry against that one. Chains can still form later (A is marked a duplicate of B, then
  B of C), so readers follow `duplicate_of` to the root; `papercuts_get` returns that root as
  `duplicate_root`. **Cycles can't form**: closing a cycle would require targeting a papercut that
  already has a `duplicate_of`, and because both metadata rows are locked in id order, two
  concurrent updates can't make two papercuts duplicates of each other.

### 4.6 Search projection (derived)

`papercut_search` holds values computed from the insert-only tables. The service updates it in the
same transaction as each write.

`papercuts-mcp reindex` recomputes every field below except the vectors:

- It takes the same exclusive advisory lock as `reembed` (§6.4) and fails fast while any `serve`
  holds its shared session lock. Every write also takes that key shared for its own transaction
  (§6.4, "Closing the gap"), so no occurrence, addendum, or backfill write can interleave with it.
- It updates rows in place (inserting any that are missing, as stale). It keeps `embedding`,
  `embedding_model`, and `embedding_version`. Because title and description are insert-only, the
  embedded text (§6.2) can only differ if `current_workaround` or `current_root_cause` changed;
  only then does it bump `embedding_version`, marking that row stale for the backfill worker. An
  unchanged corpus is never re-embedded.

| Field | Derived from |
|-------|--------------|
| `current_workaround` | The body of the `workaround` addendum with the highest `id` (§4.2), or else the report's `workaround`. |
| `current_root_cause` | The body of the `root_cause` addendum with the highest `id` (§4.2), or NULL when there is none. A `root_cause` addendum sets it and bumps `embedding_version`, as a `workaround` addendum does for `current_workaround`. |
| `occurrence_count` | 1 (the report) plus the number of `occurrence` addendums. |
| `last_seen_at` | The greatest `created_at` among the report and its `occurrence` addendums. A live write sets it to `GREATEST(last_seen_at, created_at)`, so it matches what `reindex` computes. |
| `search_tsv` | Title and current root cause (weight A), description (B), current workaround (C), and `note` and `workaround` addendum bodies (D). A superseded root cause is not in it. |
| `embedding`, `embedding_model`, `embedding_version`, `embedded_version` | See §6. The embedding is **stale** when `embedded_version` differs from `embedding_version`. |

---

## 5. Database schema (v1 migrations `0001_init.sql`, `0002_embedding.go`, `0003_root_cause.sql`, and `0004_papercut_type.sql`)

```sql
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TYPE severity       AS ENUM ('low', 'medium', 'high');
CREATE TYPE resolution     AS ENUM ('fixed', 'obsolete', 'duplicate', 'wont_fix', 'invalid');
CREATE TYPE addendum_kind  AS ENUM ('note', 'workaround', 'occurrence', 'state_change');
-- 0003 adds 'root_cause' to addendum_kind (below).

-- Insert-only: the original report
CREATE TABLE papercuts (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  title        TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
  description  TEXT NOT NULL CHECK (char_length(description) BETWEEN 1 AND 8000),
  workaround   TEXT CHECK (workaround IS NULL OR char_length(workaround) <= 8000),
  context      JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Insert-only: later information
CREATE TABLE addendums (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  papercut_id  BIGINT NOT NULL REFERENCES papercuts(id) ON DELETE CASCADE,
  kind         addendum_kind NOT NULL,
  body         TEXT CHECK (body IS NULL OR char_length(body) <= 8000),
  context      JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (kind IN ('occurrence', 'state_change') OR body IS NOT NULL)
);

-- Editable: type, status, severity, links
CREATE TABLE papercut_metadata (
  papercut_id     BIGINT PRIMARY KEY REFERENCES papercuts(id) ON DELETE CASCADE,
  -- type papercut_type is added by migration 0004 (below).
  severity        severity NOT NULL DEFAULT 'medium',
  active          BOOLEAN NOT NULL DEFAULT true,
  resolution      resolution,
  resolution_note TEXT CHECK (resolution_note IS NULL OR char_length(resolution_note) <= 8000),
  duplicate_of    BIGINT REFERENCES papercuts(id),
  resolved_at     TIMESTAMPTZ,
  context         JSONB NOT NULL DEFAULT '{}'::jsonb,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (active = (resolution IS NULL)),
  CHECK (active = (resolved_at IS NULL)),
  CHECK (active OR resolution_note IS NOT NULL),
  CHECK ((duplicate_of IS NOT NULL) = (resolution IS NOT DISTINCT FROM 'duplicate')),
  CHECK (duplicate_of <> papercut_id)
);

-- Derived: rebuildable search projection
CREATE TABLE papercut_search (
  papercut_id        BIGINT PRIMARY KEY REFERENCES papercuts(id) ON DELETE CASCADE,
  current_workaround TEXT,
  -- current_root_cause TEXT is added by migration 0003 (below).
  occurrence_count   INTEGER NOT NULL DEFAULT 1 CHECK (occurrence_count >= 1),
  last_seen_at       TIMESTAMPTZ NOT NULL,
  search_tsv         TSVECTOR NOT NULL,
  -- embedding vector(N) is added by migration 0002, a Go migration that is given
  -- the configured EMBEDDING_DIMENSIONS (§6.4), together with its HNSW index.
  embedding_model    TEXT,
  embedding_version  INTEGER NOT NULL DEFAULT 1,  -- bumped whenever the embedded text changes
  embedded_version   INTEGER                      -- embedding_version the stored vector came from
);

-- Immutability guards: triggers reject any UPDATE on papercuts and addendums.
CREATE FUNCTION reject_record_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% is insert-only: UPDATE is not allowed', TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END
$$;
CREATE TRIGGER papercuts_insert_only BEFORE UPDATE ON papercuts
  FOR EACH ROW EXECUTE FUNCTION reject_record_update();
CREATE TRIGGER addendums_insert_only BEFORE UPDATE ON addendums
  FOR EACH ROW EXECUTE FUNCTION reject_record_update();

-- The record: "all papercuts for a repo", context filters, fuzzy titles, timelines
CREATE INDEX papercuts_context_idx     ON papercuts USING gin (context jsonb_path_ops);
CREATE INDEX papercuts_repo_idx        ON papercuts ((context->>'repo_name'), created_at DESC);
CREATE INDEX papercuts_title_trgm_idx  ON papercuts USING gin (title gin_trgm_ops);
CREATE INDEX addendums_papercut_idx    ON addendums (papercut_id, id);
CREATE INDEX addendums_context_idx     ON addendums USING gin (context jsonb_path_ops);
CREATE INDEX addendums_repo_idx        ON addendums ((context->>'repo_name'), papercut_id);
-- Metadata: state filters and fix-planning views
CREATE INDEX metadata_state_idx        ON papercut_metadata (active, severity);
CREATE INDEX metadata_resolved_idx     ON papercut_metadata (resolution, resolved_at DESC) WHERE NOT active;
CREATE INDEX metadata_context_idx      ON papercut_metadata USING gin (context jsonb_path_ops);
-- Projection: ranking and sorting
CREATE INDEX search_tsv_idx            ON papercut_search USING gin (search_tsv);
CREATE INDEX search_seen_idx           ON papercut_search (last_seen_at DESC);
CREATE INDEX search_occurrences_idx    ON papercut_search (occurrence_count DESC);
CREATE INDEX search_stale_idx          ON papercut_search (papercut_id)
  WHERE embedded_version IS DISTINCT FROM embedding_version;
-- 0002 (Go): ALTER TABLE papercut_search ADD COLUMN embedding vector(N);
--            CREATE INDEX search_embedding_idx ON papercut_search USING hnsw (embedding vector_cosine_ops);

-- 0003 (0003_root_cause.sql)
ALTER TYPE addendum_kind ADD VALUE IF NOT EXISTS 'root_cause';
ALTER TABLE papercut_search ADD COLUMN current_root_cause TEXT;

-- 0004 (0004_papercut_type.sql)
CREATE TYPE papercut_type AS ENUM ('friction', 'bug');
ALTER TABLE papercut_metadata ADD COLUMN type papercut_type NOT NULL DEFAULT 'friction';
```

The block above is the shipped schema, name for name. 0001's down step drops the tables, the trigger
function, and the enum types, and keeps the extensions. 0002's up step rejects a dimension outside 1
to 2000 before it changes anything; its down step is described in §6.4. 0003's up step gives every
existing row a NULL `current_root_cause`, which leaves its `search_tsv` and embedded text unchanged,
so nothing is marked stale. Its down step drops `current_root_cause` and keeps the `root_cause` enum
value and every `root_cause` addendum: the record is insert-only, and Postgres cannot drop an enum
value without rebuilding the type. A binary without 0003 ignores those addendums. After a down and a
second up, `current_root_cause` is NULL on every row while `search_tsv` and the vectors written
before the down still hold the root cause, until the papercut's next `root_cause` addendum or a
`reindex` (§4.6) repairs the row; run `reindex` after a down and re-up. 0004's up step gives every
existing row the type `friction` and changes nothing else, so nothing is marked stale. Its down step
drops the column and the enum type and is **lossy**: the papercuts stay, but the types set before
the down are lost, and a second up gives every row `friction` again. Migrations are frozen once
merged: goose records versions, not file contents, so schema changes are new migrations.

A report creates its `papercuts`, `papercut_metadata`, and `papercut_search` rows in one
transaction. Hard deletes are not exposed in v1. `ON DELETE CASCADE` is only for manual cleanup by
an operator.

---

## 6. Embeddings

### 6.1 Embedder interface

```go
type Embedder interface {
    EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
    EmbedQuery(ctx context.Context, text string) ([]float32, error)
    Model() string
    Dimensions() int
}
```

Implementations:
- `embed.Client`: `POST {EMBEDDING_BASE_URL}/embeddings` with `{model, input}` and an optional
  `Authorization: Bearer {EMBEDDING_API_KEY}` header. It supports the optional
  `EMBEDDING_DOCUMENT_PREFIX` / `EMBEDDING_QUERY_PREFIX` settings, which models such as
  `nomic-embed-text` need (`search_document: ` / `search_query: `). With
  `EMBEDDING_REQUEST_DIMENSIONS=true` it also sends `dimensions: EMBEDDING_DIMENSIONS`, which
  OpenAI `text-embedding-3-*` models use to shorten their vectors (e.g. `text-embedding-3-large`
  at 1536).
- `noop`: used when `EMBEDDING_ENABLED=false`. Vector search is skipped. Its embed calls return
  the `embed.ErrDisabled` sentinel, so callers can tell a disabled embedder from a failing one.
- `fake`: deterministic hash-based vectors for tests.

**Data sent to the embedder.** The embedder receives the text of every papercut (title,
description, current root cause, and current workaround) and every search query, after redaction (§4.4). With the
default Ollama setup this never leaves the machine. With a hosted `EMBEDDING_BASE_URL` (OpenAI, for
example), it goes to that provider. The README and §9 say so.

### 6.2 What gets embedded

The embedded text is
`title + "\n\nRoot cause: " + current_root_cause + "\n\n" + description + "\n\nWorkaround: " + current_workaround`.
The `"\n\nRoot cause: "` part is omitted when the papercut has no root cause, and the
`"\n\nWorkaround: "` suffix when it has no workaround, so a papercut with neither embeds
`title + "\n\n" + description`, and one without a root cause embeds exactly what it did before
migration 0003. A `workaround` or `root_cause` addendum increments `embedding_version`, which marks
the embedding stale. The report path and the backfill worker build the text with one function,
`papercuts.EmbeddedText`; a new report has no root cause.

### 6.3 Lifecycle

- **Timeouts.** `EMBEDDING_TIMEOUT` (default 5 s) bounds the embed on report and every query
  embed: every call with one text. A call with more than one text (a backfill or `reembed` batch)
  uses a fixed 60 s instead, so a slow batch on a local model is not counted as a failure. The
  client does not retry; the backfill worker's backoff does.
- **On report:** the new text is embedded synchronously, with a timeout
  (`EMBEDDING_TIMEOUT`, default 5 s), after redaction and before the create transaction opens.
  That vector is used for the duplicate check and stored with the row
  (`embedded_version = embedding_version = 1`). If embedding fails, the row is stored without a
  vector, so it is stale, and the duplicate check runs without the vector signal.
- **Backfill worker:** every `EMBEDDING_BACKFILL_INTERVAL` (default 30 s), embeds stale rows in
  batches of 32, with exponential backoff while the embedder is failing: the wait doubles from the
  interval up to 5 minutes and returns to the interval after the first cycle that does not fail.
  - When a batch fails, its rows are retried one at a time in the same cycle, so a row the
    embedder always rejects (for example, text over the model's context window) does not block
    the rest of its batch. A row that fails alone stays stale and is retried on later cycles.
  - Each cycle walks the stale rows once in id order, so the embedder is offered each row at most
    twice per cycle and a cycle always ends. A cycle ends early when every row of a batch fails,
    even alone, since the embedder is then likely down. The next cycle starts after the last id
    the previous one reached and wraps around to the lowest id, so a run of always-rejected rows
    longer than a batch cannot keep the rows behind it stale.
  - Only one worker runs at a time across all `serve` processes. For each cycle the worker acquires
    a connection and opens a transaction on it that does **nothing but** call
    `pg_try_advisory_xact_lock`; a process that doesn't get the lock skips the cycle. That
    transaction writes nothing, so it takes no row locks. It is committed at the end of the cycle,
    which releases the lock, so the lock can't leak onto a pooled connection.
  - For each row it records the `embedding_version` it read, embeds without holding row locks, and
    writes back in its own short transaction through the pool, never inside the cycle lock's
    transaction. The write-back transaction calls `pg_try_advisory_xact_lock_shared` on the serve
    key first (§6.4) and skips the row if that fails, then runs
    `UPDATE … SET embedding = $v, embedded_version = $snap, embedding_model = $m
    WHERE papercut_id = $id AND embedding_version = $snap` and commits. Its row lock is released
    at once, so occurrence and addendum writes never wait on embedder calls. If a `workaround`
    addendum committed in the meantime, the update matches nothing and the row stays stale for the
    next cycle.
  - `serve` starts the worker after its startup checks and before it accepts requests, and stops
    it after the request drain and before the pool closes. Stopping cancels the embedder call in
    flight and commits the cycle lock's transaction, and is bounded at 5 s. With
    `EMBEDDING_ENABLED=false` no worker runs.
- **Query time:** if embedding the query fails or times out (`EMBEDDING_TIMEOUT`), the vector list
  is dropped from fusion. The response includes `"degraded": ["vector"]` so agents know, and the
  server writes one debug-level log line per such search, without the query. With
  `EMBEDDING_ENABLED=false` the query is never embedded and **every** search response, in query
  mode and in browse mode, carries `"degraded": ["vector"]`, so agents always know semantic
  matching is off; no log line is written for it.

### 6.4 Model and dimension changes

**Dimensions.** `EMBEDDING_DIMENSIONS` must be between 1 and 2000, because pgvector's HNSW index
supports at most 2000 dimensions on the `vector` type. Config validation rejects larger values and
suggests `EMBEDDING_REQUEST_DIMENSIONS` for models that can shorten their output.

- **First install.** Migration 0002 is a goose Go migration. It creates the `embedding` column with
  the configured dimension, so a fresh install with any supported model needs no extra step.
  - The dimension is passed in explicitly when the migrations are registered (the migration never
    reads the environment). Only `migrate up` (and auto-migrate in `serve`) needs a valid
    `EMBEDDING_DIMENSIONS`; `migrate down` and `migrate status` work without embedding config.
  - 0002's down step drops the HNSW index and the `embedding` column, and sets `embedding_model`
    and `embedded_version` to NULL. This discards every vector, which is safe because they are
    rebuildable: after the next `up`, the backfill worker re-embeds every row.
  - A later `up` creates the column with the dimension configured at that time.
- **Changing the dimension later.** At startup, `serve` compares `EMBEDDING_DIMENSIONS` with the
  column's dimension, whether or not embeddings are enabled. If they differ, it refuses to start
  and points to `papercuts-mcp reembed --dims N`.
- **The serve lock.** Every `serve` process holds a shared Postgres session advisory lock for its
  lifetime; `reembed` and `reindex` take the same lock exclusively and fail fast if a server is
  running. A session lock belongs to one backend connection, so each holder takes it on a
  **dedicated connection** opened with `pgx.Connect`, outside the pool (pgxpool would otherwise
  recycle the connection after `MaxConnLifetime` and drop the lock without notice). `serve` pings
  that connection every 30 s. If the connection is lost, it reconnects and re-acquires the shared
  lock; if it can't (because `reembed` or `reindex` now holds it), `serve` logs why and exits
  non-zero.
- **Closing the gap.** The session lock detects a running server; it doesn't by itself stop writes
  in the seconds between a lost connection and the next ping. So every write transaction in
  `serve` calls `pg_try_advisory_xact_lock_shared` on the same key as its **first statement**,
  before any row lock or write, and holds it until it commits; backfill write-backs do the same in
  their own short transactions (§6.3). No write can interleave with `reembed` or `reindex`.
  - If `reembed` or `reindex` holds the key exclusively, a tool write returns an `isError` with
    `structuredContent` `{"code": "maintenance"}` and the message "the database is under
    maintenance (reembed or reindex is running)", and a write-back is skipped (the row stays
    stale).
  - This refusal can only happen in that gap, and the process that returns it exits at its next
    ping. So clients should treat it like a dropped connection: a retry succeeds only once
    maintenance ends and the server is restarted.
  - `reembed`'s own backfill loop (below) runs while `reembed` holds the key exclusively, so its
    write-backs skip the shared-lock call, which would always fail against `reembed`'s own lock.
- **`reembed --dims N`** requires `serve` to be stopped (it takes the serve lock exclusively, on
  a dedicated connection, and exits 1 with "a papercuts-mcp server is running; stop it first"
  when it can't). `N` must equal `EMBEDDING_DIMENSIONS`, because the embedder client rejects
  vectors of any other length; otherwise it exits 1 before changing anything. If the column is
  not already `vector(N)`, it runs **one transaction** that sets `embedding`, `embedding_model`,
  and `embedded_version` to NULL on every row, drops the HNSW index, alters the column to
  `vector(N)`, and recreates the index (fast, since the column is empty). If the column is already
  `vector(N)`, it skips that step. Without `--dims`, it exits 1 when the column's dimension
  differs from `EMBEDDING_DIMENSIONS`, pointing to `--dims`.
  - It then marks rows from another model stale (every row, with `--all`) and runs backfill passes,
    with the shared-lock call skipped, until no stale rows remain. A pass offers every stale row to
    the embedder once, unless it ends early on a batch the embedder failed on row by row (§6.3);
    the next pass resumes after that batch. `reembed` also stops after a full pass that embeds
    nothing, or once passes in a row that each end early without embedding anything have together
    offered every stale row (a long run of rejected rows, or an embedder that is down), so a row
    the embedder always rejects can't hold the exclusive lock forever, and then exits 1 naming the
    count of rows still stale. It logs one info line per
    batch of 32 with the remaining stale count, and one summary line.
  - The backfill is driven by the stale state, so rerunning the same command after an
    interruption (SIGINT or SIGTERM, an embedder failure, or rows left stale) resumes where it
    stopped instead of discarding finished vectors.

**Model.** The vector list and the duplicate check only compare against rows whose
`embedding_model` equals the configured model, so vectors from different models are never mixed.
At startup, with embeddings enabled, `serve` marks rows with a different `embedding_model` stale
(it sets their `embedded_version` to NULL), and the backfill worker re-embeds them. Until it does, those rows
appear only in the full-text and trigram lists.

---

## 7. Search and duplicate detection

### 7.1 Retrieval lists

Each list applies the same filters (`state`, `type`, `resolution`, `context_filter`, `severity_min`,
`seen_since`, `resolved_since`; see §8.3) and returns up to 50 candidate IDs, in rank order. One
builder turns the filters into a WHERE clause over `papercuts`, `papercut_metadata`, and
`papercut_search`, with every value a bound parameter. `context_filter` matches when the report's
context, the metadata context, or the context of an addendum whose kind is not `state_change`
contains it (`@>`, §4.3); `type` takes one value, and omitting it returns both types; `severity_min`
follows the enum order `low < medium < high`; `seen_since` compares `last_seen_at` and
`resolved_since` compares `resolved_at`, both inclusive.

1. **Full-text:** `search_tsv @@ websearch_to_tsquery('simple', $q)`, ranked by `ts_rank_cd`, then
   by id descending. Before the query is parsed, every `-` that begins a token outside a quoted
   phrase is removed, so `-race` becomes `race` and `--no-verify` becomes `no-verify`:
   `websearch_to_tsquery` reads a leading `-` as NOT, and agents search for command-line flags far
   more often than they mean to exclude a word. A hyphen inside a word is kept. Quoted phrases and
   `OR` keep their meaning; agents cannot negate a term in v1.
2. **Trigram:** `$q <% title`, ranked by `word_similarity($q, title)`, then by id descending, with
   `pg_trgm.word_similarity_threshold` set to `SEARCH_TRIGRAM_THRESHOLD` (default 0.3) in the
   list's own transaction by `set_config('pg_trgm.word_similarity_threshold', $1, true)`.
   `SET LOCAL` takes no bind parameters; `set_config` with `is_local` has the same transaction
   scope, so the setting never stays on a pooled connection. Word similarity compares the query
   against the best-matching part of the title, so short queries (`docker`) and substitution typos
   (`dicker`, about 0.4 against "…Docker…") match long titles. Transpositions in short words score
   lower (`dokcer` is about 0.29) and are not a goal of the trigram list; lowering the threshold to
   catch them would add noise to every query. Loose matches only add a candidate to one list, and
   fusion ranks it. Whole-string `similarity()` is used only to compare title with title in the
   duplicate check (§7.4).
3. **Vector:** `embedding <=> $qvec`, ranked by cosine distance, restricted to rows whose
   `embedding_model` is the configured model; a stale row that still holds a vector from that
   model takes part with it. The list takes a vector, not text, so the caller decides what to do
   when embedding fails (§7.2), and it checks the vector's length against `EMBEDDING_DIMENSIONS`
   before any SQL runs. It rejects an all-zero vector too: its cosine distance is 0/0, which
   pgvector returns as NaN. Every call runs in its own transaction with
   `SET LOCAL hnsw.iterative_scan = relaxed_order` and `hnsw.ef_search = 100` (pgvector 0.8 or
   later), so selective filters still return enough rows: every call is filtered, by model and
   `state` at least. pgvector 1.0 turns iterative scans on by default, in `strict_order`; the
   list sets its own values either way. Results are re-sorted by distance in Go, then by id descending, because
   relaxed order can return them slightly out of order.

An integration test runs each list with a selective filter (for example, a single repo) and checks
that it still returns every matching row. On a test-sized corpus the planner scans the vector
list's tables exactly rather than through the HNSW index, which is right in production, so the
vector test forces the index plan (`enable_seqscan` and `enable_sort` off), asserts it, and checks
that the same query with `hnsw.iterative_scan = off` misses rows.

### 7.2 Fusion

The lists are combined with Reciprocal Rank Fusion in Go: `score(d) = Σ 1/(60 + rank_i(d))`. The
lists run concurrently, and the fusion code is pure and unit-tested.

**Context preference.** `context_prefer` is a boost, not a list. A result whose report, addendum,
or metadata context contains the `context_prefer` object has its fused score multiplied by 1.25.
Only results already found by a relevance list are boosted, so an agent can prefer its own repo's
papercuts without unrelated same-repo papercuts crowding out relevant ones. In browse mode (§7.3),
preferred papercuts sort first, then by `sort`, and carry `match: ["context"]`; browse results have
no `score`, which only query mode returns. Fused scores that tie are ordered by `id DESC`.

Each result includes `match` reasons (`["fulltext", "trigram", "vector", "context"]`) so agents can
tell how confident a result is.

### 7.3 Browse mode (no query)

When `query` is empty, or only whitespace after redaction, search becomes a filtered list sorted
by `sort`: `last_seen` (default, by `last_seen_at`), `occurrences` (by `occurrence_count`),
`severity` (by severity, then `occurrence_count`), `created` (by `created_at`), or `resolved` (by
`resolved_at`). Every sort key is descending, and every order ends with `id DESC` as a
tie-breaker. Fix-planning agents use `sort=occurrences` or `sort=severity`, and
`resolution=fixed, sort=resolved` to see what was fixed recently.

Pagination uses an opaque, URL-safe `cursor`: a keyset over (preferred, sort key, id), where
`preferred` is whether the papercut matches `context_prefer` and is present only when
`context_prefer` is set. `next_cursor` is returned only when more rows exist. Every sort key is
non-null for the rows it can apply to (see `sort=resolved` below), so the keyset comparison never
meets a NULL. A cursor is bound to the filters, `context_prefer`, and `sort` it was issued with
(through a hash of their normalized values; `limit` is not bound and may change between pages).
Reusing it with any of them changed returns an `isError`: *"cursor was issued for a different
search; repeat the search without cursor"*. A cursor that does not decode returns an `isError`
naming `cursor`.

**Parameter rules** (violations return an `isError` naming the conflict):

- `resolution` or `resolved_since` imply `state=inactive` when `state` is omitted. Passing either
  with `state=active` is an error, since it could never match.
- `sort=resolved` requires `state=inactive`, given or implied, because active papercuts have no
  `resolved_at`.
- **Query mode** (non-empty `query`) returns a single page ranked by relevance and never returns
  `next_cursor`. It rejects `sort` and `cursor`, so an agent never silently gets an order it
  didn't ask for.
- `limit` is 1 to 50 (default 10). `seen_since` and `resolved_since` are RFC 3339 timestamps.
  `context_filter` and `context_prefer` must be JSON objects. An unknown `state`, `type`,
  `resolution`, `severity_min`, or `sort` names the accepted values. Every parameter is checked
  before the query is embedded or any list runs.

### 7.4 Duplicate check on report

`papercuts_report` checks the new report against two pools before it creates anything (with
`confirm_new: true` it still scores them, only for the log line below):

- **active** papercuts, where a match is a likely **duplicate**
- papercuts resolved as `fixed` within `DEDUP_REGRESSION_WINDOW_DAYS` (default 90), where a match
  is a likely **regression**: the fix didn't hold

The check ignores the type (§4.5): the same problem filed under the other type still matches, and
each candidate's summary shows its `type`, so the agent can correct a wrong one.

The pools are small (a local install holds thousands of papercuts at most), so the duplicate check
computes **exact** scores over each pool instead of using the HNSW index: the pool is selected in a
`MATERIALIZED` CTE, then scored. Approximate search can't drop a real candidate this way.

The check uses three signals. Each is computed only from the new report's text:

- **Vector:** cosine similarity between the embedding of the new report (title, description, and
  workaround, as in §6.2) and each candidate's embedding.
- **Trigram:** `similarity(title, $new_title)`, whole title against whole title.
- **Full-text:** the new report's **title** lexemes combined with OR (not AND, which would require a
  candidate to contain every word), ranked by `ts_rank_cd` against the candidate's `search_tsv`.
  Each lexeme is a quoted operand, so no title text is read as tsquery syntax. The stop words below
  apply only to the floor.

A candidate's `search_tsv` and embedding both include its current root cause (§4.6, §6.2), so a new
report that names the cause can match a papercut titled after another symptom of it. The trigram
signal compares title with title only. The vector signal reads the stored embedding whatever its
`embedded_version`, so until the backfill worker re-embeds a row after a `root_cause` addendum, the
vector signal still sees the text without it; the full-text signal sees it at once.

A candidate matches if any of these holds:

- vector cosine similarity ≥ `DEDUP_VECTOR_THRESHOLD` (default 0.85)
- trigram similarity ≥ `DEDUP_TRIGRAM_THRESHOLD` (default 0.6)
- the candidate ranks first in at least two of the three signals, counting a signal only when its
  score also clears a floor. This still works when the embedder is down (full-text and trigram
  both rank it first).

Ranks are computed **per pool** (the active pool and the regression pool are ranked separately). A
candidate with a zero score has no rank in that signal, and a vector score exists only when both
the new report and the candidate have a vector from the configured model (§6.4). Candidates tied
for the best score all rank first. The floors keep the rule from firing on tiny pools, where the
only row ranks first on everything:

| Signal | Floor for the two-of-three rule |
|--------|----------------------------------|
| Vector | cosine similarity ≥ 0.70 |
| Trigram | title `similarity` ≥ 0.3 |
| Full-text | the candidate's `search_tsv` holds at least two of the new title's lexemes, ignoring a built-in list of common stop words, which the `simple` configuration keeps |

The floors are constants. The stop words are one Go variable, `papercuts.DedupStopWords`, holding
common English function words: `a`, `about`, `am`, `an`, `and`, `are`, `as`, `at`, `be`, `been`,
`being`, `but`, `by`, `can`, `could`, `did`, `do`, `does`, `for`, `from`, `had`, `has`, `have`,
`he`, `her`, `his`, `how`, `i`, `if`, `in`, `into`, `is`, `it`, `its`, `me`, `my`, `no`, `nor`,
`not`, `of`, `on`, `or`, `our`, `she`, `should`, `so`, `than`, `that`, `the`, `their`, `them`,
`then`, `there`, `these`, `they`, `this`, `those`, `to`, `was`, `we`, `were`, `what`, `when`,
`where`, `which`, `while`, `who`, `why`, `will`, `with`, `would`, `you`, `your`. Words that change
a symptom's meaning, such as `out` in "times out" or `up` in "set up", are deliberately not in it.
The rule itself is a pure function over per-candidate scores (`papercuts.MatchDuplicates`), so it
is unit-tested without a database.

**Concurrency.** Two agents hitting the same friction at the same moment could both pass the check
and both create a papercut. To prevent that, the check and the insert run in one transaction that
first takes a single, global `pg_advisory_xact_lock`. The new report is embedded **before** the
transaction starts, so the lock is held only for the database work (milliseconds at this scale).
The order is: redact, validate, embed, then the write transaction (READ COMMITTED), which takes the
shared serve lock (§6.4), then the duplicate-check lock, then scores, then inserts (§4.5, "Lock
order"). While `reindex` or `reembed` holds the serve key, a report returns the maintenance error
before it ever waits on the duplicate-check lock. **Every** report takes the lock, `confirm_new:
true` included, so a checked report always sees every report committed before it: at READ
COMMITTED each statement after the lock wait sees the rows committed during it.

If there are any matches, nothing is created. The tool returns `status: "possible_duplicates"`
with up to 5 candidates: active-pool candidates first, then regression candidates, and within a
pool by vector similarity descending (candidates without a vector score last), then trigram
similarity descending, then `id DESC`. Each candidate is a summary plus
`match_kind: "duplicate" | "regression"`, and includes its `current_workaround`, so the agent can
apply a known workaround immediately. The service returns the full workaround; on the wire,
candidates use the summary form (300 characters with `workaround_truncated`), so a blocked report
stays cheap in the agent's context. The response tells the agent what to do next:

- **duplicate:** record an occurrence on the matching papercut, and add a `workaround` or `note`
  addendum if you learned something new
- **regression:** call `papercuts_record_occurrence` with `reopen: true` and what you saw. This
  reactivates the papercut, records the occurrence (count and last seen), and appends a
  `state_change` addendum that keeps the failed fix's details, all in one transaction.
- **no real match:** call again with `confirm_new: true`

Papercuts closed as `wont_fix`, `invalid`, `obsolete`, or `duplicate` are deliberately not
checked: a new report that matches one is created. Agents see closed papercuts by searching with
`state=inactive` or `state=any`.

Every `confirm_new: true` report that is created writes one info-level line, so the thresholds can
be tuned from real use: the new papercut's id, how many candidates matched, the top matching
candidate's id, `match_kind`, its vector, trigram, and full-text scores, and how many of the new
title's non-stop lexemes it shares, or `matched: false` when no candidate matched. The line
never holds report text. A report without `confirm_new` writes no such line. The thresholds are
starting points: the title rules are checked by the fixture corpus test, and the vector threshold
by the opt-in calibration test against a real model (§11).

---

## 8. MCP surface

### 8.1 Transport

- `POST /mcp`, served by the SDK's `StreamableHTTPHandler` with `Stateless: true`. `GET` and
  `DELETE /mcp` return 405, from the mux itself, so the endpoint stays POST-only whatever the SDK
  version answers. No response sets `Mcp-Session-Id`. A JSON-RPC batch gets a 400 before it
  reaches the SDK: protocol 2025-06-18 removed batching, and the request log describes one message
  per request. An MCP handler's context is cancelled when its HTTP request ends early (the client
  disconnects, or the shutdown drain times out).
- **Origin validation.** Requests to `/mcp` with an `Origin` header not in
  `PAPERCUTS_ALLOWED_ORIGINS` (default: `http://localhost:*`, `http://127.0.0.1:*`) get a 403 and
  never reach the MCP handler. This defends against DNS rebinding, which the MCP spec requires for
  local servers. Requests without an `Origin` header (CLI clients) are allowed; that is safe only
  because `/mcp` is POST-only. Matching is exact on scheme and host (case-insensitive). An entry
  without a port matches the origin without one and the origin with the scheme's default port (443
  for `https`, 80 for `http`), because browsers omit a default port. `*` is accepted only as the
  whole port, and then matches any port or none; no other wildcard form exists. `Origin: null` is
  refused.
- **Authorization (optional, off by default).** With `PAPERCUTS_AUTH_ENABLED=true` the server is an
  OAuth 2.1 resource server, as the MCP authorization specification (2025-11-25) requires of an HTTP
  server (`internal/auth`):
  - **Middleware order** on `POST /mcp`: request log, origin check, bearer check, batch refusal,
    then the SDK. A refused request is still logged, and a foreign origin gets its 403 before its
    token is examined. The bearer check is the SDK's `auth.RequireBearerToken` with a thin wrapper
    that records the request log's error class for every refusal and turns an unreachable JWKS
    into 503 (the SDK answers 500 for any verifier error other than an invalid token, and never
    calls the request log).
  - **Responses.** No token: 401 with `WWW-Authenticate: Bearer resource_metadata="<url>"`. An
    invalid token: the same, plus `error="invalid_token"`. A missing scope: 403 with
    `error="insufficient_scope"` and `scope="<configured scopes>"` (a `scope` parameter rides on
    the 401s too when scopes are configured). The JWKS cannot be fetched: 503, so the client does
    not discard a token that may be valid. Bodies are fixed strings: never the token, a claim value,
    or a JWKS fetch error.
  - **Token rules.** A compact JWS signed with RS256/384/512, PS256/384/512, ES256/384/512, or
    EdDSA by a key in the issuer's JWKS (`none` and HMAC are refused at parse); `iss` equal to the
    issuer; `aud` present and containing the audience, compared as `oauthex.MatchesResource`
    compares (one trailing `/` is insignificant); `exp` present and in the future and `nbf`, when
    present, passed, each with 60 s of leeway (the SDK middleware checks `exp` again, with
    `ClockSkew` 60 s); a non-empty `sub`; no `nonce`, `at_hash`, or `c_hash`, and a `typ` header
    that passes the token profile's rule, so OIDC ID tokens are refused (the **ID-token
    heuristic**); and every configured scope in `scope` (space-separated) or `scp` (an array, or a
    space-separated string as Entra sends it).
  - **Token profiles.** `PAPERCUTS_AUTH_TOKEN_PROFILE` picks the `typ` rule; every other rule above
    holds in both profiles, the ID-token heuristic's claim checks included. `lenient` (the default)
    accepts a missing `typ`, `at+jwt`, or `JWT`, so issuers that send `typ: JWT` (Entra, and
    Keycloak unless a client opts in) work. `rfc9068` requires `typ` present and `at+jwt`, as
    RFC 9068 § 4 asks of a resource server; both compare case-insensitively with an optional
    `application/` prefix, and a refusal's reason (`typ is not at+jwt`) quotes no header value.
    The `typ` rule runs before any key lookup, so a mistyped token never fetches the JWKS.
    `rfc9068` keeps the ID-token claim checks: they cost nothing, a conforming `at+jwt` token never
    carries `nonce`, `at_hash`, or `c_hash`, and they guard against an issuer that stamps `at+jwt`
    on every token it signs. It does not require `client_id`, `jti`, or `iat`: RFC 9068 § 2.2
    requires them of the issuer, but § 4 does not ask the resource server to refuse a token that
    lacks them, and nothing in this server reads them. A later requirement would ship as a new
    profile value, so `rfc9068` never changes meaning. The startup line `bearer token
    authentication enabled` carries `token_profile`, so an operator who chose `rfc9068` for an
    issuer that does not type its tokens sees why every token is refused.
  - **JWKS cache.** The keys are fetched on the first verification, not at startup. A token whose
    `kid` is not cached refreshes the JWKS at most once per minute; an unknown `kid` within that
    minute is an invalid token, with no fetch, unless the last fetch failed, when the request gets
    503. A token without a `kid` is tried against every cached key.
  - **Protected resource metadata** (RFC 9728): `GET /.well-known/oauth-protected-resource<resource
    path>` (for `https://h.example/papercuts/mcp`, `/.well-known/oauth-protected-resource/papercuts/mcp`)
    serves `resource` (exactly `PAPERCUTS_AUTH_RESOURCE`), `authorization_servers: [<issuer>]`,
    `scopes_supported` when scopes are configured, `bearer_methods_supported: ["header"]`, and
    `resource_name: "papercuts-mcp"`, without a token. The go-sdk client requires the document's
    `resource` to equal, byte for byte, the resource its URL was built from, and builds the root
    `/.well-known/oauth-protected-resource` from the bare origin, so only the path-inserted URL is
    served; the root and every other path under the prefix are 404. It is mounted only with auth
    enabled. `/healthz` and `/readyz` never need a token.
- `GET /healthz` (process alive) and `GET /readyz` (DB ping succeeds and migrations are current).
  Migrations are **current** when no embedded migration is pending and the database is not ahead
  of the binary (it has no applied version the binary does not embed). The migration runner's
  `Current` check answers this without applying anything or taking the migration lock. A 503 from
  `/readyz` has a body naming the cause (the failed ping, or the pending or unknown migration
  versions) without quoting the database error.
- Structured request logging with `log/slog`: one info line per MCP request with `method`,
  `status`, `duration`, `tool` for `tools/call` (`prompt` for `prompts/get`), and `error` when the
  request failed. Tool and prompt arguments are **not** logged, and the request body is never
  re-read: the SDK's request-summary hook and a receiving middleware supply the fields. `error` is
  a class, never a message (for example `invalid_arguments`, `invalid_params`, `parse_error`,
  `tool_error`, `forbidden_origin`, `batch_not_supported`, and with auth `unauthorized` (no
  token), `invalid_token`, `insufficient_scope`, and `auth_unavailable` (the 503)), because SDK
  schema-validation and JSON-decode messages can quote the offending value and this logging runs
  before the service redacts anything. `method`, `tool`, and `prompt` are client-chosen even when
  unknown, so each is cut to 64 bytes. With auth, a request whose token was verified also logs
  `subject`, the token's `sub` cut to 256 bytes; a refused request logs its class and no subject.
  The token itself is never logged.
  `/healthz` and `/readyz` requests log at debug only, because the Docker `HEALTHCHECK` polls
  `/healthz` continuously.

### 8.2 Server instructions (returned in the handshake)

Clients on protocol 2026-07-28 or later (the go-sdk client from v1.9.0) receive the instructions
through `server/discover`; legacy clients receive them through `initialize`.

> Known gotchas, workarounds, known issues, and flaky tools for this workflow ("papercuts").
> Before non-trivial work, call `papercuts_search` with your context (e.g. `repo_name`) to learn
> known workarounds. When you hit friction that cost you time, or find a bug outside your task,
> search first, then either `papercuts_record_occurrence` or `papercuts_report` (with type `bug`
> for a bug), and continue your task. Never include secrets, and never report security
> vulnerabilities: reports are permanent, and redaction does not catch such details. For detailed
> guidance use the `papercuts-*` skills or prompts.

Constraints: the text has a budget of **2,000 characters**, well under the 4,096 at which Claude
Code truncates server instructions (a unit test enforces the budget; see work item 4.1 in §12). It
also leads with the words agents and tool search are likely to match on ("gotcha", "workaround",
"known issue", "flaky"), because tool search loads only tool names and server instructions up front.
Keep the tool count at six `papercuts_`-prefixed tools with typed schemas rather than one tool with
an `action` parameter.

### 8.3 Tools

All tools have typed inputs and outputs, with JSON Schemas generated from Go structs. They return
`structuredContent` along with a JSON text block. Validation and state-rule failures come back as
tool results with `isError: true` and an actionable message (for example, *"papercut 42 is resolved
(fixed); pass reopen: true to record a regression"*), not as protocol errors. An error a client
must handle differently from a bad input also carries a stable `code` in `structuredContent`; in
v1 the only one is `maintenance` (§6.4), returned by every write tool while `reindex` or `reembed`
holds the serve key, with nothing written. Every other `isError` result has no `structuredContent`.
Because the MCP spec holds `structuredContent` to the output schema, `isError` results included,
the output schema of each write tool declares an optional string `code` property and no `required`
properties, so `{"code": "maintenance"}` is a valid instance; the cost is that a client cannot rely
on `required` to know which fields a success carries. Range, length, and context rules stay out of
the input schemas, so their `isError` messages, written by the service, name the field, the rule,
and the limit. An argument that breaks the input schema itself (a wrong type, a value outside an
`enum` such as `kind: "occurrence"`, an unknown property, or a `null` for a `papercuts_update`
field) is rejected by the SDK before the handler runs, as an `isError` result carrying the SDK's
own message, which names the property.

| Tool | Input | Output |
|------|-------|--------|
| `papercuts_search` | `query?` (at most 1000 characters after redaction and trimming), `state?` (`active` default \| `inactive` \| `any`), `type?` (`friction` \| `bug`; default both), `resolution?`, `context_filter?`, `context_prefer?`, `severity_min?`, `seen_since?`, `resolved_since?`, `sort?` (browse mode only), `limit?` (default 10, max 50), `cursor?` (browse mode only); combinations as in §7.3 | `results[]` of summaries, `next_cursor?`, `degraded?` |
| `papercuts_get` | `ids[]` (1–20), `addendum_limit?` (per papercut, newest first by `id`, §4.2; default 20, max 200 with one id and 50 with several; a larger value is an `isError`), `addendum_kinds?` (any of `note`, `workaround`, `occurrence`, `state_change`, `root_cause`; default all), `addendum_before?` (an addendum id of the requested papercut, else an `isError`; only with one id; returns addendums with `id < addendum_before`) | full papercuts: report, metadata (with `duplicate_root?`), projection values (`current_workaround` and `current_root_cause`, each in full, or `null`), `addendums[]` (including `state_change` entries), and per papercut `addendum_counts` (total per kind, ignoring `addendum_kinds`) and `addendums_truncated` (more addendums matching `addendum_kinds` exist; page with `addendum_before` set to the oldest one returned), `recorded_versions` (`{<key>: {"version", "seen_at"}}`, each key's recorded version, §4.3, with the `created_at` of the context it came from) and `recorded_commits` (`{<repo_name>: {"commit", "seen_at"}}`, each repo's recorded commit, §4.3), both computed over the report and every `occurrence` whatever `addendum_limit`, `addendum_kinds`, or `addendum_before` select, read in the same snapshot as the rest of the result, and `{}` (never `null`) when there are none; `not_found?` lists requested ids that do not exist, and only a call in which none exist is an `isError` naming them |
| `papercuts_report` | `title`, `description`, `type?` (`friction` default \| `bug`), `workaround?`, `severity?`, `context?`, `confirm_new?` | `status: "created" \| "possible_duplicates"`, `papercut?` (the new papercut's summary, when created), `candidates?` (summaries, each with `match_kind`), `next_steps?` (with `possible_duplicates`: one instruction each for `duplicate`, `regression`, and `no_match`, §7.4), `redacted?` |
| `papercuts_record_occurrence` | `id`, `body?`, `context?`, `reopen?` (required to record on an inactive papercut) | `papercut` (the updated summary), `redacted?` |
| `papercuts_add_addendum` | `id`, `kind: "note" \| "workaround" \| "root_cause"`, `body` (1–8000 characters; 1–300 for `root_cause`), `context?` | `addendum` (`id`, `kind`, `body`, `context`, `created_at`), `papercut` (the updated summary), `redacted?` |
| `papercuts_update` | `id`, `type?`, `severity?`, `active?`, `resolution?`, `resolution_note?`, `duplicate_of?` (required when, and only when, `resolution=duplicate`), `context_patch?` (JSON merge patch for metadata context, e.g. `github.pr_url`, `fix.kind`); semantics in §4.5. The input schema is written by hand and declares each optional field's non-null type, because a schema generated from Go pointer fields admits `null` and decodes it as omitted; the handler decodes into presence-tracking fields, so a nested `null` inside `context_patch` reaches the service as a key delete | `metadata` (the updated metadata, with `duplicate_root?` as in `papercuts_get`), `papercut` (the updated summary), `redacted?` |

**Annotations.** Every tool sets `openWorldHint: false` (it only touches its own database).
`papercuts_search` and `papercuts_get` set `readOnlyHint: true` and `idempotentHint: true`.
`papercuts_report`, `papercuts_record_occurrence`, and `papercuts_add_addendum` set
`readOnlyHint: false`, `destructiveHint: false`, and `idempotentHint: false` (a repeat appends
again). Report and addendum writes only append. `papercuts_record_occurrence` with `reopen: true`
also changes state, but only by reactivating, and everything it clears is kept in the
`state_change` addendum it appends (§4.2), so nothing is lost. `papercuts_update` sets
`readOnlyHint: false` and `destructiveHint: true`, because it overwrites type, severity, metadata
context, and intermediate note edits with no history and can close papercuts, hiding them from
default searches; clients should confirm it rather than auto-approve it. It also sets
`idempotentHint: true`, because a repeated call is a no-op (§4.5). An E2E test asserts all of
these.

A **summary** (returned by search and writes) is
`{id, title, type, severity, active, resolution?, resolved_at?, duplicate_of?, current_workaround, workaround_truncated, root_cause?, occurrence_count, last_seen_at, created_at, repo_name?, fix_pr_url?, score?, match?}`.
`current_workaround` is cut to 300 characters, and `workaround_truncated` says when it was.
`root_cause` is the current root cause (§4.2), present when the papercut has one; it is at most 300
characters, so it is never cut.
`score` is the fused score, present only on query-mode search results.
`repo_name` comes from the report's context; the full contexts are only in `papercuts_get`.
`fix_pr_url` is the metadata context's `github.pr_url`, present only while the papercut is active
and only when the value is a string matching
`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+$`: a fix in flight (§4.5).
Metadata context is writable by any caller and the field reaches every search result, so nothing
but a GitHub pull request URL is lifted out.
`papercuts_search`'s `degraded` is `["vector"]` when the query embed failed or timed out, and on
every search, in both modes, when `EMBEDDING_ENABLED=false` (§6.3); it is absent otherwise.
Summaries stay small so search results are cheap in the agent's context window. Write tools also
return `redacted?` (§4.4).

### 8.4 Skills

The markdown lives in `internal/skills/<name>/SKILL.md` (`go:embed`). Each file has `name` and
`description` frontmatter, and holds **no template actions**, so the embedded bytes are the bytes
every client receives. The context-keys reference is embedded beside them, in
`internal/skills/reference/context-keys.md`. In v1 each skill is served two ways, both from the
one `internal/skills` accessor, so the two never drift:

- **Static resource.** Each skill is a plain resource at `skill://<name>/SKILL.md`
  (`mimeType: text/markdown`, `name` and `description` copied from the frontmatter), readable
  through `resources/read`. The URI and resource metadata follow the Skills extension's resource
  mapping (SEP-2640), so adding the extension later changes neither. The text is the embedded
  file, frontmatter included, and is never templated: the extension's manifests carry a digest of
  these exact bytes. There are no resource templates and no subscriptions.
- **MCP prompts.** A prompt is the skill's **argument preamble** followed by the `SKILL.md` body
  without its frontmatter. The argument preamble is a short per-skill block, rendered with
  `text/template` from the prompt's arguments, that turns them into ready-to-use tool arguments
  (for example, a pre-filled `context_filter` and `context_prefer` for `papercuts-check`) and ends
  with a horizontal rule. Argument values reach it only as JSON strings, so template syntax or
  markdown in a value is inserted as literal text and never evaluated. An argument that is empty
  or only whitespace counts as absent, and one the prompt does not declare is ignored; with no
  argument present the preamble is empty and the prompt is the body alone. Claude Code offers
  each prompt as the slash command `/mcp__<server>__<prompt>`, for example
  `/mcp__papercuts__papercuts-check`.

v1 does **not** declare the Skills extension or serve `skills/list` and `skills/get` (Outcome C
below), and shipped that way (#25): the handshake advertises the `tools`, `prompts`, and
`resources` capabilities and no extension, and a test pins that `skills/list` is refused. The
finding behind that follows.

#### Skills extension finding (work item 5.0)

Checked on 2026-12-04 (#24) with a throwaway probe server on stateless streamable HTTP that served
one skill, `probe-skill`, as a `skill://` resource, a prompt, and (in one mode) the extension.

**SDK.** The examined version is go-sdk **v1.9.0** (tag commit `a6e937f`), the version `go.mod`
pins. It does **not** support `skills/list` or `skills/get` natively: its `mcp` package has a
generic `ServerCapabilities.Extensions` map with `AddExtension`
([`mcp/protocol.go`](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.0/mcp/protocol.go))
and no skills API. Native support, the package `extensions/skills`
([go-sdk#1238](https://github.com/modelcontextprotocol/go-sdk/pull/1238)), merged to `main` as
`48c1dd0` on 2026-11-27. That is after `a6e937f`, the commit v1.9.0 tags (the same commit as
v1.9.0-pre.1, 2026-11-17), even though the v1.9.0 release was published on 2026-11-30. So it is in
no release yet.

v1.9.0 does let a server add the extension by hand (Outcome B): `mcp.AddReceivingCustomMethod`
registers handlers for `skills/list` and `skills/get`
([`mcp/server.go`](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.0/mcp/server.go)),
and `ServerCapabilities.AddExtension`, passed in `ServerOptions.Capabilities`, advertises the
capability. Setting `ServerOptions.Capabilities` drops the SDK's default `logging` capability.
The probe did this with `StreamableHTTPHandler` in stateless mode:

| Protocol revision | Handshake | Extension advertised | `skills/list`, `skills/get` |
|---|---|---|---|
| 2026-07-28 | `server/discover` | yes, `{"io.modelcontextprotocol/skills": {}}` | answered |
| 2025-11-25 | `initialize` | yes, `{"io.modelcontextprotocol/skills": {}}` | answered |

The extension holds in stateless mode: neither method needs a session. Without the extension, the
handshake advertises only `prompts` and `resources`, and v1.9.0 refuses `skills/list` before any
handler runs: on 2026-07-28 with JSON-RPC error `-32601` (method not found) and HTTP 404, and on
2025-11-25 with HTTP 400 and a plain-text body.

**Client.** Verified against **Claude Code 2.1.337**. Its handshake declares only the
`io.modelcontextprotocol/tasks` extension, and with the probe advertising the skills extension it
called `server/discover`, `prompts/list`, `resources/list`, and `subscriptions/listen`, but never
`skills/list` or `skills/get`. It listed no skill from the server either way. It did list
`skill://probe-skill/SKILL.md` as a resource and read it through `resources/read`, and it ran the
prompt as `/mcp__probe__probe-skill`. SEP-2640 itself records Claude Code support as an internal
prototype that is not yet public.

**Outcome: C (fallback)**, on go-sdk v1.9.0 and verified against Claude Code 2.1.337. v1 ships
skills as prompts and plain `skill://` resources only.

- **Not A (native):** v1.9.0 has no skills API. Using `extensions/skills` would mean pinning an
  unreleased go-sdk commit, not a release.
- **Not B (custom methods):** B works on the server side, as shown above, but no client this
  design targets calls the methods. Claude Code 2.1.337 never sends `skills/list`. Custom handlers
  would be code no client exercises, and the SDK's own package will replace them once it ships.
- **What would change it:** for A, a go-sdk release that contains `extensions/skills`, and a bump
  in `go.mod`. B needs no SDK change, because `AddReceivingCustomMethod` and `AddExtension` exist
  in v1.9.0. What blocks it is the client. Revisit when a Claude Code release calls `skills/list`,
  or when a go-sdk release ships `extensions/skills`, and recheck the shapes below against both.

**Wire shapes** (for when the extension is added). From SEP-2640, status Final, at commit
[`2eb3a8e`][sep-2640]. The extension is on the Extensions Track and is not tied to a protocol
revision. The digests below are real: they are the probe's `SKILL.md`, 212 bytes.

- [Capability][sep-2640-capability], in the `server/discover` or `initialize` result. The value
  is a settings object. `{}` means no optional features, and the only setting, `directoryRead`
  (default `false`), commits the server to `resources/directory/read`. Declaring the extension
  commits the server to `skills/list` and `skills/get` and requires the `resources` capability.

  ```json
  {"capabilities": {"extensions": {"io.modelcontextprotocol/skills": {}}, "resources": {}}}
  ```

- [`skills/list`][sep-2640-list] takes an optional `cursor` and returns every skill as an entry.
  `frontmatter` is the `SKILL.md` YAML frontmatter rendered verbatim as JSON. The last segment of
  the skill path in `uri`, the one before `/SKILL.md`, equals `frontmatter.name`. `resources` lists
  every file of the skill, `SKILL.md` included, exactly once (or is the string `"dynamic"`). `nextCursor` pages as in the base list
  methods. On 2026-07-28 the result also carries `ttlMs` and `cacheScope` (SEP-2549), as
  `tools/list` does.

  ```json
  {"jsonrpc": "2.0", "id": 4, "method": "skills/list", "params": {}}
  ```

  ```json
  {"jsonrpc": "2.0", "id": 4, "result": {
    "resultType": "complete",
    "skills": [{
      "uri": "skill://probe-skill/SKILL.md",
      "frontmatter": {"name": "probe-skill", "description": "Probe skill for the papercuts SEP-2640 spike. Use when asked to say the probe phrase."},
      "resources": [{
        "uri": "skill://probe-skill/SKILL.md",
        "digest": "sha256:4bd2e7b8a3397c6956ffccaf0bd02a96118aa111fce13d3366afdac22dfa7be0",
        "size": 212
      }]
    }]
  }}
  ```

- [`skills/get`][sep-2640-get] is keyed by `uri`, the URI of the skill's `SKILL.md` (not its
  name). It returns one entry of the same shape, with no cursor. A URI that is not a skill the
  server serves gets error `-32602`.

  ```json
  {"jsonrpc": "2.0", "id": 5, "method": "skills/get", "params": {"uri": "skill://probe-skill/SKILL.md"}}
  ```

  ```json
  {"jsonrpc": "2.0", "id": 5, "result": {
    "resultType": "complete",
    "skill": {
      "uri": "skill://probe-skill/SKILL.md",
      "frontmatter": {"name": "probe-skill", "description": "Probe skill for the papercuts SEP-2640 spike. Use when asked to say the probe phrase."},
      "resources": [{
        "uri": "skill://probe-skill/SKILL.md",
        "digest": "sha256:4bd2e7b8a3397c6956ffccaf0bd02a96118aa111fce13d3366afdac22dfa7be0",
        "size": 212
      }]
    }
  }}
  ```

  ```json
  {"jsonrpc": "2.0", "id": 6, "error": {"code": -32602, "message": "unknown skill"}}
  ```

- [Digest][sep-2640-digest]: SHA-256 over the file's raw bytes, exactly the bytes `resources/read`
  returns, written as `sha256:` plus 64 lowercase hex characters. `size` is the byte length of the
  same bytes. A host that reads different bytes treats the skill as failing verification, which is
  why skill resources are never templated.

  ```json
  {"uri": "skill://probe-skill/SKILL.md", "digest": "sha256:4bd2e7b8a3397c6956ffccaf0bd02a96118aa111fce13d3366afdac22dfa7be0", "size": 212}
  ```

[sep-2640]: https://github.com/modelcontextprotocol/modelcontextprotocol/blob/2eb3a8e345aaee53461a3c5c5f6900659d3ecb27/seps/2640-skills-extension.md
[sep-2640-capability]: https://github.com/modelcontextprotocol/modelcontextprotocol/blob/2eb3a8e345aaee53461a3c5c5f6900659d3ecb27/seps/2640-skills-extension.md#capability-declaration
[sep-2640-list]: https://github.com/modelcontextprotocol/modelcontextprotocol/blob/2eb3a8e345aaee53461a3c5c5f6900659d3ecb27/seps/2640-skills-extension.md#enumeration-via-skillslist
[sep-2640-get]: https://github.com/modelcontextprotocol/modelcontextprotocol/blob/2eb3a8e345aaee53461a3c5c5f6900659d3ecb27/seps/2640-skills-extension.md#retrieval-via-skillsget
[sep-2640-digest]: https://github.com/modelcontextprotocol/modelcontextprotocol/blob/2eb3a8e345aaee53461a3c5c5f6900659d3ecb27/seps/2640-skills-extension.md#integrity-and-verification

| Skill | Prompt name (args) | Skill resource | Purpose |
|-------|--------------------|----------------|---------|
| Overview | `papercuts-overview` | `skill://papercuts-overview/SKILL.md` | What a papercut is (and isn't), its two types (§4.5), the two modes, the tool map (with `root_cause` among `papercuts_add_addendum`'s kinds), and the rule: no secrets or tokens in any field. |
| Workaround mode | `papercuts-check` (`repo_name?`, `task?`) | `skill://papercuts-check/SKILL.md` | At task start: the two-step check below (a repo browse plus a task query, neither with a `type`, so both types come back), read the top hits with `get`, apply the workarounds, and record an occurrence when a known papercut is hit again. A hit of type `bug` is a known defect: apply its workaround, and don't fix it unless it is the task. Mid-task, the skill covers finding a bug as well as hitting friction. A hit with `fix_pr_url` may be being fixed: check the PR with `gh pr view <url> --json state`, and while it is open apply the workaround and don't start another fix; if it merged or closed, tell the user the papercut needs resolving or its link removing. When recording an occurrence on a **recurring papercut** (active, `occurrence_count` at least 5, and no open PR behind `fix_pr_url`), tell the user its id and count and suggest a fix session, then continue the task. Occurrences carry `versions` and `commit` (with `repo_name`). Before applying a workaround from a `get` hit, the **version check**: compare each `recorded_versions` entry with the version installed now, and run `git log <commit>..HEAD -- <paths>` for the repo's `recorded_commits` entry, the commit and each path as separate arguments and never through a shell string built from papercut text; an unknown revision (a shallow clone, a fork, a rebased branch) means "can't tell", not "no change". If either shows a change that could have removed the friction, try without the workaround first; if the friction is gone, add a `note` saying so, with the agent's `versions` and `commit` in its context, and tell the user, but don't resolve the papercut in workaround mode. When the agent finds what actually causes a papercut and its title names only one symptom of it, it adds a `root_cause` addendum (one line, at most 300 characters) and puts the longer explanation in a `note`. |
| Filing | `papercuts-filing` (`repo_name?`) | `skill://papercuts-filing/SKILL.md` | The filing bar and never-log list (below), search first, how to choose the `type` and what `severity` means for a bug, how to write the title, description, and workaround, which context keys to fill (including `evidence`, `session_id`, `related` for overlapping papercuts, `versions` for every tool, plugin, or client involved, and `commit` always beside `repo_name`), how to handle `possible_duplicates` (duplicate vs. regression, and correcting a candidate's wrong type with `papercuts_update`), linking the issue that already tracks a bug as `github.issue_url`, and "record it and continue the task". A search result whose `root_cause` matches the friction is the same papercut, even under a title about another symptom. |
| Fix planning | `papercuts-fix` (`repo_name?`, `limit?`) | `skill://papercuts-fix/SKILL.md` | Browse by `occurrences` / `severity`, with `type` to plan only bugs or only friction, group related papercuts, propose a plan, set `github.issue_url` in metadata context with `papercuts_update` when work starts, set `github.pr_url` with `papercuts_update` when the fixing PR opens, leaving the papercut active (a fix in flight, §4.5), and delete it with `{"github": {"pr_url": null}}` if the PR closes unmerged. Resolve with `papercuts_update` (`active: false`, `resolution`, `resolution_note`, `fix.kind` in `context_patch`) once the fix merges. Skip planning a papercut that has `fix_pr_url`; check its PR's state instead. Run the version check (see Workaround mode) on every candidate before planning; when it finds drift, try to reproduce the friction without the workaround, and resolve only a papercut whose friction no longer reproduces, as `fixed` (a change removed it) or `obsolete` (the tool is gone), with a note naming the version or commit. A version or commit difference alone is never a reason to resolve. Close noise as `invalid`. Warn that the resolution note becomes permanent at the next state change (§4.4). Check recently fixed papercuts (`state=inactive`, `resolution=fixed`, `sort=resolved`) so they aren't fixed twice. Once the cause of a papercut is known and its title names only one symptom of it, add a `root_cause` addendum (one line, at most 300 characters) and keep the longer explanation in a `note`. |
| Context keys | — | `papercuts://reference/context-keys` (plain resource) | The table of well-known keys from §4.3. |

**Task-start check (check skill).** Neither kind of search alone covers what an agent needs
before it starts work, so the skill runs two and merges them:

1. **Repo browse.** When the repo is known: browse mode with
   `context_filter: {"repo_name": …}`, `sort=occurrences`, `limit=5`. This surfaces the repo's
   most-hit gotchas (for example, "the integration tests need Docker running"), which the task's wording
   wouldn't match. Skipped when there is no repo, since an unfiltered browse is mostly noise.
2. **Task query.** When the agent has a task description: query mode with the task, a few key
   terms from it (tools, commands, paths), and `context_prefer: {"repo_name": …}`, default limit.
   This finds papercuts relevant to the task, including ones first seen in other repos.

The agent merges the two result lists by `id` and calls `papercuts_get` only on hits that look
relevant to the task. With neither a repo nor a task, it skips the check. The check is meant to
cost two small calls; the skill tells the agent not to page through further results at task start.

MCP prompt arguments are always strings, and every one is optional. `limit` is parsed as an
integer (default 10, 1 to 50), and an invalid value returns a JSON-RPC invalid-params error that
names `limit` and its range. Skill and prompt names use hyphens (`papercuts-filing`) and
tool names use underscores (`papercuts_report`), and no skill shares a tool's name.

**Filing bar (filing skill).** Reports and addendums can't be edited or deleted, so this filter is
the main defense against noise. Report only when **both** are true:

1. Anyone working in the same setup (for example, on a fresh checkout) would hit it, not just you
   in this session.
2. A change to the repo, a tool, docs, or a skill could remove it.

Never report:
- your own mistakes (typos, wrong flags you chose, your own lint or test failures)
- flaky failures that passed on retry, unless they happen repeatedly
- sandbox or permission prompts and denials
- anything containing secrets, tokens, or credentials
- the bug that is your task
- a bug that your own unmerged change introduced
- a security vulnerability, which goes through the project's private channel: reports are permanent,
  and redaction (§4.4) does not catch such details. This covers addendums and occurrence bodies too

The bar is the same for both types (§4.5): a bug must meet both conditions too.

After reporting or recording an occurrence, continue the original task. Don't stop to fix the
papercut unless the session's intent is fixing.

---

## 9. Configuration

All configuration comes from environment variables. The server validates them at startup and exits
non-zero with a clear message if any are invalid.

| Variable | Default | Notes |
|----------|---------|-------|
| `PAPERCUTS_HTTP_ADDR` | `127.0.0.1:8080` | Loopback by default, because auth is off by default, and with auth the server still speaks plain HTTP. The Docker image sets `0.0.0.0:8080`. `serve` logs a warning when bound to a non-loopback address, unless `PAPERCUTS_PUBLISH_HOST` is a loopback address. |
| `PAPERCUTS_PUBLISH_HOST` | unset | The host address the container's port is published on. docker-compose uses this one value for both its port mapping and the container's environment (§10), so in the default stack the two can't disagree. Compose appends `ports` from override files instead of replacing them, so an override that adds a mapping publishes an address the warning doesn't know about; the README says to change `PAPERCUTS_PUBLISH_HOST` instead. When it is a loopback address, the non-loopback warning becomes an info line saying the server relies on loopback publishing; when it is anything else, or unset (a bare `docker run`), the warning stays. |
| `PAPERCUTS_DATABASE_URL` | — (required) | libpq / pgx URL. pgx also honors the libpq variables (`PGPASSWORD`, …), so the password can be kept out of the URL. |
| `PAPERCUTS_AUTO_MIGRATE` | `true` | |
| `PAPERCUTS_ALLOWED_ORIGINS` | `http://localhost:*,http://127.0.0.1:*` | |
| `PAPERCUTS_LOG_LEVEL` / `PAPERCUTS_LOG_FORMAT` | `info` / `json` | |
| `EMBEDDING_ENABLED` | `true` | |
| `EMBEDDING_BASE_URL` | `http://ollama:11434/v1` | |
| `EMBEDDING_MODEL` | `nomic-embed-text` | |
| `EMBEDDING_DIMENSIONS` | `768` | 1–2000 (§6.4). |
| `EMBEDDING_REQUEST_DIMENSIONS` | `false` | Send `dimensions` in embedding requests (§6.1). |
| `EMBEDDING_API_KEY` | empty | With a hosted embedder, papercut text and search queries are sent to that provider (§6.1). |
| `EMBEDDING_DOCUMENT_PREFIX` / `EMBEDDING_QUERY_PREFIX` | `search_document: ` / `search_query: ` | Set these to empty for OpenAI models. |
| `EMBEDDING_TIMEOUT` | `5s` | |
| `EMBEDDING_BACKFILL_INTERVAL` | `30s` | |
| `SEARCH_TRIGRAM_THRESHOLD` | `0.3` | `pg_trgm.word_similarity_threshold` for the search trigram list (§7.1). |
| `DEDUP_VECTOR_THRESHOLD` / `DEDUP_TRIGRAM_THRESHOLD` | `0.85` / `0.6` | Thresholds for an outright match. The two-of-three floors are fixed (§7.4). |
| `DEDUP_REGRESSION_WINDOW_DAYS` | `90` | Integer number of days. How far back fixed papercuts are checked for regressions (§7.4). |
| `PAPERCUTS_REDACT` | `true` | Secret redaction on write (§4.4). |
| `PAPERCUTS_AUTH_ENABLED` | `false` | Makes `/mcp` require a bearer token (§8.1). |
| `PAPERCUTS_AUTH_ISSUER` | unset | Required when enabled. The authorization server's issuer identifier, its tokens' `iss`. |
| `PAPERCUTS_AUTH_RESOURCE` | unset | Required when enabled. This server's canonical MCP endpoint URL, the `resource` in the protected resource metadata; the exact URL clients configure, with no trailing `/`. |
| `PAPERCUTS_AUTH_AUDIENCE` | the resource | The value a token's `aud` must contain. For issuers that cannot put a URL in `aud`, such as Entra's `api://` identifiers. Never a client ID: an OIDC ID token from the same issuer carries that as its `aud`. |
| `PAPERCUTS_AUTH_SCOPES` | empty | Scope names every request's token must carry. |
| `PAPERCUTS_AUTH_TOKEN_PROFILE` | `lenient` | The token rules (§8.1): `lenient`, or `rfc9068`, which requires `typ: at+jwt`. |

**Validation rules** (enforced by `internal/config`; every violation is reported, not only the first):

- **Unset versus empty.** Only an unset variable takes its default. A variable set to the empty
  string is validated as that value: `EMBEDDING_DOCUMENT_PREFIX=` and `EMBEDDING_QUERY_PREFIX=` mean
  no prefix, `PAPERCUTS_ALLOWED_ORIGINS=` allows no browser origin, and an empty value for any other
  variable with a rule below is an error.
- `PAPERCUTS_HTTP_ADDR` is `host:port` with a port from 1 to 65535; the host may be empty (`:8080`).
- `PAPERCUTS_PUBLISH_HOST`, when set, is an IP literal. `localhost` is rejected because compose
  rejects it in a port mapping.
- `PAPERCUTS_DATABASE_URL` is a `postgres://` or `postgresql://` URL or a libpq keyword/value
  string. Errors never quote it, and logs show it with the password replaced. A URL must not
  contain a `#`, a control character, or an `@` after the host, even where pgx would accept one
  (`?application_name=me@host`): an unencoded `/`, `?`, or `#` in a password produces the same
  shape, so it is rejected rather than logged. Percent-encode such characters (`%40` for `@`).
- Booleans (`PAPERCUTS_AUTO_MIGRATE`, `PAPERCUTS_REDACT`, `EMBEDDING_ENABLED`,
  `EMBEDDING_REQUEST_DIMENSIONS`) accept exactly `true` or `false`.
- `PAPERCUTS_LOG_LEVEL` is `debug`, `info`, `warn`, or `error`; `PAPERCUTS_LOG_FORMAT` is `json` or
  `text`. Logs go to stderr.
- Each comma-separated `PAPERCUTS_ALLOWED_ORIGINS` entry is `scheme://host` with an optional
  `:port` or `:*`, so a default-port origin such as `https://tools.example` is valid. No path.
- `EMBEDDING_BASE_URL` is an `http` or `https` URL with a host and no `@` after the host (the same
  rule as the database URL). Errors and logs show it with the userinfo and query values replaced.
  `EMBEDDING_MODEL` is non-empty;
  `EMBEDDING_DIMENSIONS` is an integer from 1 to 2000.
- `EMBEDDING_TIMEOUT` and `EMBEDDING_BACKFILL_INTERVAL` are positive Go durations (`5s`, `1m`).
- `SEARCH_TRIGRAM_THRESHOLD`, `DEDUP_VECTOR_THRESHOLD`, and `DEDUP_TRIGRAM_THRESHOLD` are numbers in
  (0, 1]. `DEDUP_REGRESSION_WINDOW_DAYS` is an integer of at least 1.
- `EMBEDDING_API_KEY` and the two prefixes accept any string. The API key is never printed.
- `PAPERCUTS_AUTH_ENABLED` is a boolean. Only `serve` reads the auth variables (`Scope.Auth`), and
  with auth disabled it reads only `PAPERCUTS_AUTH_ENABLED`, so a malformed issuer is not an
  error then. `PAPERCUTS_AUTH_ISSUER` and `PAPERCUTS_AUTH_RESOURCE` are an `https` URL, or `http`
  with a loopback host (a loopback IP literal or `localhost`), with a host and no userinfo, query,
  or fragment; the resource's path is not empty or `/`. `PAPERCUTS_AUTH_AUDIENCE`, when set, is
  any non-empty string. `PAPERCUTS_AUTH_SCOPES` is space- or comma-separated RFC 6749 scope
  tokens; repeats are dropped. `PAPERCUTS_AUTH_TOKEN_PROFILE` is exactly `lenient` or `rfc9068`
  (lowercase); set but empty is an error. `Config.String` and `LogValue` show every auth setting,
  since none is secret.
- **Issuer discovery.** With auth enabled, `serve` fetches the issuer's metadata before anything
  else at startup, with a 10 s budget, in the MCP authorization spec's order: for an issuer with a
  path such as `https://idp.example/realms/x`,
  `https://idp.example/.well-known/oauth-authorization-server/realms/x` (RFC 8414 § 3.1), then
  `https://idp.example/.well-known/openid-configuration/realms/x`, then
  `https://idp.example/realms/x/.well-known/openid-configuration`; without a path,
  `/.well-known/oauth-authorization-server` then `/.well-known/openid-configuration`. A URL that
  does not answer 200 with a JSON document moves on to the next. The document's `issuer` must
  equal the configured value, and its `jwks_uri` follows the issuer's URL rule. When discovery
  fails, `serve` exits 1 naming the issuer before it listens. The issuer must be reachable at the
  URL that appears in its tokens' `iss`; a split-horizon issuer is not supported.
- **Loopback binds.** A bind counts as loopback only when its host is a loopback IP literal
  (`127.0.0.0/8`, `::1`) or `localhost`. An empty host, `0.0.0.0`, `[::]`, any other address, and
  any other hostname are non-loopback. `serve` logs the warning (or the info line) once at startup.
  With auth enabled the warning stays, with a message naming a TLS-terminating proxy as the
  requirement: a bearer token crosses plain HTTP in cleartext (RFC 6750 § 5.3), and the server
  does not terminate TLS. The loopback-publishing info line still replaces it when
  `PAPERCUTS_PUBLISH_HOST` is loopback.

---

## 10. Packaging

- **Dockerfile:** a multi-stage build. The build stage (`golang:1.27.x`, pinned by digest) uses
  `CGO_ENABLED=0` and `-trimpath -ldflags "-s -w -X main.version=…"`. The runtime stage is
  `gcr.io/distroless/static:nonroot`, pinned by digest. Sets `PAPERCUTS_HTTP_ADDR=0.0.0.0:8080` (but
  not `PAPERCUTS_PUBLISH_HOST`) and exposes 8080. Its `HEALTHCHECK` runs
  `papercuts-mcp healthcheck` in exec form by absolute path, a tiny subcommand that GETs
  `/healthz`, because distroless has no curl or shell. `healthcheck` reads only
  `PAPERCUTS_HTTP_ADDR`; for an empty or unspecified host (`:8080`, `0.0.0.0`, `[::]`) it dials
  `127.0.0.1`, otherwise the configured host. It gives up after 3 s, prints nothing on success and
  one line on failure, and exits 1 on any failure (Docker reserves 2). The `HEALTHCHECK` probes
  every second during a 30 s start period, so a healthy server is marked within seconds. The build
  context is the repository root, and `.dockerignore` admits only
  `go.mod`, `go.sum`, `cmd/`, and `internal/`.
- **docker-compose.yml:** sets the top-level `name: papercuts`, so a bare `docker compose up`
  uses the project `papercuts`. No service sets `container_name`, and `papercuts` sets no `image:`,
  so every network, volume, container, and image name derives from the project, and the
  per-checkout instances of `task deploy` (project `papercuts-<instance name>`, see `AGENTS.md`)
  run beside it without colliding. Compose reads `deploy/.env`, next to the compose file (a root
  `.env` is not read); it is created once from the committed `deploy/.env.example` with
  `cp deploy/.env.example deploy/.env`, and is ignored by git. Every command runs from the
  repository root as `docker compose -f deploy/docker-compose.yml …`. The services are `postgres`,
  `ollama`, `ollama-pull`, and `papercuts`:
  - `postgres`: `pgvector/pgvector:<pgvector 0.8.x>-pg17`, pinned (iterative scans need 0.8; §7.1).
    Named volume, `pg_isready -h 127.0.0.1` healthcheck (over TCP: on an empty volume the entrypoint
    first runs a temporary socket-only server, which a socket probe would report as ready).
    `POSTGRES_USER` and `POSTGRES_DB` default to `papercuts`; all three come from `deploy/.env`,
    whose example holds a documented local-only default password. `POSTGRES_PASSWORD` has no
    default in the compose file: compose fails naming it when it is unset, and the deploy targets
    pass a fixed local-only value.
    **No host port is published.** The postgres image applies `POSTGRES_PASSWORD` only when it initializes an empty
    volume, so the README says to set it in `.env` before the first `up`, and gives the steps to
    change it later (`ALTER USER … PASSWORD …` inside the container, then update `.env`; or remove
    the volume, losing the data).
  - `ollama`: `ollama/ollama`, pinned to a version, named volume for models, healthcheck running
    `ollama list` (the image has no curl or wget). In the `embeddings` profile. No host port is
    published.
  - `ollama-pull`: one-shot `ollama pull nomic-embed-text:<pinned tag>`, with
    `OLLAMA_HOST=http://ollama:11434` and `depends_on: ollama (healthy)`. In the `embeddings`
    profile. The tag appears only here and in the `papercuts` service's default `EMBEDDING_MODEL`.
  - `papercuts`: `PAPERCUTS_DATABASE_URL` built from the `.env` user and database, without the
    password, which is passed separately as `PGPASSWORD`, so a password containing `@`, `/`, `:`,
    or `#` needs no URL encoding. Depends on postgres (healthy) and on ollama-pull (completed,
    `required: false`, so the stack starts without the profile). Port published as
    `"${PAPERCUTS_PUBLISH_HOST:-127.0.0.1}:${PAPERCUTS_HOST_PORT:-8080}:8080"` (loopback by default,
    since auth is off by default; `PAPERCUTS_HOST_PORT=0` lets Docker pick a free port, which the deploy
    targets use), and the same `PAPERCUTS_PUBLISH_HOST` value is passed into the container, so changing
    the published address brings the warning back. The README's override guidance says to change
    `PAPERCUTS_PUBLISH_HOST` rather than add a `ports` entry, which compose would append (§9).
    `EMBEDDING_ENABLED` defaults to `true` and `EMBEDDING_MODEL` to the pulled tag; every other §9
    variable except `PAPERCUTS_HTTP_ADDR`, the six `PAPERCUTS_AUTH_*` variables included, passes
    through from `deploy/.env` or the shell when set there, in the bare-key form, so an unset
    variable stays unset in the container. `stop_grace_period: 20s`, because the server drains for up to 15 s and Docker's default
    grace is 10 s.
  - `deploy/.env.example` sets `COMPOSE_PROFILES=embeddings`, so `up` includes Ollama by default;
    `COMPOSE_PROFILES=` in the shell overrides it. The deploy targets set it themselves: `task deploy`
    and `task deploy:fixed` to `embeddings` unless `EMBEDDINGS=0`, `task test:e2e` to empty. It lists the
    `PAPERCUTS_AUTH_*` variables commented out; the deploy targets unset them, so every instance
    runs with auth off.
- **Pinned versions.** Images are pinned by version or digest, and the model by tag, because a new
  Ollama or model build can change vectors and make stored embeddings incomparable without any
  error. Dependabot (or Renovate) proposes updates for images, Go modules, and Actions; a model
  change is a deliberate `reembed`.
- **Running the image without compose.** The README documents only
  `docker run -p 127.0.0.1:8080:8080 …`, and warns that, with auth off, `-p 8080:8080` publishes
  the unauthenticated server on every host interface, bypassing host firewalls such as ufw; with
  auth on, it says to publish only behind a TLS-terminating proxy.
- **Client setup (documented in the README):**
  `claude mcp add --transport http papercuts http://localhost:8080/mcp`, plus the generic
  `{"type": "http", "url": "http://localhost:8080/mcp"}` JSON config snippet.

---

## 11. Testing strategy

- **Unit:** validation (context rules, lengths), state machine transitions, RRF fusion and context
  boost, cursor encoding, skill templating, config parsing.
- **Store and search integration:** testcontainers-go with the fake embedder and the same pinned
  postgres image as production. The helper is `internal/testdb`: one container per test package,
  a separate database per call, migrated with the production runner. Integration tests and the
  helper carry the `integration` build tag and run with `task test:integration`; `task test` stays
  unit-only and needs no Docker. Without a reachable Docker daemon the helper fails the test
  rather than skipping it. The helper starts the exact image of the `postgres` service in
  `deploy/docker-compose.yml`, read by `internal/deployfiles` (no build tag, so its tests run under
  `task test`), so a Dependabot bump updates both; a missing file or key fails the tests. Covers migrations up and down, the
  immutability triggers, the metadata CHECK constraints, migration 0002 down and up again (with a
  different dimension) leaving every row stale, `reindex` producing the same projection as
  incremental writes and refusing to run while a server holds its lock, context containment
  (including matches through addendums and metadata), each retrieval list, and dedup thresholds
  against a small fixture corpus of known duplicate and distinct pairs
  (`internal/papercuts/testdata/dedup_corpus.json`). The corpus test runs with the embedder
  disabled, so only the title rules (trigram and full-text) decide: the fake embedder's hash
  vectors carry no meaning and cannot calibrate the vector threshold, and reworded duplicates that
  share no title words are the vector threshold's job.
- **Vector threshold calibration (opt-in, outside CI):** `TestDedupVectorCalibration` embeds the
  same corpus with a real `nomic-embed-text` and prints each pair's cosine similarity against
  `DEDUP_VECTOR_THRESHOLD`. It is skipped unless `PAPERCUTS_CALIBRATION_EMBEDDING_URL` names an
  OpenAI-compatible base URL (a local Ollama: `http://localhost:11434/v1`), and its output is
  recorded in the pull request that changes the threshold.
- **MCP end-to-end:** an `httptest` server and the go-sdk client over streamable HTTP. Covers
  listing tools, prompts, and resources, a full workflow (report → duplicate → occurrence →
  workaround → resolve with `papercuts_update` → regression via `record_occurrence` with `reopen`,
  checking the `state_change` addendums), and error results.
- **e2e (deployed instance):** Go tests under `test/e2e/` with the `e2e` build tag drive a deployed
  instance over HTTP, so they cover the image, the compose file, and the configuration as shipped.
  They differ from the in-process MCP tests above, which serve the handler on `httptest`.
  There are three tiers, sharing a harness (`test/e2e/harness`) that connects, calls tools, and
  fails a test with the tool's message on an unexpected `isError`. Its bearer option
  (`Tier.WithBearer`) sends an access token in the `Authorization` header of every request and
  session; only the kind tier sets it. Each test writes under `repo_name`
  values built from a run tag unique to one run of the suite and filters on them, and resolves every
  papercut it created as `invalid` when it ends, so reruns against a kept instance neither see nor
  match earlier runs' papercuts (the duplicate check spans every repo, §7.4, but checks no
  `invalid` papercut). Seed reports pass `confirm_new: true`; tests run sequentially.
  - The **default tier** (`e2e` tag): `task test:e2e` removes any leftover `<instance name>-e2e`
    instance, deploys a fresh one with embeddings off, runs the suite with `PAPERCUTS_E2E_URL` set
    to its URL, prints the server logs if a test fails, and removes the instance
    (`task test:e2e KEEP=1` keeps it). It covers the protocol surface (instructions, tools and
    annotations, prompts, resources, origin validation, `/healthz`) and checks that every search
    reports `degraded: ["vector"]`. `task verify` runs it after `task test:integration`.
  - The **vector tier** (`e2e_vector` tag, `test/e2e/vector/`): `task test:e2e:vector` does the
    same with an `<instance name>-e2e-vector` instance running the `embeddings` profile at its
    shipped settings. Its Ollama reads the pinned model from `papercuts-ollama-models`, a host-wide
    volume filled once and mounted read-only through `test/e2e/compose.vector.yml`. Its `TestMain`
    repeats a query-mode search until the response has no `degraded`, for at most 120 s, because
    `/readyz` checks only the database and the first embed on a CPU can outlast
    `EMBEDDING_TIMEOUT`. It then checks that a paraphrase sharing no word with a seeded papercut
    finds it first with `match: ["vector"]`. A vector test fails when a search still carries
    `degraded`, so the tier never passes against an embeddings-off instance; the one exception is
    `TestEmbedderOutage`, whose searches while `ollama` is stopped expect `degraded: ["vector"]`.
    `TestEmbedderOutage` stops the instance's `ollama` with `docker compose stop`, checks that
    search falls back to its word lists and that reports are created without a vector (§6.3), then
    starts it again, repeats the warm-up, and polls for at most 5.5 minutes (the backfill worker's
    5-minute backoff cap plus one 30 s cycle) until the backfill worker has embedded them, after
    which a paraphrase finds one through the vector list and the vector signal blocks a reworded
    report of the other. A cleanup registered before the stop starts `ollama` again and repeats
    the warm-up, pass or fail. `task test:e2e:vector` runs `go test` with `-timeout 20m`, since
    the tier can outlast Go's default of 10 minutes. `task verify` does not run it.
  - The **kind tier** (`e2e_kind` tag, `test/e2e/kind/`): `task test:e2e:kind`
    (`scripts/e2e-kind.sh`) proves MCP authorization (§8.1) against a real OIDC issuer. It runs a
    kind cluster with Postgres, the server with auth enabled, and Keycloak served over TLS with a
    certificate from a test CA the run generates, from the test-only manifests under
    `test/e2e/kind/manifests/`. The server's `PAPERCUTS_AUTH_ISSUER` is Keycloak's in-cluster
    `https` URL, its `PAPERCUTS_AUTH_AUDIENCE` the Keycloak client `papercuts`, and its
    `PAPERCUTS_AUTH_RESOURCE` exactly the loopback URL the tests dial through a
    `kubectl port-forward`, so the protected resource metadata names the URL a client used. The
    tests get Keycloak tokens with the password grant and cover the unauthenticated 401 and its
    metadata, an access token driving the MCP tools (with its `sub` in the request log, no token
    in any log line, and the startup line naming the `lenient` token profile), and the refusal of
    the ID token, by the ID-token guard, and of a tampered token. The test client turns on
    Keycloak's `access.token.header.type.rfc9068` attribute, so its access tokens are typed
    `at+jwt`, and the tier checks that header before using one; the server stays on the default
    `lenient` profile, which accepts `at+jwt`, so the ID token of the same grant is still refused by
    the ID-token guard's `at_hash` check. The issuer is Keycloak, not Dex: every Dex access token
    is an ID token bound to a random value, `at_hash` included, which the ID-token guard refuses.
    The script's header lists its steps and the cluster name rule, and `test/e2e/kind/doc.go` the
    tests. `task verify` does not run the tier, and CI's `e2e-kind` job ships disabled
    (`if: false`); `AGENTS.md` makes it a local check for every non-trivial change.
  - **Mainline scenarios:** a mainline scenario is one agent workflow the design names as a primary
    use (§1, and the built-in skills of §8.4), driven end to end through MCP calls against the
    deployed instance. Where a skill's prompt renders ready-made tool calls (the fenced `json`
    blocks of its argument preamble), the scenario gets the prompt from the instance and runs those
    exact calls. The default tier runs all four: **workaround mode** (`TestWorkaroundMode`: the
    `papercuts-check` repo browse and task query, the `context_prefer` boost, and `papercuts_get`
    for a workaround the summary cut, with the `recorded_versions` and `recorded_commits` of a
    report and a later occurrence), **filing** (`TestFilingFlow`: search, report, a duplicate
    handled with an occurrence and a workaround, an unrelated report, and a redacted token absent
    from the server logs), **fix mode** (`TestFixMode`: the `papercuts-fix` browses, fix links, the
    fix in flight as `fix_pr_url` in the `papercuts-check` repo browse, and `fixed` and `duplicate`
    resolutions), and **regression** (`TestRegression`: a report of a fixed
    papercut blocked as a regression, then `reopen: true`). Two more cover the shapes real use
    takes next: **concurrent agents** (`TestConcurrentAgents`: five sessions report the same
    friction at once and create one papercut, the other four blocked as its duplicates, then twenty
    concurrent occurrences on it lose no count) and a **cross-repo lifecycle**
    (`TestCrossRepoLifecycle`: a repo B report blocked by repo A's papercut, the occurrence and
    workaround that put it in `papercuts-check`'s repo B browse, a newer workaround from repo A,
    a root cause that a query for its words finds and the summary shows, a `wont_fix` close that takes it out of the pools, a duplicate of it, and the reactivation that
    puts it back). One covers the papercut type (§4.5): **bug tracking** (`TestBugTracking`: a bug
    and a friction papercut reported in one repo, browsed together and by each `type`, and a wrong
    type corrected). Concurrency stays within one test, through the harness's concurrent-call
    helper; the tests themselves run sequentially. The vector tier runs the two that
    depend on meaning rather than words: a task query that finds a workaround by paraphrase
    (`TestWorkaroundModeSemantic`) and a reworded duplicate that only the vector signal blocks
    (`TestFilingFlowReworded`). A report a scenario expects to be created without `confirm_new`
    shares at most one non-stop title word with, and has title trigram similarity under 0.3 to,
    every papercut in either duplicate-check pool at that point.

  Without `PAPERCUTS_E2E_URL` every test in any tier fails rather than skips, naming its task
  target.
- **Container smoke test (CI):** `docker compose up` with `COMPOSE_PROFILES=` (empty, so Ollama
  and the model pull are skipped) and `EMBEDDING_ENABLED=false`, wait for `/readyz`, run one MCP
  `tools/list` (`scripts/ci-smoke.sh`, the `smoke` job). It also checks the resolved compose config:
  pins, the one loopback port, the publish host, and the password kept out of the URL.
- **Image checks (CI):** the `docker` job builds `deploy/Dockerfile` and runs
  `scripts/ci-image.sh`: multi-arch digest pins, size under 30 MB, non-root user and no shell, the
  environment and version stamp, and a container beside pgvector reaching Docker health `healthy`.
- **CI (GitHub Actions):** `gofmt`/`golangci-lint` (with the `integration`,
  `e2e`, `e2e_vector`, and `e2e_kind` tags, so the integration tests and every e2e tier are linted too), `task test`,
  `task test:integration`, `task test:e2e`, which builds the image, and `task test:e2e:vector` (the
  `e2e-vector` job, which first frees the runner's disk for the Ollama image). The `e2e-kind` job,
  which would run `task test:e2e:kind`, is disabled with `if: false`. To keep CI cheap, draft
  pull requests run nothing; the checks run when a PR is ready for review and on pushes to `main`.
  The integration and e2e suites run on pull requests too.

---

## 12. Work breakdown (GitHub issue hierarchy)

Each **epic** is a parent issue and each numbered item is a child issue. Dependencies are listed as
`← needs`. Acceptance criteria (AC) are written so they can be pasted into the issues.

### Epic 0 — Project foundation
Items 0.1, 0.2, and 0.3 landed together as one issue (#11).

- **0.1 Repo layout, Taskfile, lint, CI.** AC: the §3.1 directory skeleton; `task build test lint`;
  a GitHub Actions workflow running lint and unit tests. The Docker build job landed with the
  `HEALTHCHECK` in #26 (6.1).
- **0.2 Config and logging.** ← 0.1. AC: every §9 variable parsed and validated, with typed errors;
  loopback default address and a warning on non-loopback binds (an info line instead only when
  `PAPERCUTS_PUBLISH_HOST` is a loopback address); slog setup; unit tests.
- **0.3 CLI subcommands skeleton.** ← 0.2. AC: `serve`, `migrate`, `reembed`, `reindex`,
  `healthcheck`, `version` wired up (stubs are fine) with exit codes.

### Epic 1 — Storage
Items 1.1, 1.2, and 1.3 landed together as one issue (#12).
Items 1.4 and 1.7 landed together as one issue (#13) as pure packages (`internal/papercuts`,
`internal/redact`). Item 1.7's embedder test moves to item 3.4, and its service wiring to items 1.6
(writes) and 3.3 (search queries).

- **1.1 Migration framework.** ← 0.3. AC: goose with embedded migrations and the Postgres session
  locker; `migrate up|down|status`; auto-migrate on `serve`; a `Current` check that `/readyz`
  (4.1) calls.
- **1.2 Initial schema.** ← 1.1. AC: the §5 migrations (0001 SQL; 0002 Go migration that adds the
  `embedding` column with the dimension passed in at registration, and whose down step drops it;
  §6.4), including the immutability triggers and
  metadata CHECK constraints; down migration; integration tests proving that updates to
  `papercuts` and `addendums` fail and that invalid metadata states are rejected.
- **1.3 Integration test harness.** ← 1.1. AC: testcontainers helper (`internal/testdb`) giving
  each test package a fresh migrated DB; `integration` build tag and `task test:integration`; runs
  in CI.
- **1.4 Domain types and validation.** ← 0.1. AC: §4 types; context validation (keys, depth, size,
  value types); field length rules; table-driven tests.
- **1.5 Store: record, metadata, and projection operations.** ← 1.2, 1.4. AC: create (all three
  rows in one transaction), get (with addendums), append-addendum (updating `papercut_search` in the
  same transaction, with `SELECT … FOR UPDATE` on the projection row so concurrent occurrences
  don't lose updates), metadata update; `reindex` rebuilds the projection from the record under
  the exclusive serve lock, keeping vectors and bumping `embedding_version` only where the
  workaround changed (§4.6); queries
  for all papercuts by `repo_name` use the §5 indexes (checked with `EXPLAIN` in a test). Landed
  (#14) together with work planned for 2.2 and 2.3, because `reindex` needs the serve key and its
  tests need writes that respect it: the advisory-lock keys (serve, duplicate check, backfill) as
  constants in `internal/store`; the write-transaction helper, which begins every write at READ
  COMMITTED and takes the serve key shared as its first statement (§6.4, "Closing the gap"); the
  store's maintenance error, returned without waiting while `reindex` or `reembed` holds the key;
  and `embedding_version` bumped by workaround addendums.
- **1.6 Service layer state rules.** ← 1.5. AC: the §4.2 and §4.5 rules, enforced with actionable
  errors; `papercuts_update` semantics (omitted vs. null, no-op calls, edits to an inactive
  papercut, reactivation removal before the merge); the metadata row locked `FOR UPDATE` by every
  update, occurrence, and addendum, in the §4.5 lock order, with concurrent close/reopen and
  close/workaround tests; `duplicate_of` validation
  (non-duplicate target, root named in the error, both rows locked in id order) and
  `duplicate_root`; `reopen` on `record_occurrence`; a redacted `state_change` addendum on every
  change to `active`, `resolution`, or `duplicate_of`, exempt from the context limits and from
  context filters, with `fix` and `github.pr_url` moved out of metadata context on reactivation;
  `resolved_at` maintained (reset when `resolution` changes); unit tests for the transition table,
  including `duplicate` → `wont_fix` on an inactive papercut, `duplicate_of` passed alone on a
  `fixed` papercut (an `isError`), and a repeated
  `active: true` + `context_patch` call. Landed (#15) as the `Service` in `internal/papercuts`,
  which also took the service `Create` (the three rows in one write transaction, severity
  defaulting to `medium`, and one pre-insert step inside that transaction, after the serve lock,
  for the duplicate check of 3.4 to plug into) and item 1.7's redaction wiring for writes:
  `Create`, `AddAddendum`, `RecordOccurrence`, and `Update` redact first, validate the redacted
  values, and return the `redacted` kinds. The service declares the store interface it needs;
  `internal/store` implements it and imports `internal/papercuts` for its types, never the
  reverse. Excluding `state_change` contexts from context filters is left to the search item (3.1).
- **1.7 Secret redaction.** ← 1.4. AC: the §4.4 value and key-name patterns, applied centrally in
  the service as the first step of every tool call (including search queries); `redacted` kinds
  returned; `PAPERCUTS_REDACT` toggle; table-driven tests with positive and negative samples for
  each pattern and value form. Positives: `AWS_SECRET_ACCESS_KEY=…`, `SECRET_KEY=…`, `PGPASSWORD=…`,
  `GPG_PASSPHRASE=…`, `MYSQL_PWD=…`, `SMTP_PASS=…`, `AWS_SECRET_KEY` as a context key,
  `?access_token=…`, `"password": "…"`, a JSON-quoted `"Authorization": "Bearer …"`,
  `Authorization: token …`, values containing `;`, `,`, `&`, spaces inside quotes, and escaped
  quotes, a number under `password`, `{"Authorization":["Bearer x"]}` and
  `"credentials": {"user": "a", "pass": "b"}` in a description, `{\"password\":\"hunter2\"}` and
  `\"Authorization\":\"Bearer x\"` in free text, `password: correct horse battery` at line start, a
  `.env` value with spaces, a `token: |` block scalar, `--password hunter2`,
  `curl -u admin:hunter2`, `{'password': 'a b'}`, `{'Authorization': 'Bearer x'}`,
  `{"Authorization" => "Bearer x"}`, `'password' => 'a b'`, `> Authorization: ApiKey abc` (curl `-v`
  output), and a mid-line `Authorization: Bot x`. Negatives: `max_tokens`, `token_count`,
  `tokenizer`, `credential_helper`, `PWD=/home/x`, `cache_bypass`, a boolean under `has_api_key`, a
  `null` delete in `context_patch`, `--no-password --verbose` keeping `--verbose`, a YAML
  ` # comment` kept, the URL after `-H "Authorization: Bearer x"` and `-H 'Authorization: Bearer x'`
  kept, the title `OAuth authorization: callback port 8080 already in use`, which loses only
  `callback port`, the titles `authorization: token refresh fails after laptop sleep` and
  `Proxy strips Authorization: Bearer header on redirect`, which lose only `token refresh` and
  `Bearer header`, the same text as a search query, and the title
  `GITHUB_TOKEN: not forwarded into devcontainer`, which loses only `not`; also
  `the secret: rotate it weekly`, which loses only `rotate`. A test that one predicate serves both
  rules; a test that the fake embedder never receives an unredacted secret, including on
  `possible_duplicates` (that test landed with 3.4, #20, as `TestReportDuplicateRedactsFirst`, which
  also checks every query argument); a test with a secret that pushes a field past its length
  limit.

### Epic 2 — Embeddings
Items 2.1 and 2.2 landed together as one issue (#16), after items 1.6 and 4.1: the embed on report
needs the service `Create` and its redaction (1.6), and the worker needs a running `serve` (4.1).
The `embedding_version` bump on workaround addendums was delivered with 1.5 (#14).
- **2.1 Embedder interface, OpenAI-compatible client, fake, and noop.** ← 0.2. AC: §6.1; doc/query
  prefixes; optional `dimensions` request field; timeout handling; HTTP client tests against a stub
  server; dimension mismatch in the response raises an error.
- **2.2 Embedding lifecycle.** ← 1.5, 1.6, 2.1, 4.1. AC: synchronous embed on report with
  fallback to stale; `embedding_version` bumped by workaround addendums (landed with 1.5); a
  single backfill worker (`pg_try_advisory_xact_lock` in a transaction that does nothing else)
  with batching, backoff, version-conditional write-backs, each in its own short transaction that
  takes the shared serve lock first, and graceful stop; tests with fake and failing embedders,
  including a workaround addendum that lands mid-embed, and a slow embedder during which
  occurrence writes don't block.
- **2.3 Dimension and model checks, plus `reembed`.** ← 2.2. AC: startup dimension check (run
  whether or not embeddings are enabled); rows from another model marked stale at startup; the
  serve lock on a dedicated connection, with health checks and re-acquire-or-exit (§6.4), and a
  test that kills that connection and checks `serve` re-acquires the lock; `reembed --dims` in one
  transaction, refused while `serve` holds its lock, and resumable by rerunning the same command
  without discarding finished vectors; plain `reembed` and `--all`; a stop after a pass that
  embeds nothing; an integration test that changes the dimension on a populated table and checks
  that `reembed` finishes with no stale rows. Not in 2.3: the dimension limit in config (0.2), the
  per-write shared transaction lock, the store's maintenance error, and the tool-level
  `code: "maintenance"` test (1.5, which owns the write path), and excluding rows from another
  model in vector search and the duplicate check (3.2, 3.4).

### Epic 3 — Search and dedup
Items 3.1 and 3.2 land as one issue, after items 1.5 and 2.2.

- **3.1 Full-text and trigram retrieval.** ← 1.5. AC: queries with every §8.3 filter (`state`,
  `resolution`, `resolved_since`, …); word-similarity trigram matching, with a short-query test
  and a typo test (`dicker` finds a title containing "Docker"; the threshold is calibrated
  against it);
  context filter matches through addendums and metadata; integration tests.
- **3.2 Vector retrieval.** ← 2.2. AC: cosine ranking with filters; iterative scan settings;
  only rows from the configured model; integration tests with the fake embedder, including a
  selective filter.
- **3.3 Hybrid fusion, context preference, and browse mode.** ← 3.1, 3.2. AC: concurrent lists +
  RRF; `context_prefer` as a boost on relevance results only; `match` reasons; `degraded` flag;
  browse-mode sorts (including `resolved`) and a keyset cursor over (preferred, sort key, id) bound
  to its filters, `context_prefer`, and `sort`; the §7.3 parameter rules; unit tests for fusion;
  pagination tests that page through results with `context_prefer` set and with `sort=resolved`
  without skipping or repeating rows.
- **3.4 Duplicate and regression detection.** ← 3.3. AC: §7.4 rules over both pools (active, and
  recently fixed), scored exactly; the two-of-three rule with its floors and per-pool ranks,
  including when the embedder is down; fixture tests with a one-row active pool and a one-row
  regression pool, where an unrelated report is created; check and insert serialized under an
  advisory lock, with a concurrent-report test; `match_kind` on candidates, each including
  `current_workaround`; configurable thresholds and regression window; `confirm_new` usage logged; a
  fixture corpus test of the thresholds, with results recorded in the PR. Landed (#20) at the
  service layer as `Service.Report`, which supplies `Create`'s pre-insert step; the
  `papercuts_report` tool that exposes it is 4.3. The vector threshold is calibrated by an opt-in
  test against a real model (§11), outside CI.

### Epic 4 — MCP server
Items 4.1 and 4.5 landed together as one issue (#21). Items 4.3 and 4.4 landed together as one
issue (#23), after 4.2, so that its end-to-end workflow test could drive every tool.

- **4.1 HTTP server, transport, and server instructions.** ← 0.3, 1.1. AC: stateless streamable
  HTTP at `/mcp`; origin middleware with tests; `/healthz` and `/readyz` (which reports pending
  migrations through the runner's `Current` check, §8.1); request logging without arguments;
  graceful shutdown; the §8.2 instructions returned on both the `server/discover` and the legacy
  `initialize` paths, with a unit test holding them to the 2,000-character budget.
- **4.2 Read tools: `papercuts_search` and `papercuts_get`.** ← 3.3, 4.1. AC: §8.3 schemas and
  annotations; summaries with `workaround_truncated` and without full contexts; on `get`, the
  `addendum_limit` caps (200 with one id, 50 with several, `isError` above), the `addendum_kinds`
  filter, `addendum_counts` ignoring that filter, and `addendums_truncated` with paging through
  `addendum_before`, including a page boundary between the two addendums a `reopen: true` call
  writes; E2E tests. It owns the paged addendum store read (per-papercut limit, kind filter,
  `addendum_before` bound, per-kind counts) and the one summary encoder in `internal/mcpserver`
  that cuts `current_workaround` and sets `workaround_truncated`, which 4.3 and 4.4 reuse.
- **4.3 Write tools: `papercuts_report`, `papercuts_record_occurrence`, `papercuts_add_addendum`.**
  ← 1.6, 1.7, 3.4, 4.1, 4.2. AC: §8.3; `possible_duplicates` flow with `next_steps`, including the
  regression flow through `reopen: true`; candidates through 4.2's summary encoder; `redacted` in
  responses; `isError` results for rule violations. It owns the `maintenance` result mapping
  (`isError` with `structuredContent` `{"code": "maintenance"}`, §6.4) that every write tool uses,
  and the optional `code` property on every write tool's output schema. E2E tests.
- **4.4 Metadata tool: `papercuts_update`.** ← 1.6, 1.7, 4.1, 4.2, 4.3. AC: §8.3 and §4.5;
  presence-tracking input decoding, so an explicit `null` is rejected and not read as omitted;
  merge-patch semantics for `context_patch`, with validation on the merged document; `redacted` in
  responses; `destructiveHint: true` and `idempotentHint: true`; E2E lifecycle test (resolve,
  repeat the resolve as a no-op, reactivate and check the `state_change` addendums, mark a
  duplicate of a fixed papercut). With 4.3 it owns the §11 end-to-end workflow test through all six
  tools.
- **4.5 Server instructions.** Shipped with 4.1 (#21).

### Epic 5 — Skills
Items 5.1, 5.2, and 5.3 landed together as one issue (#25), after 5.0.

- **5.0 Spike: Skills extension support in the Go SDK.** Done (#24). The finding is in §8.4:
  go-sdk v1.9.0 has no native support, and v1 takes Outcome C (prompts and plain `skill://`
  resources), verified against Claude Code 2.1.337.
- **5.1 Author skill content.** Done (#25). ← 4.2–4.4 (the tool names must be final). AC: the
  four `SKILL.md` files with frontmatter, including the §8.4 filing bar and never-log list, the
  §8.4 two-step task-start check, and the context-keys reference; each reviewed by running a real
  agent session against a local server.
- **5.2 Expose skills as prompts.** Done (#25). ← 5.1. AC: prompts with optional arguments,
  rendered as an argument preamble plus the skill body (§8.4); E2E `prompts/list` and
  `prompts/get`.
- **5.3 Expose skills as resources.** Done (#25), on Outcome C. ← 5.0, 5.1. AC: static
  `skill://<name>/SKILL.md` resources (Outcome C in §8.4: no `skills/list`, `skills/get`, or
  extension capability in v1) and the context-keys resource readable through `resources/read`;
  E2E tests; the resources and prompts appear in Claude Code.

### Epic 6 — Packaging and docs
Items 6.1 to 6.4 landed together as one issue (#26), after 4.1 (`healthcheck` needs `/healthz`) and
the six tools, which the README's example and the smoke test call. #32 added the Dockerfile without
`HEALTHCHECK` and the compose file with `postgres` and `papercuts` earlier, for the e2e tier.

- **6.1 Dockerfile.** ← 4.1. AC: §10 image, with base images pinned by digest; non-root;
  `HEALTHCHECK`; under 30 MB; a CI job that builds the image.
- **6.2 docker-compose stack.** ← 6.1, 2.1. AC: §10 services, credentials from `.env` (password
  passed as `PGPASSWORD`, tested with a password containing `@` and `/`), and the
  `embeddings` profile; only the server's port published, on loopback; pinned image and model
  versions; Dependabot config; `docker compose up` gives a working server on a clean machine.
- **6.3 README and client setup.** ← 6.2, 5.0–5.3. AC: quickstart (set the password in `.env`
  before the first `up`, and how to change it later), env reference, `docker run` only with
  `-p 127.0.0.1:8080:8080` and the warning about `-p 8080:8080`, Claude Code and generic client
  config, a workflow example.
- **6.4 Container smoke test in CI.** ← 6.2. AC: §11 smoke test job.

Suggested order: Epic 0 → 1 → 4.1 → 2 → 3 → 4 → 5 → 6. Epic 2 follows 4.1, because the backfill
worker runs inside `serve`.

---

## 13. Future phases: requirements only

### v2
- **Authentication and authorization.** The OAuth 2.1 resource server shipped in v1 (#60, §8.1).
  Still to come: static API keys for simpler deployments, opaque tokens through introspection
  (RFC 7662), per-principal or per-tool authorization, and per-principal reporter identity (the
  token's subject recorded on papercuts and addendums, a schema change).
- **Multi-tenancy.** Workspaces/projects with isolated papercuts. Possibly non-enumerable public
  IDs.
- **Duplicate management.** Merge papercuts (moving occurrences and addendums), and find duplicates
  among existing papercuts in bulk.
- **Corrections and redaction.** Let a privileged operator correct or redact existing content
  (for example, a secret the v1 patterns missed) while keeping an audit trail.
- **Impact ranking by breadth.** Browse sorts on distinct sessions, distinct repos, and distinct
  days, alongside raw `occurrence_count`, so a single looping agent can't inflate a papercut. The
  data already exists in addendum contexts (`session_id`, `repo_name`).
- **Fix verification.** A derived stage for fixed papercuts (for example `verifying` → `verified`,
  or `regressed`) based on how much activity has passed since the fix without a recurrence. The v1
  `state_change` addendums already record each fix and each reactivation.
- **GitHub integration.** Create an issue from a papercut, and resolve papercuts automatically when
  the linked PR merges.
- **Agent-client packaging.** A Claude Code plugin and equivalents for other clients, including:
  - A **failure-time hook** (`PostToolUseFailure`, `http` or `mcp_tool` type) that searches with the
    error text and returns a one-line known workaround as `additionalContext`: workaround mode at
    the moment of failure, at near-zero token cost.
  - A **SessionStart** hook (a `command` or `http` hook, since `mcp_tool` hooks don't run on
    SessionStart at launch) that runs the workaround check for the current repo.
  - Hooks must only **retrieve**. They must not record failures automatically: the StartupBros
    papercut plugin needed quarantine and fingerprinting to cope with auto-captured noise, and
    blotter removed its hook entirely (§15).
- **Retry safety.** Retried write calls can double-count occurrences or create two papercuts.
  Writes need an idempotency mechanism (for example, an optional client request ID).
- **Metadata history.** v1 records state changes but keeps no history of other metadata edits
  (type, severity, context, note edits between state changes), and edits are last-writer-wins. Record
  who changed what and when, and support optimistic concurrency.
- **Observability.** OpenTelemetry traces and metrics, plus usage analytics (top papercuts, time to
  resolution).

### Later / under consideration
- A web UI for browsing and triage.
- MCP resource subscriptions or notifications when papercuts matching a context change.
- LLM-assisted clustering and summarization of related papercuts.
- Retention and archival policies. Export and import.
- Rate limiting and quotas (once there are remote, multi-user deployments).

---

## 14. Decision log

| Question | Decision | Reason |
|----------|----------|--------|
| Should papercuts carry a severity? | Yes, `low` \| `medium` \| `high`, editable in metadata (§4.5). | Every comparable papercuts tool has a three-level field, and fix-mode agents need it to prioritize. Levels are defined by consequence. |
| Record bugs as well as friction? | Yes: every papercut has a type, `friction` or `bug` (§4.5). | A bug found in passing was usually lost: the guidance ruled bugs out, and the agent that finds one is rarely the one to fix it. The filing bar (§8.4) still applies, and the server does not replace an issue tracker (§1.2). |
| Is the type part of the report or metadata? | Metadata, editable, with no history (§4.5). | The report is insert-only (D5) and an agent can get the type wrong. A wrong type must be correctable, like a wrong severity. |
| Does the duplicate check compare types? | No (§7.4). | Two agents can file the same problem under different types. Splitting the pools by type would create both; each candidate shows its type instead, so a wrong one can be corrected. |
| Block likely duplicates, or create and warn? | Block until `confirm_new: true` (D7). | Agents rarely clean up duplicates after the fact, and v1 has no merge. Occurrence addendums keep the repeat signal that the StartupBros plugin's "never dedup before logging" rule protects (§15). `confirm_new` usage is logged to tune thresholds. |
| Integer IDs or UUIDs? | Integers (D10). | Short IDs are cheaper for agents and harder to mistype. Prior art uses content-hash IDs only because file-based logs merge across git branches, which a central database doesn't need. |
| Full-text language? | `simple` (D11). | Papercut text is mostly commands, flags, and paths, which English stemming mangles. |
| Allow notes on inactive papercuts? | Yes (§4.2). | Post-mortem detail (what fixed it, what to watch for) is often only known after a papercut is resolved, and a note changes no state. |
| Flag reports that match `wont_fix` / `invalid` / `obsolete` papercuts? | No (§7.4). | Only active and recently fixed papercuts are dedup-checked. Closed papercuts are found with `state=inactive`. |
| Make retried writes safe? | Not in v1 (§13). | Deferred to v2. |
| Keep a history of state changes when metadata is editable? | Yes, as server-written `state_change` addendums (§4.2, §4.5). | Without it, reactivating a papercut erases how it was fixed, and v2's `regressed` stage would have no data. Other metadata edits stay history-free until v2. |
| Serve skills through the Skills extension (SEP-2640) in v1? | No: prompts and plain `skill://` resources only (§8.4, Outcome C). | go-sdk v1.9.0 has no native support. Custom `skills/list` and `skills/get` handlers work, but Claude Code 2.1.337 never calls them. |
| What can `duplicate_of` point to? | Any other papercut that isn't itself a duplicate, active or not (§4.5). | A late-found duplicate of a fixed or `wont_fix` papercut can still be linked. Cycles can't form; chains are followed to the root. |
| How are JWT access tokens verified? | `github.com/go-jose/go-jose/v4` parses and checks signatures; discovery and the JWKS cache are hand-written in `internal/auth` (§8.1). | Every acceptance rule (algorithm list, leeway, the ID-token guard, the once-a-minute refresh, 503 on an unreachable JWKS) is the package's own, so no library default has to be found and switched off. |
| What audience must a token carry? | The resource URL by default; `PAPERCUTS_AUTH_AUDIENCE` overrides it, never with a client ID. Tokens that look like OIDC ID tokens are refused (§8.1). | The resource URL is what RFC 8707 resource indicators put in `aud`, and an ID token never carries it. An override is needed for issuers such as Entra; set to a client ID it would admit ID tokens, which the heuristic guard (`nonce`, `at_hash`, `c_hash`, `typ`) catches only in part; the opt-in `rfc9068` token profile refuses every token not typed `at+jwt`, for issuers that type their access tokens. |
| Discover the issuer at startup or on first use? | At startup, with a 10 s budget; `serve` exits 1 when it fails (§9). | A misconfigured issuer shows at once rather than as 401s later. The cost, accepted, is that an issuer outage at boot leaves the server down until it is started again, since the `papercuts` service has no restart policy. |

---

## 15. Prior art

No papercuts **MCP server** existed at the time of writing. Existing tools are CLIs, skills, or
Claude Code plugins that write to a local, per-repo or per-machine file. What this design takes
from them:

| Prior art | What we took |
|-----------|--------------|
| [treygoff24/papercuts](https://github.com/treygoff24/papercuts) (Rust CLI, append-only JSONL) | Append-only model; three-level severity; `evidence` (command, exit code, capped stderr); "file it and keep going". |
| [BigCactusLabs/blotter](https://github.com/BigCactusLabs/blotter) (fork of the above) | `invalid` resolution; `fix.kind` (from its promotion types); write-time redaction; checking for recurrence after a fix. It removed its Claude Code hook in 1.0 and went back to instruction snippets, one reason v2 hooks only retrieve. |
| The StartupBros [papercut plugin](https://github.com/StartupBros-com/hov-stack/tree/main/plugins/papercut) (a Claude Code `PostToolUseFailure` hook plus a CLI) | Ranking by distinct sessions (v2); `regressed` and verification stages (v2); a one-line hint at the moment of failure (v2 hook). Its hook logs every hard tool failure, and it needs quarantine and signature fingerprinting to cope with the resulting noise, the other reason v2 hooks only retrieve. Its rule is "never dedup before logging", because repeats are its ranking signal; and because different wordings never group, agents must reuse a manual signature. Our occurrence addendums keep the repeat signal, and semantic dedup replaces the signatures. |
| [every-app/open-seo papercuts skill](https://claudeskills.info/skills/every-app/open-seo/papercuts/) and the [nevalang papercut skill](https://tessl.io/registry/skills/github/nevalang/neva/papercut) | The two-question filing bar and never-log list (§8.4). |
| [mem0](https://docs.mem0.ai/core-concepts/memory-operations/add), [MCP memory server](https://github.com/modelcontextprotocol/servers/tree/main/src/memory), [Basic Memory](https://github.com/basicmachines-co/basic-memory), [beads](https://github.com/steveyegge/beads) | Add-only memory beats update-in-place; hybrid full-text + vector search; `duplicates` / `supersedes` links (our `duplicate_of`). |
| [MCP Skills extension (SEP-2640)](https://modelcontextprotocol.io/extensions/skills/overview), [Claude Code hooks](https://code.claude.com/docs/en/hooks) and [MCP docs](https://code.claude.com/docs/en/mcp), [Writing tools for agents](https://www.anthropic.com/engineering/writing-tools-for-agents) | Skills delivery (D9); the 4,096-character instructions limit and tool-search keywords (§8.2); namespaced, typed, concise tools with actionable errors (§8.3). |

What this design does that the prior art doesn't:
- **Shared store across repos and machines.** The papercut plugin lists "no team aggregation" as a
  limitation.
- **Semantic dedup.** It solves the wording problem other tools work around with manual signatures.
- **Workaround mode.** Prior art collects a backlog for humans to fix; none feed stored workarounds
  back to agents at task start.
