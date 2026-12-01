# papercuts-mcp — Design (v1 / MVP)

Status: draft for review · Last updated: 2026-12-01 (revised after prior-art review, §15)

## 1. Summary

`papercuts-mcp` is an MCP server that AI agents use to **record** and **retrieve** workflow
papercuts: gotchas, recurring workarounds, flaky tools, misleading docs, and other friction
that keeps costing time across sessions.

An agent uses the retrieved papercuts in one of two ways, depending on why the session exists:

1. **Workaround mode.** At the start of a task (or on hitting an error), the agent searches for known
   papercuts that match its context and applies the documented workarounds instead of
   rediscovering them.
2. **Fix mode.** In a session meant to pay down friction, the agent lists the highest-impact
   active papercuts, plans fixes, links issues and PRs, and resolves papercuts once they are fixed.

v1 is a single Go binary that serves MCP over **streamable HTTP only**. It stores data in **Postgres
(with pgvector)**, gets embeddings from any **OpenAI-compatible embeddings API** (Ollama by default),
ships as a **Docker** image with a docker-compose stack, and has **no auth**: it is meant for local
deployment.

### 1.1 Goals (v1)

- Agents can report a papercut with free-form, nested **context** (repo, skills, GitHub links, …).
- Papercuts are **append-only**: core fields never change. All later information is added as
  **addendums**, each with its own context.
- **State tracking.** Each papercut is `active` or inactive. Deactivating one requires a structured
  resolution.
- **Duplicate-aware reporting.** Agents search first. The server also checks a new report for
  likely duplicates and steers the agent to record an **occurrence** on the existing papercut.
- **Hybrid search.** Full-text, trigram (fuzzy title), and semantic vector search, combined with
  Reciprocal Rank Fusion, with filters on context.
- **Built-in skills.** The server exposes usage guidance as MCP **Skills-extension** skills
  (backed by resources) and as MCP **prompts**.
- **Basic secret redaction on write.** Papercuts can't be edited, so a leaked token would otherwise
  be permanent.
- One-command local deployment: `docker compose up`.

### 1.2 Non-goals (v1)

- Authentication, authorization, multi-tenancy (v2).
- stdio or SSE transports.
- Editing or deleting papercuts, and merging duplicates (v2).
- A UI of any kind.
- Automatic GitHub integration (v2).

---

## 2. Key decisions

| # | Decision | Rationale |
|---|----------|-----------|
| D1 | **Go + official `github.com/modelcontextprotocol/go-sdk`** | It is the official SDK. It has streamable HTTP, typed tool handlers that generate JSON Schemas, and prompts and resources. |
| D2 | **Streamable HTTP, stateless mode, single `/mcp` endpoint** | No tool needs server-to-client requests or sessions. Stateless mode makes restarts and scaling trivial. |
| D3 | **Postgres 17 + pgvector + pg_trgm** | One datastore covers relational data, JSONB context, full-text, fuzzy, and vector search. |
| D4 | **pgx/v5 with hand-written SQL; goose for embedded migrations** | Search queries are dynamic (optional filters and sorts), which fits code generators like sqlc badly. goose migrations are embedded with `go:embed`, so the binary is self-contained. |
| D5 | **Append-only papercuts** | Title, description, original workaround, and context are immutable (a DB trigger enforces this). Later facts become addendums. Derived state columns are updated in the same transaction. |
| D6 | **`active` boolean plus a structured resolution** | Simple to query. A resolution (`fixed` \| `obsolete` \| `duplicate` \| `wont_fix` \| `invalid`) is required to deactivate. `invalid` closes noise without skewing fix metrics the way `wont_fix` would. |
| D7 | **Soft-block duplicate check on report** | If a new report closely matches an active papercut, or a recently fixed one (a possible regression), the server **does not create it**. It returns the candidates, and the agent either records an occurrence or retries with `confirm_new: true`. In practice agents don't go back and clean up duplicates after creating them, so the check happens before creation. |
| D8 | **One OpenAI-compatible `/v1/embeddings` client** | Works with Ollama (the compose default, fully local), OpenAI, vLLM, LM Studio, and others. If the embedder is unavailable, search falls back to full-text plus trigram. |
| D9 | **Skills authored once as embedded markdown** | Each skill is served through the MCP Skills extension (SEP-2640: `skills/list`, `skills/get`, static `skill://<name>/SKILL.md` resources with frontmatter), so clients such as Claude Code surface them as real skills. The same content is also served as an MCP prompt, where arguments are templated in. The server's `instructions` point agents to both. |
| D10 | **Integer IDs** | Short IDs (`42`) cost agents fewer tokens and are harder to mistype than UUIDs. Exposing them is fine while there is no auth or multi-tenancy (revisit in v2). |
| D11 | **`simple` full-text configuration** | Papercut text is mostly commands, flags, and paths, which English stemming mangles. Trigram and vector search cover fuzzy and semantic matching. |

---

## 3. Architecture

```mermaid
flowchart LR
  A[Agent / MCP client] -- streamable HTTP POST /mcp --> H[HTTP server<br/>origin check, logging]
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
cmd/papercuts-mcp/        main: subcommands serve | migrate | reembed
internal/config/          env parsing + validation
internal/store/           pgx pool, queries, transactions
internal/store/migrations/ goose SQL migrations (go:embed)
internal/embed/           Embedder interface, OpenAI-compatible client, fake for tests
internal/search/          FTS / trigram / vector queries, RRF fusion, dedup scoring
internal/papercuts/       domain types, validation, service (business rules)
internal/mcpserver/       tool/prompt/resource registration + handlers
internal/skills/          embedded skill markdown + templating
internal/httpserver/      mux, /mcp, /healthz, /readyz, origin middleware, shutdown
deploy/                   Dockerfile, docker-compose.yml
```

