// Package embed turns papercut text into vectors (docs/design/mvp.md § 6).
//
// It defines the Embedder interface and its three implementations: Client,
// the OpenAI-compatible /embeddings client; the noop New returns when
// embeddings are disabled, whose calls fail with ErrDisabled; and Fake, a
// deterministic embedder for tests. It also runs the backfill worker
// (Backfill), which embeds stale rows of the search projection.
package embed
