// Package e2e holds the end-to-end tests (build tag e2e), which drive a
// deployed instance of the server over HTTP (docs/design/mvp.md § 11). They
// differ from the in-process TestE2E* tests in internal/mcpserver, which serve
// the handler on httptest.
//
// Run them with task test:e2e, which deploys a fresh instance, sets
// PAPERCUTS_E2E_URL to its URL, runs the suite, and removes the instance.
// Without PAPERCUTS_E2E_URL every test fails rather than skips.
package e2e