### 3.2 Process and binary

- `papercuts-mcp serve` (default). Runs pending migrations unless `PAPERCUTS_AUTO_MIGRATE=false`,
  checks that the embedding config matches the DB, starts the backfill worker, and serves HTTP.
- `papercuts-mcp migrate [up|down|status]`. Explicit migration control.
- `papercuts-mcp reembed [--dims N]`. Re-embeds every papercut, for example after changing the
  model. With `--dims`, it first changes the vector column dimension (see §6.4).
- Graceful shutdown on SIGINT/SIGTERM: stop accepting connections, drain in-flight requests
  (15 s timeout), stop the worker, close the pool.

---

## 4. Domain model

```mermaid
erDiagram
  PAPERCUT ||--o{ ADDENDUM : has
  PAPERCUT {
    bigint id PK
    text title "immutable"
    text description "immutable"
    text workaround "immutable, original"
    severity severity "immutable"
    jsonb context "immutable"
    text current_workaround "derived"
    bool active "derived"
    resolution resolution "derived"
    bigint duplicate_of "derived"
    timestamptz resolved_at "derived"
    int occurrence_count "derived"
    timestamptz last_seen_at "derived"
    timestamptz created_at
    timestamptz updated_at "derived"
    vector embedding "derived"
  }
  ADDENDUM {
    bigint id PK
    bigint papercut_id FK
    addendum_kind kind
    text body
    jsonb context
    resolution resolution "kind=resolution only"
    bigint duplicate_of "resolution=duplicate only"
    timestamptz created_at
  }
```

### 4.1 Papercut

| Field | Type | Notes |
|-------|------|-------|
| `id` | int | Server-assigned. |
| `title` | string, 1–200 chars | Short and searchable, phrased as the symptom (e.g. "`go test ./...` hangs when Docker is not running"). |
| `description` | string, 1–8000 chars | What happens, when it happens, and why (if known). |
| `workaround` | string, ≤ 8000, optional | The workaround known when the papercut was reported. |
| `severity` | `low` \| `medium` \| `high`, default `medium` | Defined by consequence. `low`: a minor detour. `medium`: costs real time or needs a non-obvious workaround. `high`: blocks the task, or risks bad output, without the workaround. Used to rank papercuts for fixing. |
| `context` | JSON object | See §4.3. |
| `current_workaround` | derived | The body of the latest `workaround` addendum, or else `workaround`. |
| `active` | derived bool | `true` on create. Set to `false` by `resolution` and back to `true` by `reopen`. |
| `resolution`, `duplicate_of`, `resolved_at` | derived | Copied from the latest `resolution` addendum. Null while active. |
| `occurrence_count` | derived int | Starts at 1 (the report) and goes up by 1 for each `occurrence` addendum. |
| `last_seen_at` | derived | Time of the report or of the latest occurrence. |
| `created_at`, `updated_at` | timestamps | Set by the server. `created_at` is a column, not a context key. |

### 4.2 Addendum

Addendums are immutable, timestamped entries attached to a papercut.

| Kind | Body | Extra fields | Effect on papercut |
|------|------|--------------|--------------------|
| `note` | required | — | `updated_at` |
| `workaround` | required (the new or updated workaround) | — | `current_workaround`; the embedding is marked stale |
| `occurrence` | optional (what happened this time) | — | `occurrence_count += 1`, `last_seen_at` |
| `resolution` | required (why or how it was resolved) | `resolution`; `duplicate_of` when `resolution=duplicate` | `active=false`, `resolution`, `duplicate_of`, `resolved_at` |
| `reopen` | required (why it is back) | — | `active=true`; `resolution`, `duplicate_of`, and `resolved_at` cleared |

State rules (the service enforces them; each runs in one transaction):

- `occurrence` and `workaround` on an **inactive** papercut return an error that tells the agent to
  `reopen` it first. `note` is allowed on inactive papercuts so that agents can add post-mortem
  detail.
- `resolution` requires an active papercut, and `reopen` requires an inactive one.
- `duplicate_of` must name a different, existing papercut. It may itself be inactive, but the
  error message points the agent to that papercut's `duplicate_of`.
- `resolution` values: `fixed` (a change removed the friction), `obsolete` (the tool or code is
  gone), `duplicate`, `wont_fix` (real, but intentionally accepted), `invalid` (noise: not a
  papercut, a one-off mistake, or a report that fails the filing bar in §8.4).

### 4.3 Context

`context` is an optional, nested JSON object of contextual key-value data. Both papercuts and
addendums carry one.

Validation:
- Must be a JSON object. Values can be strings, numbers, booleans, arrays of scalars, or nested
  objects.
- Keys match `^[A-Za-z0-9_-]{1,64}$`. Dots are not allowed, so dotted paths such as
  `github.pr_url` in docs and filters are unambiguous and always mean nesting.
- Maximum nesting depth is 5. Maximum serialized size is 16 KB.

