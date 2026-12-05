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
// Without PAPERCUTS_E2E_URL every test fails rather than skips, naming its
// task target.
package e2e
