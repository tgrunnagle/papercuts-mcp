package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// checkDimensions is serve's dimension check (docs/design/mvp.md § 6.4): the
// embedding column must have EMBEDDING_DIMENSIONS dimensions. It runs whether
// or not embeddings are enabled, so enabling them later cannot meet a
// mismatch.
func checkDimensions(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) error {
	col, err := store.EmbeddingDimensions(ctx, pool)
	if err != nil {
		return err
	}
	if want := cfg.Embedding.Dimensions; col != want {
		return fmt.Errorf("the embedding column has %d dimensions but %s=%d; stop every server and run `papercuts-mcp reembed --dims %d` to change the column, or set %s=%d",
			col, config.EnvEmbeddingDimensions, want, want, config.EnvEmbeddingDimensions, col)
	}
	return nil
}

// markOtherModelStale is serve's model check (docs/design/mvp.md § 6.4): with
// embeddings enabled, it marks stale the rows embedded by another model, so
// the backfill worker re-embeds them and vectors from two models are never
// compared. It logs one info line when it marked any.
func markOtherModelStale(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, log *slog.Logger) error {
	if !cfg.Embedding.Enabled {
		return nil
	}
	n, err := store.New(pool).MarkOtherModelStale(ctx, cfg.Embedding.Model, true)
	if err != nil {
		return fmt.Errorf("mark rows from another embedding model stale: %w", err)
	}
	if n > 0 {
		log.InfoContext(ctx, "marked rows embedded by another model stale",
			slog.Int64("rows", n), slog.String("model", cfg.Embedding.Model))
	}
	return nil
}