**Well-known keys.** These are documented in the skills and in the `papercuts://reference/context-keys`
resource. They are conventions, not enforced:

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
| `github.issue_url` | `{"github": {"issue_url": "…"}}` | Issue that tracks the fix. |
| `github.pr_url` | `{"github": {"pr_url": "…"}}` | PR that fixes it (typically on a `resolution` addendum). |
| `session_id` | `"7f3c…"` | The agent session's ID. Lets v2 count distinct sessions (§13). |
| `evidence` | `{"cmd": "go test ./...", "exit_code": 1, "error_excerpt": "…"}` | What actually failed. Keep `error_excerpt` under about 4 KB. Redaction (§4.4) applies. |
| `fix.kind` | `{"fix": {"kind": "test"}}` | On `resolution` addendums: what kind of change removed the papercut (`doc` \| `skill` \| `guard` \| `test` \| `tool` \| `process` \| `code`). |

**Filtering semantics.** A `context_filter` object matches a papercut if the papercut's context
**or any of its addendums' contexts** contains the filter, using JSONB containment (`@>`). Array
containment works naturally: `{"skills": ["x"]}` matches any context whose `skills` array includes
`"x"`. Because addendum contexts count, a papercut first reported in repo A and later seen in repo
B (through an occurrence addendum with `repo_name: B`) is found by filtering on either repo.

### 4.4 Secret redaction

Papercuts and addendums can't be edited, so the service redacts likely secrets **before** writing
any free-text field (`title`, `description`, `workaround`, addendum `body`) and every string value
in `context`. A small, tested set of patterns is replaced with `[REDACTED:<kind>]`:

- `Authorization: Bearer …` and similar `token=` / `api_key=` / `password=` assignments
- Well-known key formats: GitHub tokens (`ghp_`, `gho_`, `ghs_`, `github_pat_`), AWS access key IDs,
  Anthropic and OpenAI keys (`sk-…`), Slack tokens (`xox…`), and PEM private-key blocks
- Passwords in connection strings (`scheme://user:PASSWORD@host`)

The write response includes `redacted: ["<kind>", …]` when anything was replaced, so the agent
knows. Redaction is on by default (`PAPERCUTS_REDACT=true`). It is a safety net, not a guarantee;
the skills still tell agents never to include secrets. Operator-driven redaction of existing rows
is v2.

---

## 5. Database schema (v1 migration `0001_init.sql`)

```sql
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TYPE severity       AS ENUM ('low', 'medium', 'high');
CREATE TYPE resolution     AS ENUM ('fixed', 'obsolete', 'duplicate', 'wont_fix', 'invalid');
CREATE TYPE addendum_kind  AS ENUM ('note', 'workaround', 'occurrence', 'resolution', 'reopen');

CREATE TABLE papercuts (
  id                 BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  -- immutable
  title              TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
  description        TEXT NOT NULL CHECK (char_length(description) BETWEEN 1 AND 8000),
  workaround         TEXT CHECK (workaround IS NULL OR char_length(workaround) <= 8000),
  severity           severity NOT NULL DEFAULT 'medium',
  context            JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- derived (maintained by the service in the same txn as addendum inserts)
  current_workaround TEXT,
  active             BOOLEAN NOT NULL DEFAULT true,
  resolution         resolution,
  duplicate_of       BIGINT REFERENCES papercuts(id),
  resolved_at        TIMESTAMPTZ,
  occurrence_count   INTEGER NOT NULL DEFAULT 1,
  last_seen_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- search
  search_tsv         TSVECTOR GENERATED ALWAYS AS (
                       setweight(to_tsvector('simple', title), 'A') ||
                       setweight(to_tsvector('simple', description), 'B') ||
                       setweight(to_tsvector('simple', coalesce(current_workaround, '')), 'C')
                     ) STORED,
  embedding          vector(768),          -- dimension set by config; see §6.4
  embedding_model    TEXT,
  embedding_stale    BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE addendums (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  papercut_id  BIGINT NOT NULL REFERENCES papercuts(id) ON DELETE CASCADE,
  kind         addendum_kind NOT NULL,
  body         TEXT CHECK (body IS NULL OR char_length(body) <= 8000),
  context      JSONB NOT NULL DEFAULT '{}'::jsonb,
  resolution   resolution,
  duplicate_of BIGINT REFERENCES papercuts(id),
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK ((kind = 'resolution') = (resolution IS NOT NULL)),
  CHECK (duplicate_of IS NULL OR resolution = 'duplicate')
);

-- Immutability guards
--   papercuts: trigger rejects UPDATE of title, description, workaround, severity, context, created_at
--   addendums: trigger rejects any UPDATE

CREATE INDEX papercuts_tsv_idx        ON papercuts USING gin (search_tsv);
CREATE INDEX papercuts_title_trgm_idx ON papercuts USING gin (title gin_trgm_ops);
CREATE INDEX papercuts_embedding_idx  ON papercuts USING hnsw (embedding vector_cosine_ops);
CREATE INDEX papercuts_context_idx    ON papercuts USING gin (context jsonb_path_ops);
CREATE INDEX papercuts_active_seen_idx ON papercuts (active, last_seen_at DESC);
CREATE INDEX papercuts_resolved_idx   ON papercuts (resolved_at DESC) WHERE resolution = 'fixed';
CREATE INDEX papercuts_stale_idx      ON papercuts (id) WHERE embedding_stale;
CREATE INDEX addendums_papercut_idx   ON addendums (papercut_id, created_at);
CREATE INDEX addendums_context_idx    ON addendums USING gin (context jsonb_path_ops);
```

