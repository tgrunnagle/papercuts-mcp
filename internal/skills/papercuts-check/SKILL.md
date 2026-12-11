---
name: papercuts-check
description: The task-start check for known papercuts (gotchas, workarounds, flaky tools). Run it before non-trivial work in a repo to apply known workarounds, and use it again when you hit friction mid-task.
---

# Papercuts task-start check

Before non-trivial work, spend two small searches learning what has already cost other agents time.
Neither search alone covers it, so run both and merge the results.

## 1. Repo browse, when you know the repo

Browse the repo's most-hit papercuts. These are the setup gotchas (for example, "the integration
tests need Docker running") that your task's wording would never match. Call `papercuts_search`
with no `query`:

```json
{"context_filter": {"repo_name": "<owner/name>"}, "sort": "occurrences", "limit": 5}
```

`repo_name` is the repo's `owner/name`, such as `tgrunnagle/papercuts-mcp`; take it from the git
remote. Skip this step when there is no repo: an unfiltered browse is mostly noise.

## 2. Task query, when you know the task

Search with the task text plus a few key terms from it: the tools, commands, and paths you expect
to touch. `context_prefer` ranks the repo's papercuts first without excluding the rest, so
papercuts first seen in other repos still show up:

```json
{"query": "<the task, plus key terms>", "context_prefer": {"repo_name": "<owner/name>"}}
```

Leave out `context_prefer` when there is no repo. Keep `query` under 1000 characters: for a long
task, use its first sentence plus the key terms. Keep the default limit, and pass no `sort`: a
query ranks by relevance. When the result says `degraded: ["vector"]`, the server matches words
only, mostly papercuts that contain every word of the query; if a long query finds nothing, retry
once with two or three key terms.

## 3. Merge, read, apply

- Merge the two result lists by `id`: a papercut can appear in both.
- Read the summaries first. Each has a `current_workaround`, cut to 300 characters
  (`workaround_truncated` says when it was).
- Call `papercuts_get` only on the hits that look relevant to your task, in one call with their
  `ids`.
- Apply the workarounds that fit, before you hit the problem.
- A hit with `fix_pr_url` may be being fixed. Check the PR with
  `gh pr view <fix_pr_url> --json state`:
  - `OPEN`: apply the workaround and do not start another fix; the PR is the fix.
  - `MERGED` or `CLOSED`: tell the user that papercut `<id>` needs resolving (merged) or its PR link
    removing (closed), and treat it as having no fix in flight.

With neither a repo nor a task, skip the check. Do not page through further results (`cursor`) at
task start: the check is meant to cost two small calls.

## When you hit friction later

Search before anything else: call `papercuts_search` with the symptom or error text as the `query`
and the same `context_prefer`.

- **A known papercut, hit again**: call `papercuts_record_occurrence` with its `id`, your `context`
  (at least `repo_name`), and a short `body` if what happened this time adds something. Record one
  every time it costs you time: the occurrence count is how fix planning finds the papercuts that
  matter most.
- **A recurring papercut**: when the summary the occurrence returns is active, has an
  `occurrence_count` of at least 5, and has no open PR behind its `fix_pr_url` (none, or one whose
  PR merged or closed), tell the user its `id` and count, and suggest a fix session with the
  `papercuts-fix` skill. Then continue your task: do not stop to fix it yourself.
- **Its workaround was wrong, or you found a better one**: add it with `papercuts_add_addendum` and
  `kind: "workaround"`.
- **A resolved papercut is back**: call `papercuts_record_occurrence` with `reopen: true`, which
  reactivates it and records the occurrence in one call. Searches return only active papercuts
  unless you pass `state: "any"`.
- **Nothing matches**: if the friction meets the filing bar, report it as the `papercuts-filing`
  skill says.

Then continue your task.
