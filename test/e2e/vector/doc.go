// Package vector holds the e2e vector tier (build tag e2e_vector): tests that
// need a real embedder, run by task test:e2e:vector against an instance that
// runs the embeddings profile, Ollama serving the pinned model
// (docs/design/mvp.md § 11). The embeddings-off tier, under test/e2e with the
// e2e tag, cannot prove semantic matching, since every search there skips the
// vector list.
//
// Before any test runs, TestMain warms the model up: /readyz checks only the
// database, and the first embed on a CPU can outlast EMBEDDING_TIMEOUT, so it
// repeats a query-mode search until the response carries no degraded, for at
// most two minutes. A test fails, naming task test:e2e:vector, when the
// warm-up never got there or a search still carries degraded, so the tier
// never passes against an embeddings-off instance. Without PAPERCUTS_E2E_URL
// every test fails the same way.
//
// The tier runs the two mainline scenarios that depend on meaning rather
// than words: TestWorkaroundModeSemantic, whose papercuts-check task query
// shares no word with the papercut it finds first, and
// TestFilingFlowReworded, whose reworded duplicate only the vector signal
// can block.
package vector