Hard deletes are not exposed in v1. `ON DELETE CASCADE` is only for manual cleanup by an operator.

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
- `openai.Client`: `POST {EMBEDDING_BASE_URL}/embeddings` with `{model, input}` and an optional
  `Authorization: Bearer {EMBEDDING_API_KEY}` header. It supports the optional
  `EMBEDDING_DOCUMENT_PREFIX` / `EMBEDDING_QUERY_PREFIX` settings, which models such as
  `nomic-embed-text` need (`search_document: ` / `search_query: `).
- `noop`: used when `EMBEDDING_ENABLED=false`. Vector search is skipped.
- `fake`: deterministic hash-based vectors for tests.

### 6.2 What gets embedded

The embedded text is `title + "\n\n" + description + "\n\nWorkaround: " + current_workaround`. A
`workaround` addendum sets `embedding_stale=true`.

### 6.3 Lifecycle

- **On report:** the new text is embedded synchronously, with a timeout
  (`EMBEDDING_TIMEOUT`, default 5 s). That vector is used for the duplicate check and stored
  with the row. If embedding fails, the row is stored with `embedding_stale=true`, and the
  duplicate check runs without the vector signal.
- **Backfill worker:** every `EMBEDDING_BACKFILL_INTERVAL` (default 30 s), embeds rows where
  `embedding_stale` is true, in batches of 32, with exponential backoff while the embedder is failing.
- **Query time:** if embedding the query fails, the vector list is dropped from fusion. The response
  includes `"degraded": ["vector"]` so agents know.

### 6.4 Model and dimension changes

At startup, `serve` compares `EMBEDDING_DIMENSIONS` with the column's `vector(N)` dimension. If they
differ, it refuses to start and points to `papercuts-mcp reembed --dims N`. That command drops the
HNSW index, alters the column type, marks every row stale, re-embeds, and recreates the index. If
only `EMBEDDING_MODEL` changes (same dimensions), `serve` logs a warning when rows have a different
`embedding_model`, and `reembed` fixes them.

---

## 7. Search and duplicate detection

### 7.1 Retrieval lists

Each list applies the same filters (`active`, `context_filter`, `severity_min`, `seen_since`) and
returns up to 50 candidate IDs, in rank order:

