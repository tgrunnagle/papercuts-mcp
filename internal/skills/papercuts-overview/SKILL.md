---
name: papercuts-overview
description: What a papercut is and is not, the two ways to use papercuts (workaround mode and fix mode), which papercuts tool does what, and the no-secrets rule. Read it before your first papercuts tool call in a session.
---

# Papercuts overview

A **papercut** is workflow friction that keeps costing agents time across sessions: a gotcha, a
workaround that has to be rediscovered, a flaky tool, a misleading doc, a command that needs a
non-obvious flag. The papercuts server records them so the next agent applies the known workaround
instead of paying the cost again, and so someone can fix the cause.

## What a papercut is and is not

It is a papercut when **both** hold:

1. Anyone working in the same setup (for example, on a fresh checkout) would hit it, not just you
   in this session.
2. A change to the repo, a tool, the docs, or a skill could remove it.

It is not a papercut:

- your own mistakes (typos, wrong flags you chose, your own lint or test failures)
- flaky failures that passed on retry, unless they happen repeatedly
- sandbox or permission prompts and denials
- anything containing secrets, tokens, or credentials
- the bug or feature that is your task: papercuts are friction in the workflow around the work,
  and product bugs belong in the project's issue tracker

Reports and addendums are permanent: they cannot be edited or deleted. That is why the bar is
strict. The `papercuts-filing` skill says how to apply it.

## Two modes

- **Workaround mode.** You are doing some other task. At the start, check for known papercuts that
  match your repo and your task, and apply their workarounds (the `papercuts-check` skill). When
  you hit friction mid-task, search first, then record an occurrence on the known papercut or
  report a new one, and continue your task (the `papercuts-filing` skill).
- **Fix mode.** The session exists to pay down friction. Find the highest-impact active papercuts,
  plan fixes, link issues and pull requests, and resolve papercuts once the fix merges (the
  `papercuts-fix` skill).

## Tools

| Need | Tool |
|---|---|
| Find papercuts by words (`query`), or browse them by context, state, severity, or recency (no `query`) | `papercuts_search` |
| Read whole papercuts (`ids`): the report, every context, metadata, the addendum history, and the versions and commits it was last seen with | `papercuts_get` |
| Record a new papercut (`title`, `description`, `workaround`, `context`); the server checks it for duplicates first | `papercuts_report` |
| Say you hit a known papercut again (`id`), or that a fixed one came back (`reopen: true`) | `papercuts_record_occurrence` |
| Add a new or better workaround (`kind: "workaround"`), the root cause once you know it (`kind: "root_cause"`, one line), or a note (`kind: "note"`), to a papercut | `papercuts_add_addendum` |
| Change severity, links (`context_patch`), or state: resolve (`active: false` with a `resolution` and `resolution_note`), close noise (`resolution: "invalid"`), reactivate (`active: true`) | `papercuts_update` |

`papercuts_search` works two ways. With a `query` it ranks by relevance and returns one page.
Without one it browses: filter with `context_filter`, `state`, `severity_min`, and the rest, and
order with `sort` (`last_seen`, `occurrences`, `severity`, `created`, or `resolved`). It returns
active papercuts unless you pass `state`. Results are short summaries; call `papercuts_get` for the
full text of the ones that matter.

Papercuts carry a free-form **context**: a JSON object such as
`{"repo_name": "org/repo", "tools": ["docker compose"]}`. Keys use letters, digits, `_`, and `-`,
never dots, so `github.pr_url` in these skills means `{"github": {"pr_url": "…"}}`. The well-known
keys are in the `papercuts://reference/context-keys` resource.

`papercuts_update` is the only tool that overwrites data or hides papercuts from default searches,
so clients usually ask before running it.

## Never include secrets

No secrets, tokens, passwords, API keys, credentials, or private keys go in any field, any context
value, or any search query. The server redacts likely secrets, but redaction is a safety net, not
permission. Describe the problem with a placeholder such as `$GITHUB_TOKEN` instead.

## The other skills

- `papercuts-check`: the task-start check, and what to do when you hit a known papercut.
- `papercuts-filing`: whether to report friction, and how.
- `papercuts-fix`: planning fixes and resolving papercuts.
