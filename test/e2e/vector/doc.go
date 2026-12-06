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
// never passes against an embeddings-off instance. The one exception is
// TestEmbedderOutage: the searches it runs while ollama is stopped expect
// degraded ["vector"]. Without PAPERCUTS_E2E_URL every test fails the same
// way.
//
// The tier runs the two mainline scenarios that depend on meaning rather
// than words: TestWorkaroundModeSemantic, whose papercuts-check task query
// shares no word with the papercut it finds first, and
// TestFilingFlowReworded, whose reworded duplicate only the vector signal
// can block.
//
// TestEmbedderOutage stops the instance's ollama with docker compose stop
// (docs/design/mvp.md § 6.3): a search falls back to the word lists and
// carries degraded ["vector"], and reports are created without a vector.
// It starts ollama again, repeats the warm-up, and polls every two seconds,
// for at most 5.5 minutes (the backfill worker's 5-minute backoff cap plus
// one 30 s cycle), until the backfill worker has embedded the papercuts
// reported during the outage; then a paraphrase finds one of them through
// the vector list, and the vector signal blocks a reworded report of the
// other. A cleanup registered before the stop starts ollama again and
// repeats the warm-up, so the tests after it, and a KEEP=1 instance, find
// the embedder up whether it passed or failed. task test:e2e:vector runs
// the tier with go test -timeout 20m, since this test can outlast Go's
// default of 10 minutes.
package vector