1. **Full-text:** `search_tsv @@ websearch_to_tsquery('simple', $q)`, ranked by `ts_rank_cd`.
2. **Trigram:** `title % $q` (with `pg_trgm.similarity_threshold` = 0.3), ranked by `similarity(title, $q)`. This catches typos and short queries.
3. **Vector:** `embedding <=> $qvec`, ranked by cosine distance. Rows without an embedding are skipped.
4. **Context preference (optional):** when `context_prefer` is given, papercuts whose context (or
   whose addendums' contexts) contain it, ranked by `last_seen_at`. This boosts results without
   excluding the rest. For example, an agent can prefer its own repo's papercuts and still see
   global ones.

### 7.2 Fusion

The lists are combined with Reciprocal Rank Fusion in Go: `score(d) = Σ 1/(60 + rank_i(d))`. Each
result includes `match` reasons (`["fulltext", "vector", "context"]`) so agents can tell how
confident a result is. The lists run concurrently, and the fusion code is pure and unit-tested.

### 7.3 Browse mode (no query)

When `query` is empty, search becomes a filtered list sorted by `sort`:
`last_seen` (default), `occurrences`, `severity` (then occurrences), or `created`. Pagination
uses an opaque `cursor`. Fix-planning agents use `sort=occurrences` or `sort=severity`.

### 7.4 Duplicate check on report

Unless `confirm_new: true` is passed, `papercuts_report` searches the new report against two pools:

- **active** papercuts, where a match is a likely **duplicate**
- papercuts resolved as `fixed` within `DEDUP_REGRESSION_WINDOW` (default 90 days), where a match
  is a likely **regression**: the fix didn't hold

A candidate matches if any of these holds:

- vector cosine similarity ≥ `DEDUP_VECTOR_THRESHOLD` (default 0.85)
- trigram `similarity(title)` ≥ `DEDUP_TRIGRAM_THRESHOLD` (default 0.6)
- the candidate ranks first in both the full-text and vector lists

If there are any matches, nothing is created. The tool returns `status: "possible_duplicates"`
with up to 5 candidates. Each candidate is a summary plus `match_kind: "duplicate" | "regression"`,
and includes its `current_workaround`, so the agent can apply a known workaround immediately. The
response tells the agent what to do next:

- **duplicate:** record an occurrence on the matching papercut, and add a `workaround` or `note`
  addendum if you learned something new
- **regression:** `papercuts_reopen` the papercut with what you saw (the reopen body and context
  serve as the occurrence record)
- **no real match:** call again with `confirm_new: true`

Every `confirm_new: true` report is logged (as an info-level event with the top candidate's
scores) so the thresholds can be tuned from real use. The thresholds are starting points,
calibrated by the search integration tests (§11).

---

## 8. MCP surface

### 8.1 Transport

- `POST /mcp` (and `GET`/`DELETE` as the spec requires; in stateless mode these return 405), served
  by the SDK's `StreamableHTTPHandler` with `Stateless: true`.
- **Origin validation.** Requests with an `Origin` header not in `PAPERCUTS_ALLOWED_ORIGINS`
  (default: `http://localhost:*`, `http://127.0.0.1:*`) get a 403. This defends against DNS
  rebinding, which the MCP spec requires for local servers. Requests without an `Origin` header
  (CLI clients) are allowed.
- `GET /healthz` (process alive) and `GET /readyz` (DB ping succeeds and migrations are current).
- Structured request logging with `log/slog`: method, tool name, duration, and error. Tool arguments
  are **not** logged.

### 8.2 Server instructions (returned at initialize)

> Known gotchas, workarounds, known issues, and flaky tools for this workflow ("papercuts").
> Before non-trivial work, call `papercuts_search` with your context (e.g. `repo_name`) to learn
> known workarounds. When you hit friction that cost you time, search first, then either
> `papercuts_record_occurrence` or `papercuts_report`, and continue your task. Never include
> secrets. For detailed guidance use the `papercuts-*` skills or prompts.

Constraints: the text must stay well under 4,096 characters, because Claude Code truncates server
instructions there. It also leads with the words agents and tool search are likely to match on
("gotcha", "workaround", "known issue", "flaky"), because tool search loads only tool names and
server instructions up front. Keep the tool count at seven `papercuts_`-prefixed tools with typed
schemas rather than one tool with an `action` parameter.

### 8.3 Tools

All tools have typed inputs and outputs, with JSON Schemas generated from Go structs. They return
`structuredContent` along with a JSON text block. Validation and state-rule failures come back as
tool results with `isError: true` and an actionable message (for example, *"papercut 42 is resolved
(fixed); call papercuts_reopen first"*), not as protocol errors.

| Tool | Annotations | Input | Output |
|------|-------------|-------|--------|
| `papercuts_search` | readOnly | `query?`, `context_filter?`, `context_prefer?`, `include_inactive?` (default false), `severity_min?`, `seen_since?`, `sort?`, `limit?` (default 10, max 50), `cursor?` | `results[]` of summaries, `next_cursor?`, `degraded?` |
| `papercuts_get` | readOnly | `ids[]` (1–20), `addendum_limit?` (default 20, newest first) | full papercuts with `addendums[]` |
| `papercuts_report` | — | `title`, `description`, `workaround?`, `severity?`, `context?`, `confirm_new?` | `status: "created" \| "possible_duplicates"`, `papercut?`, `candidates?` (each with `match_kind`), `redacted?` |
| `papercuts_record_occurrence` | — | `id`, `note?`, `context?` | updated summary |
| `papercuts_add_addendum` | — | `id`, `kind: "note" \| "workaround"`, `body`, `context?` | the addendum plus the updated summary |
| `papercuts_resolve` | destructive=false, idempotent=false | `id`, `resolution`, `body`, `duplicate_of?`, `context?` (e.g. `github.pr_url`) | updated summary |
| `papercuts_reopen` | — | `id`, `body`, `context?` | updated summary |

A **summary** (returned by search and writes) is
`{id, title, severity, active, resolution?, current_workaround (truncated to 300 chars), occurrence_count, last_seen_at, created_at, context, score?, match?}`.
Summaries are kept small so search results stay cheap in the agent's context window. Agents call
`papercuts_get` for the full record. Write tools also return `redacted?` (§4.4).

### 8.4 Skills

The markdown lives in `internal/skills/<name>/SKILL.md` (`go:embed`). Each file has `name` and
`description` frontmatter. Each skill is served two ways:

- **MCP Skills extension (SEP-2640).** The server implements `skills/list` and `skills/get`, and
  exposes each skill as a **static** resource at `skill://<name>/SKILL.md`, readable through
  `resources/read`. Clients that support the extension (Claude Code, as `papercuts:<name>`) show
  these as real skills. Skill manifests carry content digests, so this text is never templated.
- **MCP prompts.** The same text, rendered with `text/template` so optional arguments (e.g. a
  pre-filled `context_prefer`) are substituted in. This is for clients without the Skills extension
  and for slash-command use.

Before implementation, confirm that the official Go SDK supports the Skills extension and the
protocol revision that defines it (see issue 5.0). If it doesn't, implement `skills/list` and
`skills/get` as custom methods, or ship prompts and plain resources first and add the extension
when the SDK catches up.

| Skill | Prompt name (args) | Skill resource | Purpose |
|-------|--------------------|----------------|---------|
| Overview | `papercuts-overview` | `skill://papercuts-overview/SKILL.md` | What a papercut is (and isn't), the two modes, the tool map, and the rule: no secrets or tokens in any field. |
| Workaround mode | `papercuts-check` (`repo_name?`, `task?`) | `skill://papercuts-check/SKILL.md` | At task start: search with `context_prefer` = the current repo, read the top hits with `get`, apply the workarounds, and record an occurrence when a known papercut is hit again. |
| Reporting | `papercuts-report` (`repo_name?`) | `skill://papercuts-report/SKILL.md` | The filing bar and never-log list (below), search first, how to write the title, description, and workaround, which context keys to fill (including `evidence` and `session_id`), how to handle `possible_duplicates` (duplicate vs. regression), and "record it and continue the task". |
| Fix planning | `papercuts-fix` (`repo_name?`, `limit?`) | `skill://papercuts-fix/SKILL.md` | Browse by `occurrences` / `severity`, group related papercuts, propose a plan, add a `note` addendum with `github.issue_url` when work starts, and `resolve` with `github.pr_url` and `fix.kind` once the fix merges. Close noise as `invalid`. Check recently resolved papercuts so already-fixed ones aren't re-fixed. |
| Context keys | — | `papercuts://reference/context-keys` (plain resource) | The table of well-known keys from §4.3. |

**Filing bar (reporting skill).** Papercuts can't be edited or deleted, so this filter is the main
defense against noise. Report only when **both** are true:

1. Anyone working in the same setup (for example, on a fresh checkout) would hit it, not just you
   in this session.
2. A change to the repo, a tool, docs, or a skill could remove it.

Never report:
- your own mistakes (typos, wrong flags you chose, your own lint or test failures)
- flaky failures that passed on retry, unless they happen repeatedly
- sandbox or permission prompts and denials
- anything containing secrets, tokens, or credentials

After reporting or recording an occurrence, continue the original task. Don't stop to fix the
papercut unless the session's intent is fixing.

---

## 9. Configuration

All configuration comes from environment variables. The server validates them at startup and exits
non-zero with a clear message if any are invalid.

| Variable | Default | Notes |
|----------|---------|-------|
| `PAPERCUTS_HTTP_ADDR` | `:8080` | |
| `PAPERCUTS_DATABASE_URL` | — (required) | libpq / pgx URL |
| `PAPERCUTS_AUTO_MIGRATE` | `true` | |
| `PAPERCUTS_ALLOWED_ORIGINS` | `http://localhost:*,http://127.0.0.1:*` | |
| `PAPERCUTS_LOG_LEVEL` / `PAPERCUTS_LOG_FORMAT` | `info` / `json` | |
| `EMBEDDING_ENABLED` | `true` | |
| `EMBEDDING_BASE_URL` | `http://ollama:11434/v1` | |
| `EMBEDDING_MODEL` | `nomic-embed-text` | |
| `EMBEDDING_DIMENSIONS` | `768` | |
| `EMBEDDING_API_KEY` | empty | |
| `EMBEDDING_DOCUMENT_PREFIX` / `EMBEDDING_QUERY_PREFIX` | `search_document: ` / `search_query: ` | Set these to empty for OpenAI models. |
| `EMBEDDING_TIMEOUT` | `5s` | |
| `EMBEDDING_BACKFILL_INTERVAL` | `30s` | |
| `DEDUP_VECTOR_THRESHOLD` / `DEDUP_TRIGRAM_THRESHOLD` | `0.85` / `0.6` | |
| `DEDUP_REGRESSION_WINDOW` | `90d` | How far back fixed papercuts are checked for regressions (§7.4). |
| `PAPERCUTS_REDACT` | `true` | Secret redaction on write (§4.4). |

---

## 10. Packaging

- **Dockerfile:** a multi-stage build. The `golang:1.24` build stage uses `CGO_ENABLED=0` and
  `-trimpath -ldflags "-s -w -X main.version=…"`. The runtime stage is
  `gcr.io/distroless/static:nonroot`. Exposes 8080. Its `HEALTHCHECK` runs
  `papercuts-mcp healthcheck`, a tiny subcommand that GETs `/healthz`, because distroless has no curl.
- **docker-compose.yml:**
  - `postgres`: `pgvector/pgvector:pg17`, named volume, `pg_isready` healthcheck.
  - `ollama`: `ollama/ollama`, named volume for models.
  - `ollama-pull`: one-shot `ollama pull nomic-embed-text`.
  - `papercuts`: depends on postgres (healthy) and ollama-pull (completed). Ports bound to
    `127.0.0.1:8080:8080`, so it is never exposed on the LAN, since there is no auth.
- **Client setup (documented in the README):**
  `claude mcp add --transport http papercuts http://localhost:8080/mcp`, plus the generic
  `{"type": "http", "url": "http://localhost:8080/mcp"}` JSON config snippet.

---

## 11. Testing strategy

- **Unit:** validation (context rules, lengths), state machine transitions, RRF fusion, cursor
  encoding, skill templating, config parsing.
- **Store and search integration:** testcontainers-go with `pgvector/pgvector:pg17` and the fake
  embedder. Covers migrations up and down, the immutability triggers, context containment
  (including matches through addendums), each retrieval list, and dedup thresholds against a small
  fixture corpus of known duplicate and distinct pairs.
- **MCP end-to-end:** an `httptest` server and the go-sdk client over streamable HTTP. Covers listing
  tools, prompts, and resources, a full workflow (report → duplicate → occurrence → workaround →
  resolve → reopen), and error results.
- **Container smoke test (CI):** `docker compose up`, wait for `/readyz`, run one MCP
  `tools/list`. EMBEDDING_ENABLED=false in CI so the model isn't pulled.
- **CI (GitHub Actions):** `gofmt`/`golangci-lint`, `go test ./...` (integration tests behind a
  build tag or `-short` skip), Docker build.

---

## 12. Work breakdown (GitHub issue hierarchy)

Each **epic** is a parent issue and each numbered item is a child issue. Dependencies are listed as
`← needs`. Acceptance criteria (AC) are written so they can be pasted into the issues.

### Epic 0 — Project foundation
- **0.1 Repo layout, Makefile, lint, CI.** AC: the §3.1 directory skeleton; `make build test lint`;
  a GitHub Actions workflow running lint, unit tests, and a Docker build on PRs.
- **0.2 Config and logging.** ← 0.1. AC: every §9 variable parsed and validated, with typed errors;
  slog setup; unit tests.
- **0.3 CLI subcommands skeleton.** ← 0.2. AC: `serve`, `migrate`, `reembed`, `healthcheck`, `version`
  wired up (stubs are fine) with exit codes.

### Epic 1 — Storage
- **1.1 Migration framework.** ← 0.3. AC: goose with embedded migrations; `migrate up|down|status`;
  auto-migrate on `serve`; `/readyz` reports pending migrations.
- **1.2 Initial schema.** ← 1.1. AC: the §5 migration, including the immutability triggers; down
  migration; integration test proving that updates to immutable columns fail.
- **1.3 Integration test harness.** ← 1.1. AC: testcontainers helper giving each test package a fresh
  migrated DB; documented build tag; runs in CI.
- **1.4 Domain types and validation.** ← 0.1. AC: §4 types; context validation (keys, depth, size,
  value types); field length rules; table-driven tests.
- **1.5 Store: papercut and addendum operations.** ← 1.2, 1.4. AC: create, get (with addendums), and
  append-addendum, where each addendum kind updates the derived columns in one transaction;
  `SELECT … FOR UPDATE` on the papercut row so concurrent occurrences don't lose updates.
- **1.6 Service layer state rules.** ← 1.5. AC: the §4.2 rules, enforced with actionable errors;
  `duplicate_of` validation; `invalid` resolution; `resolved_at` maintained; unit tests for the
  transition table.
- **1.7 Secret redaction.** ← 1.4. AC: the §4.4 patterns applied to every free-text field and
  context string before write; `redacted` kinds returned; `PAPERCUTS_REDACT` toggle; table-driven
  tests with positive and negative samples for each pattern.

### Epic 2 — Embeddings
- **2.1 Embedder interface, OpenAI-compatible client, fake, and noop.** ← 0.2. AC: §6.1; doc/query
  prefixes; timeout handling; HTTP client tests against a stub server; dimension mismatch in the
  response raises an error.
- **2.2 Embedding lifecycle.** ← 1.5, 2.1. AC: synchronous embed on report with fallback to stale;
  the stale flag set by workaround addendums; a backfill worker with batching, backoff, and graceful
  stop; tests with fake and failing embedders.
- **2.3 Dimension and model checks, plus `reembed`.** ← 2.2. AC: startup check (§6.4); `reembed`
  with and without `--dims`; integration test that changes the dimension.

### Epic 3 — Search and dedup
- **3.1 Full-text and trigram retrieval.** ← 1.5. AC: queries with every filter; context filter
  matches through addendums; integration tests.
- **3.2 Vector retrieval.** ← 2.2. AC: cosine ranking with filters; rows without an embedding
  skipped; integration tests with the fake embedder.
- **3.3 Hybrid fusion, context preference, and browse mode.** ← 3.1, 3.2. AC: concurrent lists +
  RRF; `match` reasons; `degraded` flag; sorts and opaque cursor for browse mode; unit tests for
  fusion.
- **3.4 Duplicate and regression detection.** ← 3.3. AC: §7.4 rules over both pools (active, and
  recently fixed); `match_kind` on candidates, each including `current_workaround`; configurable
  thresholds and regression window; `confirm_new` usage logged; a fixture corpus test of the
  thresholds, with results recorded in the PR.

### Epic 4 — MCP server
- **4.1 HTTP server and transport.** ← 0.3. AC: stateless streamable HTTP at `/mcp`; origin
  middleware with tests; `/healthz` and `/readyz`; request logging without arguments; graceful
  shutdown.
- **4.2 Read tools: `papercuts_search` and `papercuts_get`.** ← 3.3, 4.1. AC: §8.3 schemas and
  annotations; summary truncation; E2E tests.
- **4.3 Write tools: `papercuts_report`, `papercuts_record_occurrence`, `papercuts_add_addendum`.**
  ← 1.6, 1.7, 3.4, 4.1. AC: §8.3; `possible_duplicates` flow, including regressions; `redacted`
  in responses; `isError` results for rule violations; E2E tests.
- **4.4 State tools: `papercuts_resolve` and `papercuts_reopen`.** ← 1.6, 4.1. AC: §8.3; E2E
  lifecycle test.
- **4.5 Server instructions.** ← 4.1. AC: §8.2 text returned at initialize; a unit test asserts it
  is under 2,000 characters.

### Epic 5 — Skills
- **5.0 Spike: Skills extension support in the Go SDK.** ← none. AC: a short write-up of whether
  the official go-sdk supports SEP-2640 (`skills/list`, `skills/get`) and its protocol revision,
  and which §8.4 fallback to use if not. Verified against Claude Code.
- **5.1 Author skill content.** ← 4.2–4.4 (the tool names must be final). AC: the four `SKILL.md`
  files with frontmatter, including the §8.4 filing bar and never-log list, and the context-keys
  reference; each reviewed by running a real agent session against a local server.
- **5.2 Expose skills as prompts.** ← 5.1. AC: prompts with optional arguments, rendered with
  templates; E2E `prompts/list` and `prompts/get`.
- **5.3 Expose skills through the Skills extension and resources.** ← 5.0, 5.1. AC: `skills/list`
  and `skills/get` (or the 5.0 fallback); static `skill://<name>/SKILL.md` resources and the
  context-keys resource readable through `resources/read`; E2E tests; the skills appear in
  Claude Code.

### Epic 6 — Packaging and docs
- **6.1 Dockerfile.** ← 0.3. AC: §10 image; non-root; `HEALTHCHECK`; under 30 MB.
- **6.2 docker-compose stack.** ← 6.1, 2.1. AC: §10 services; localhost-only port; `docker compose
  up` gives a working server on a clean machine.
- **6.3 README and client setup.** ← 6.2, 5.x. AC: quickstart, env reference, Claude Code and
  generic client config, a workflow example.
- **6.4 Container smoke test in CI.** ← 6.2. AC: §11 smoke test job.

Suggested order: Epic 0 → 1 → (2 ∥ 4.1) → 3 → 4 → 5 → 6. Epics 2 and 4.1 can run in parallel.

---

## 13. Future phases: requirements only

### v2
- **Authentication and authorization.** Implement the MCP authorization spec (OAuth 2.1 resource
  server) and/or static API keys for simpler deployments. Track per-principal reporter identity.
  Allow safe non-localhost deployment.
- **Multi-tenancy.** Workspaces/projects with isolated papercuts. Possibly non-enumerable public IDs.
- **Duplicate management.** Merge papercuts (moving occurrences and addendums), and find duplicates
  among existing papercuts in bulk.
- **Corrections and redaction.** Let a privileged operator correct or redact existing content
  (for example, a secret the v1 patterns missed) while keeping an audit trail.
- **Impact ranking by breadth.** Browse sorts on distinct sessions, distinct repos, and distinct
  days, alongside raw `occurrence_count`, so a single looping agent can't inflate a papercut. The
  data already exists in addendum contexts (`session_id`, `repo_name`).
- **Fix verification.** A derived stage for fixed papercuts (for example `verifying` → `verified`,
  or `regressed`) based on how much activity has passed since the fix without a recurrence.
- **GitHub integration.** Create an issue from a papercut, and resolve papercuts automatically when
  the linked PR merges.
- **Agent-client packaging.** A Claude Code plugin and equivalents for other clients, including:
  - A **failure-time hook** (`PostToolUseFailure`, `http` or `mcp_tool` type) that searches with the
    error text and returns a one-line known workaround as `additionalContext`: workaround mode at
    the moment of failure, at near-zero token cost.
  - A **SessionStart** hook (a `command` or `http` hook, since `mcp_tool` hooks don't run on
    SessionStart at launch) that runs the workaround check for the current repo.
  - Hooks must only **retrieve**. They must not record failures automatically: prior art shows
    that auto-capture floods the store with noise (§15).
- **Observability.** OpenTelemetry traces and metrics, plus usage analytics (top papercuts, time to
  resolution).

### Later / under consideration
- A web UI for browsing and triage.
- MCP resource subscriptions or notifications when papercuts matching a context change.
- LLM-assisted clustering and summarization of related papercuts.
- Retention and archival policies. Export and import.
- Rate limiting and quotas (once there are remote, multi-user deployments).

---

## 14. Resolved questions

These were open in the first draft. Answers are informed by the prior-art review (§15).

1. **`severity` field: keep it.** Every comparable papercuts tool has a three-level field. Levels
   are defined by consequence (§4.1).
2. **Soft-block dedup (D7): keep it.** It also covers regressions now, and candidates include their
   `current_workaround`. The papercut plugin's rule of "never dedup before logging" exists only
   because it can't group different wordings; our occurrence addendums keep the repetition signal
   that rule protects. `confirm_new` usage is logged to tune thresholds.
3. **Integer IDs (D10): keep them.** Prior art uses content-hash IDs only because file-based logs
   merge across git branches, which a central database doesn't need.
4. **Full-text configuration: `simple`** (D11).
5. **Notes on resolved papercuts: keep allowing them.**

---

## 15. Prior art

No papercuts **MCP server** existed at the time of writing. Existing tools are CLIs, skills, or
Claude Code plugins that write to a local, per-repo or per-machine file. What this design takes
from them:

| Prior art | What we took |
|-----------|--------------|
| [treygoff24/papercuts](https://github.com/treygoff24/papercuts) (Rust CLI, append-only JSONL) | Append-only model; three-level severity; `evidence` (command, exit code, capped stderr); "file it and keep going". |
| [BigCactusLabs/blotter](https://github.com/BigCactusLabs/blotter) (fork of the above) | `invalid` resolution; `fix.kind` (from its promotion types); write-time redaction; checking for recurrence after a fix. It also removed its Claude Code hook in 1.0, which is why v2 hooks only retrieve. |
| StartupBros [papercut plugin](https://github.com/StartupBros-com/hov-stack/tree/main/plugins/papercut) (hook + CLI) | Ranking by distinct sessions (v2); `regressed` and verification stages (v2); a one-line hint at the moment of failure (v2 hook). Its manual signatures, needed because different wordings never group, are what our semantic dedup replaces. |
| [every-app/open-seo papercuts skill](https://claudeskills.info/skills/every-app/open-seo/papercuts/) and the [nevalang papercut skill](https://tessl.io/registry/skills/github/nevalang/neva/papercut) | The two-question filing bar and never-log list (§8.4). |
| [mem0](https://docs.mem0.ai/core-concepts/memory-operations/add), [MCP memory server](https://github.com/modelcontextprotocol/servers/tree/main/src/memory), [Basic Memory](https://github.com/basicmachines-co/basic-memory), [beads](https://github.com/steveyegge/beads) | Add-only memory beats update-in-place; hybrid full-text + vector search; `duplicates` / `supersedes` links (our `duplicate_of`). |
| [MCP Skills extension (SEP-2640)](https://modelcontextprotocol.io/extensions/skills/overview), [Claude Code hooks](https://code.claude.com/docs/en/hooks) and [MCP docs](https://code.claude.com/docs/en/mcp), [Writing tools for agents](https://www.anthropic.com/engineering/writing-tools-for-agents) | Skills delivery (D9); the 4,096-character instructions limit and tool-search keywords (§8.2); namespaced, typed, concise tools with actionable errors (§8.3). |

What this design does that the prior art doesn't:
- **Shared store across repos and machines.** The papercut plugin lists "no team aggregation" as a
  limitation.
- **Semantic dedup.** It solves the wording problem other tools work around with manual signatures.
- **Workaround mode.** Prior art collects a backlog for humans to fix; none feed stored workarounds
  back to agents at task start.
