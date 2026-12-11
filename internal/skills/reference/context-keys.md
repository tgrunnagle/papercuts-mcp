# Papercuts context keys

A papercut's report, each of its addendums, and its metadata carry a **context**: a JSON object of
key-value data about where and how the papercut was seen. Reports and addendums keep the context
they were written with. The metadata context is editable with `papercuts_update` and its
`context_patch`, and holds links such as `github.issue_url` and `github.pr_url`.

## Rules

The server enforces these:

- A context is a JSON object. Values are strings, numbers, booleans, arrays of scalars, or nested
  objects. `null` is rejected, except in a `context_patch`, where it deletes a key.
- Keys match `^[A-Za-z0-9_-]{1,64}$`. Dots are not allowed, so a dotted name such as
  `github.pr_url` always means nesting: `{"github": {"pr_url": "…"}}`.
- At most five levels of nested objects, and at most 16 KB as compact JSON.
- Likely secrets in string values are redacted. Never put secrets, tokens, or credentials in a
  context anyway.

## Well-known keys

These are conventions, not enforced. Using them makes filters work across agents and sessions.

| Key | Example | Meaning |
|-----|---------|---------|
| `repo_name` | `"tgrunnagle/papercuts-mcp"` | `owner/name` of the repo where the papercut was seen. |
| `branch` | `"main"` | The branch checked out when it was seen. |
| `paths` | `["Makefile", "internal/store"]` | Files and directories involved. |
| `skills` | `["dev:review-pr"]` | Skills in use when the papercut was hit. |
| `tools` | `["go test", "docker compose"]` | CLIs, MCP tools, or commands involved. |
| `mcp_servers` | `["github"]` | MCP servers in use when it was hit. |
| `agent` | `{"name": "claude-code", "model": "claude-opus-5-5"}` | The reporting agent. |
| `os` | `"darwin"` | The operating system. |
| `github.issue_url` | `{"github": {"issue_url": "…"}}` | Issue that tracks the fix (typically in metadata context). |
| `github.pr_url` | `{"github": {"pr_url": "…"}}` | PR that fixes it, in metadata context. Set when the fixing PR opens: while the papercut is active, search results show it as `fix_pr_url`, a fix in flight. Delete it with `{"github": {"pr_url": null}}` if the PR closes unmerged. |
| `session_id` | `"7f3c…"` | The agent session's ID, so distinct sessions can be counted. |
| `evidence` | `{"cmd": "go test ./...", "exit_code": 1, "error_excerpt": "…"}` | What actually failed. Keep `error_excerpt` under about 4 KB. Secrets in it are redacted. |
| `fix.kind` | `{"fix": {"kind": "test"}}` | In metadata context when resolving as `fixed`: what kind of change removed the papercut (`doc` \| `skill` \| `guard` \| `test` \| `tool` \| `process` \| `code`). |
| `related` | `[41, 57]` | Ids of papercuts that overlap this one without being duplicates, in a report or addendum context. Always JSON integers, never strings: `"42"` does not match `42`. `context_filter: {"related": [42]}` finds the papercuts that point at 42. |
| `versions` | `{"gh": "2.80.0", "claude-code": "2.1.337"}` | The version of each tool, plugin, or client the papercut involves, as a string, in a report or occurrence context. A CLI's key is its command name, a plugin's key is its name, and the agent client's key is its `agent.name`, each lowercased with every character outside `a-z0-9_-` replaced by `-` (`docker compose` becomes `docker-compose`). `papercuts_get` returns the latest version per key as `recorded_versions`. |
| `commit` | `"5ccaf3247176aec103f6271fcf12c0da3c3024a9"` | The full SHA of `HEAD` in `repo_name` when the papercut was seen. Always set it together with `repo_name`. `papercuts_get` returns the latest per `repo_name` as `recorded_commits`. |

## Filtering

A `context_filter` in `papercuts_search` matches a papercut when its report's context, any of its
addendums' contexts, or its metadata context contains the filter object (JSON containment). Arrays
match by inclusion: `{"skills": ["x"]}` matches any context whose `skills` array includes `"x"`.
So a papercut first reported in repo A and later seen in repo B, through an occurrence with
`repo_name` B, is found by filtering on either repo.

`context_prefer` uses the same match to rank papercuts first without excluding the others.
