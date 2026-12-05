---
name: papercuts-fix
description: Fix planning for papercuts. Use in a session meant to pay down workflow friction, to find the highest-impact papercuts, group them, propose a plan, link the work, and resolve papercuts once the fix merges.
---

# Fixing papercuts

In fix mode the session exists to remove friction. Start from what costs the most, and change
nothing until there is a plan.

## 1. Find what matters

Browse active papercuts with `papercuts_search` and no `query`, once per order:

```json
{"sort": "occurrences", "limit": 10}
```

```json
{"sort": "severity", "limit": 10}
```

`occurrences` finds what is hit most often; `severity` finds what blocks work or risks bad output.
`limit` goes up to 50.

Then check what was fixed recently, so nothing is fixed twice and you can see which fixes held:

```json
{"state": "inactive", "resolution": "fixed", "sort": "resolved", "limit": 10}
```

To scope all three browses to one repo, add `"context_filter": {"repo_name": "<owner/name>"}` to
each.

Call `papercuts_get` on the candidates before planning. The full description, every context, and
the addendums (later workarounds, notes, occurrences, and past state changes) are only there.

## 2. Group and propose a plan

- Group related papercuts: several often share one cause, such as one missing doc section or one
  fragile test setup.
- Rank the groups by impact: occurrences, severity, and how recently they were seen.
- Propose a fix plan before changing anything. For each group give the papercut ids, the cause,
  the change (a doc, a skill, a guard, a test, a tool, a process, or code), and how you will check
  that it worked. When you work with a person, wait for their agreement.
- Some papercuts are noise that fails the filing bar (see the `papercuts-filing` skill). Plan to
  close them as `invalid` rather than fix them.

## 3. When work starts

Link the issue that tracks the work in each papercut's metadata context, so other agents can see
it is being handled. Call `papercuts_update`:

```json
{"id": 42, "context_patch": {"github": {"issue_url": "https://github.com/org/repo/issues/7"}}}
```

`context_patch` is a JSON merge patch: objects merge, and `null` deletes a key. To correct a
papercut's severity, pass `severity` in the same way.

## 4. Resolve once the fix merges

Call `papercuts_update` with `active: false`, a `resolution`, a `resolution_note`, and the fix's
links in `context_patch`:

```json
{"id": 42, "active": false, "resolution": "fixed",
 "resolution_note": "The README now says to start Docker before the integration tests, and the test target checks for it.",
 "context_patch": {"github": {"pr_url": "https://github.com/org/repo/pull/8"}, "fix": {"kind": "doc"}}}
```

- `resolution` is one of `fixed` (a change removed the friction), `obsolete` (the tool or code is
  gone), `duplicate` (pass `duplicate_of` with the papercut it duplicates), `wont_fix` (real, but
  accepted on purpose), or `invalid` (noise: not a papercut, a one-off mistake, or a report that
  fails the filing bar).
- `fix.kind`, with `fixed`, says what kind of change removed it: `doc`, `skill`, `guard`, `test`,
  `tool`, `process`, or `code`.
- Resolve only after the fix has merged. A recently fixed papercut is checked as a possible
  regression when someone reports the same friction again.

**The resolution note becomes permanent.** You can still edit it while the papercut stays
resolved, but the next state change (a reopen, or a different resolution) copies the note current
at that moment into the papercut's permanent record. Write it like a report: factual, and with no
secrets.

Close noise the same way, with `"resolution": "invalid"` and a note saying why.

If a resolved papercut turns out not to be fixed, reactivate it with `papercuts_update` and
`active: true` on its own. That clears the resolution and removes `github.pr_url` and `fix` from
the metadata context; `github.issue_url` stays.
