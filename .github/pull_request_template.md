## Summary

<!-- What this changes and why. Link the issue it closes, if any. -->

## Verification

<!--
AGENTS.md ("Verification") says which tiers a change owes. Check the tiers that
ran locally. A trivial change (Markdown, comments, or non-workflow .github/
metadata only) owes none.
-->

- [ ] lint (`task lint`)
- [ ] unit (`task test`)
- [ ] integration (`task test:integration`)
- [ ] e2e (`task test:e2e`)
- [ ] e2e vector (`task test:e2e:vector`): search, duplicate check, embeddings, or deploy stack changes
- [ ] e2e kind (`task test:e2e:kind`): non-trivial changes
