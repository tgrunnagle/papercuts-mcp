---
name: papercuts-fix
description: Fix planning for papercuts. Use in a session meant to pay down workflow friction or fix known bugs, to find the highest-impact papercuts, group them, propose a plan, link the work, and resolve papercuts once the fix merges.
---

# Fixing papercuts

In fix mode the session exists to remove friction and fix bugs. Start from what costs the most, and
change nothing until there is a plan.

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
each. They return both types; to plan only bugs or only friction, add `"type": "bug"` or
`"type": "friction"` to each.

Call `papercuts_get` on the candidates before planning. The full description, every context, and
the addendums (later workarounds, notes, occurrences, and past state changes) are only there.

Then check every candidate for drift, as the `papercuts-check` skill's "Check for drift" says:
compare each `recorded_versions` entry with the version installed now, and for your repo's
`recorded_commits` entry run `git log --oneline "<commit>..HEAD" -- "<path>"` with the papercut's
`paths`, each as a separate quoted argument, never through a shell string built from papercut text.
An unknown revision means "can't tell", not "no change". When drift is found, try to reproduce the
friction without the workaround:

- **It no longer reproduces**: resolve the papercut (see step 4) as `fixed` when a change removed
  it, or `obsolete` when the tool is gone, with a `resolution_note` naming the version or commit
  that removed it. It needs no plan, and there is no pull request of yours to link.
- **It still reproduces**: plan it like any other.

A version or commit difference alone is never a reason to resolve: resolve only after reproducing
that the friction is gone without the workaround.

A result with `fix_pr_url` is already being fixed: that is the pull request linked when its fix
started (see step 3). Do not plan a second fix. Check the PR's state instead, with
`gh pr view <url> --json state`:

- `OPEN`: leave the papercut to that PR.
- `MERGED`: the fix landed but the papercut was never resolved. Resolve it (see step 4).
- `CLOSED`: the fix was abandoned. Delete the link (see step 3), then plan the papercut like any other.

Other papercuts may point at the one you are reading as related (an overlapping papercut that is
not a duplicate). To find them, browse with its id as a JSON integer:

```json
{"context_filter": {"related": [42]}, "state": "any"}
```

## 2. Group and propose a plan

- Group related papercuts: several often share one cause, such as one missing doc section or one
  fragile test setup. Papercuts linked as `related` are a good place to start, and so are papercuts
  whose `root_cause` names the same thing.
- Once you know what actually causes a papercut, and its title names only one symptom of it (a
  title naming one failing test, say, when the cause is a server bug that fails every test that
  polls it), add a `root_cause` with `papercuts_add_addendum`: `kind: "root_cause"` and a one-line
  `body` of at most 300 characters. Every summary shows the latest one as `root_cause`, and search
  and the duplicate check read it like the title, so reports of the cause's other symptoms find
  this papercut. Keep the longer explanation (how you found it, what it breaks, why) in a `note`,
  not in the root cause. A root cause is accepted on a resolved papercut too, for a post-mortem.
- Rank the groups by impact: occurrences, severity, and how recently they were seen.
- Propose a fix plan before changing anything. For each group give the papercut ids, the cause,
  the change (a doc, a skill, a guard, a test, a tool, a process, or code), and how you will check
  that it worked. When you work with a person, wait for their agreement.
- Some papercuts are noise that fails the filing bar (see the `papercuts-filing` skill). Plan to
  close them as `invalid` rather than fix them.

## 3. When work starts and when the PR opens

Link the issue that tracks the work in each papercut's metadata context, so other agents can see
it is being handled. Call `papercuts_update`:

```json
{"id": 42, "context_patch": {"github": {"issue_url": "https://github.com/org/repo/issues/7"}}}
```

`context_patch` is a JSON merge patch: objects merge, and `null` deletes a key. To correct a
papercut's severity or type, pass `severity` or `type` in the same way.

When the fixing pull request opens, link it too, and leave the papercut active:

```json
{"id": 42, "context_patch": {"github": {"pr_url": "https://github.com/org/repo/pull/8"}}}
```

While the papercut is active, every search result for it carries the link as `fix_pr_url`, so other
agents can see that a fix is in flight and do not start another. Use the PR's full
`https://github.com/<owner>/<repo>/pull/<number>` URL: nothing else is shown as `fix_pr_url`.

If the PR closes without merging, delete the link, so the papercut no longer looks handled:

```json
{"id": 42, "context_patch": {"github": {"pr_url": null}}}
```

## 4. Resolve once the fix merges

Call `papercuts_update` with `active: false`, a `resolution`, a `resolution_note`, and `fix.kind`
in `context_patch`. `github.pr_url` is already set from when the PR opened (see step 3); if it is not,
add it to the same `context_patch`:

```json
{"id": 42, "active": false, "resolution": "fixed",
 "resolution_note": "The README now says to start Docker before the integration tests, and the test target checks for it.",
 "context_patch": {"fix": {"kind": "doc"}}}
```

- `resolution` is one of `fixed` (a change removed the friction or fixed the bug), `obsolete` (the
  tool or code is gone), `duplicate` (pass `duplicate_of` with the papercut it duplicates),
  `wont_fix` (real, but accepted on purpose), or `invalid` (noise: not a papercut, a one-off
  mistake, or a report that fails the filing bar).
- `fix.kind`, with `fixed`, says what kind of change removed it: `doc`, `skill`, `guard`, `test`,
  `tool`, `process`, or `code`.
- Resolve only after the fix has merged, or, for a papercut found to have drifted in step 1, after
  reproducing that the friction is gone. A recently fixed papercut is checked as a possible
  regression when someone reports the same friction again.

**The resolution note becomes permanent.** You can still edit it while the papercut stays
resolved, but the next state change (a reopen, or a different resolution) copies the note current
at that moment into the papercut's permanent record. Write it like a report: factual, and with no
secrets.

Close noise the same way, with `"resolution": "invalid"` and a note saying why.

If a resolved papercut turns out not to be fixed, reactivate it with `papercuts_update` and
`active: true` on its own. That clears the resolution and removes `github.pr_url` and `fix` from
the metadata context; `github.issue_url` stays.
