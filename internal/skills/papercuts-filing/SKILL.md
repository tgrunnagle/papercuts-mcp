---
name: papercuts-filing
description: When and how to report a papercut. Use when friction cost you time or you found a bug outside your task, to check it against the filing bar, search first, record an occurrence on a known papercut or write a new report, and get back to your task.
---

# Filing papercuts

Reports and addendums are permanent: they cannot be edited or deleted. The filing bar below is the
main defense against noise, so hold to it.

## The filing bar

Report only when **both** are true:

1. Anyone working in the same setup (for example, on a fresh checkout) would hit it, not just you
   in this session.
2. A change to the repo, a tool, the docs, or a skill could remove it.

Never report:

- your own mistakes (typos, wrong flags you chose, your own lint or test failures)
- flaky failures that passed on retry, unless they happen repeatedly
- sandbox or permission prompts and denials
- anything containing secrets, tokens, or credentials
- the bug that is your task
- a bug that your own unmerged change introduced
- a security vulnerability: report it through the project's private channel. Reports are
  permanent, and redaction does not catch the details of a vulnerability

A bug must meet both conditions too, like any other papercut.

## 1. Search first

Most problems have been seen before. Before reporting, call `papercuts_search` with the symptom or
error text as the `query`, preferring your repo:

```json
{"query": "<symptom or error text>", "context_prefer": {"repo_name": "<owner/name>"}}
```

Use the distinctive words of the error, not a sentence: when the result says
`degraded: ["vector"]`, the server matches words only, mostly papercuts that contain every word of
the query.

A result's `root_cause`, when it has one, is what actually causes that papercut. When it matches
your problem, it is the same papercut, even when its title is about another symptom: the title
records how the first agent hit it, and the root cause was added once the cause was known.

If a result is the same problem, do not report it. Call `papercuts_record_occurrence` with its
`id`, your `context` (with `repo_name`, `commit`, and `versions`, as in step 2), and a `body` if
what you saw adds something. If you found a better
workaround, also add it with `papercuts_add_addendum` and `kind: "workaround"`; for anything else
worth keeping, use `kind: "note"`.

## 2. Write the report

Call `papercuts_report` with:

- **`title`**: short and specific, phrased as the symptom someone would search for, not its cause
  or your fix. Good: "`go test ./...` hangs when Docker is not running". Bad: "Docker problem",
  "Fixed the test hang".
- **`type`**: what the papercut records.
  - `bug` is software that does not do what it is meant to do, whoever ships it: this repo, a
    dependency, or a tool. Example: "`export --format csv` drops the last row when the file has no
    trailing newline".
  - `friction` (the default) is any other problem in the workflow around the work: a misleading
    doc, a setup trap, a flaky test, a command that needs a non-obvious flag. Example: "the
    integration tests fail with a socket error when Docker is not running".
- **`description`**: what happens, when it happens (the command and the conditions), and why, if
  you know. Quote the exact error, trimmed to the lines that matter.
- **`workaround`**: what got you past it, as steps the next agent can follow without your
  session's history. Leave it out if you have none; one can be added later.
- **`severity`**, by consequence: `low` is a minor detour; `medium` (the default) costs real time
  or needs a non-obvious workaround; `high` blocks the task, or risks bad output, without the
  workaround. For a bug, measure the consequence for whoever hits the bug, not the time it cost
  you.
- **`context`**: where it happened. Fill in what you know:
  - `repo_name` (`owner/name`), `branch`, `paths`, `tools`, `skills`, `mcp_servers`, `os`
  - `commit`: the full SHA of `HEAD` in that repo (`git rev-parse HEAD`). Always set it together
    with `repo_name`, and leave both out when there is no repo.
  - `versions`: the version of every tool, plugin, or client the papercut involves, each as a
    string, such as `{"gh": "2.80.0", "claude-code": "2.1.337"}`. A CLI's key is its command
    name, a plugin's key is its name, and your client's key is your `agent.name`, each lowercased
    with every character outside `a-z0-9_-` replaced by `-`: `docker compose` becomes
    `docker-compose`. Later agents compare these with their own versions to tell whether the
    papercut may already be fixed.
  - `agent`, such as `{"name": "claude-code", "model": "<model id>"}`
  - `session_id`: your agent session's ID, if you know it
  - `evidence`: what actually failed, as
    `{"cmd": "go test ./...", "exit_code": 1, "error_excerpt": "…"}`, with `error_excerpt` under
    about 4 KB
  - `related`: the ids of existing papercuts that overlap this one without being the same problem
    (seen in your search, or among the `candidates` of a `possible_duplicates` result), as JSON
    integers: `[41, 57]`, never `["41", "57"]`, which filters do not match

  Keys use letters, digits, `_`, and `-` (no dots). The `papercuts://reference/context-keys`
  resource lists every well-known key.

No secrets, tokens, or credentials in any field or context value. Use a placeholder such as
`$GITHUB_TOKEN` instead.

No report, addendum, or occurrence `body` may describe a security vulnerability either, even when it
turns out to be the cause of a known papercut. It goes through the project's private channel.

When the project already tracks the bug in an issue, link it once the report is created, with
`papercuts_update`:

```json
{"id": 42, "context_patch": {"github": {"issue_url": "https://github.com/org/repo/issues/7"}}}
```

## 3. Handle `possible_duplicates`

The server checks every report against existing papercuts before it creates anything. When it
finds likely matches it creates nothing and returns `status: "possible_duplicates"` with up to five
`candidates`, each with a `match_kind` and its `current_workaround`, plus `next_steps`. Read the
candidates, then:

- **`match_kind: "duplicate"`**, an active papercut, and it is the same problem (judge by its
  `root_cause` too, as in step 1): call
  `papercuts_record_occurrence` on it and apply its workaround. If you learned something new, add
  a `workaround` or `note` with `papercuts_add_addendum`.
- **`match_kind: "regression"`**, a recently fixed papercut, and it is the same problem: the fix
  did not hold. Call `papercuts_record_occurrence` with `reopen: true` and a `body` saying what you
  saw. That reactivates it and records the occurrence in one call.
- **The same problem under the other type**: the check ignores `type`, so a candidate can be your
  problem filed as `friction` when you reported a `bug`, or the reverse. It is still the same
  papercut: record the occurrence as above. When its type is wrong, correct it with
  `papercuts_update`: `{"id": 41, "type": "bug"}`.
- **No real match**: the candidates are a different problem. Call `papercuts_report` again with the
  same fields and `confirm_new: true`.

## 4. Link papercuts that already exist

To mark two existing papercuts as related, add a `note` to one of them whose `context` names the
other, again as a JSON integer:

```json
{"id": 41, "kind": "note", "body": "Overlaps 57: both come from the stale lockfile.", "context": {"related": [57]}}
```

Searching with `context_filter: {"related": [57]}` then finds papercut 41. The link is one-way: 57
does not match `{"related": [41]}` unless it gets a note of its own.

## 5. Continue the original task

After reporting or recording an occurrence, go back to what you were doing. Do not stop to fix the
papercut unless the session exists to fix papercuts (the `papercuts-fix` skill).
