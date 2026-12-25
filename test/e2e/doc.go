// Package e2e holds the default e2e tier (build tag e2e), whose tests drive a
// deployed instance of the server over HTTP (docs/design/mvp.md § 11). They
// differ from the in-process TestE2E* tests in internal/mcpserver, which serve
// the handler on httptest.
//
// Run them with task test:e2e, which deploys a fresh instance with embeddings
// off, sets PAPERCUTS_E2E_URL to its URL, runs the tier, and removes the
// instance. The vector tier, under test/e2e/vector with the e2e_vector tag,
// needs a real embedder and runs with task test:e2e:vector. Both tiers use the
// client in test/e2e/harness: each test writes under repo_name values built
// from the run tag, unique to one run, and resolves every papercut it created
// as invalid when it ends, so a rerun against a kept instance (KEEP=1) meets
// none of an earlier run's papercuts. Tests run sequentially.
//
// Besides the protocol surface and the stack checks, the tier runs one
// mainline scenario per agent workflow, each end to end through MCP calls:
//
//   - TestWorkaroundMode: the papercuts-check task-start check, a repo browse
//     and a task query whose context_prefer boost puts the repo's papercut
//     above its other-repo twin, then papercuts_get for the whole workaround.
//   - TestFilingFlow: papercuts-filing's search, report, and duplicate
//     handling (an occurrence and a workaround on the candidate), an
//     unrelated report, and redaction of a GitHub token, which docker compose
//     logs never shows.
//   - TestFilingFlowRootCause: a report of another symptom of a papercut's
//     root cause, created while the papercut has no root cause recorded and
//     blocked as its duplicate once it has one.
//   - TestFixMode: papercuts-fix's browses, fix links in the metadata
//     context, a fixed resolution, and a duplicate resolution.
//   - TestRegression: a report of a fixed papercut blocked as a regression,
//     and the reopen with papercuts_record_occurrence.
//
// One scenario covers the papercut type:
//
//   - TestBugTracking: a bug and a friction papercut reported in one repo,
//     found together and by each type, in a browse and in a query, and a
//     wrong type corrected with papercuts_update.
//
// Two more scenarios take the shapes real use takes next:
//
//   - TestConcurrentAgents: five agents, each in its own session, report the
//     same friction at once and create one papercut, the other four blocked
//     as its duplicates, then twenty record an occurrence on it at once and
//     every one is counted.
//   - TestCrossRepoLifecycle: a papercut reported in one repo, blocking a
//     report from another, found there through the occurrence and workaround
//     recorded with that repo's context, found by a query for the words of
//     the root cause recorded on it, then closed as wont_fix, which takes
//     it out of the duplicate check's pools, given a duplicate, and
//     reactivated, which puts it back.
//
// Concurrency stays inside one test, through the harness's Concurrently; the
// tests themselves run sequentially.
//
// Where a skill's prompt renders ready-made tool calls, a scenario gets the
// prompt from the instance and runs those exact calls, through the harness's
// rendered-call helper, Client.RenderedCalls.
//
// A report a test expects to be created without confirm_new must stay clear
// of the duplicate check (docs/design/mvp.md § 7.4) against every papercut in
// either pool at that point: it shares at most one non-stop title word with
// each one's text, and its title's trigram similarity to each title is under
// 0.3. With the harness's cleanup, those papercuts are the test's own, and
// checkClear checks the rule before each such report. Every other report is
// either a seed, with confirm_new: true, or one the test expects to be
// blocked as possible_duplicates.
//
// Without PAPERCUTS_E2E_URL every test fails rather than skips, naming its
// task target.
package e2e
