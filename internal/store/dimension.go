package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrNoEmbeddingColumn is returned by EmbeddingDimensions when
// papercut_search has no embedding column: migration 0002 is not applied.
var ErrNoEmbeddingColumn = errors.New("papercut_search has no embedding column; run `papercuts-mcp migrate up` first")

// EmbeddingDimensions returns the dimension of the embedding column, the N of
// its vector(N) type (docs/design/mvp.md § 6.4). q is a pool, a connection, or
// a transaction.
func EmbeddingDimensions(ctx context.Context, q queryRower) (int, error) {
	// pgvector stores a vector column's dimension as its type modifier.
	var dims int
	err := q.QueryRow(ctx, `
		SELECT atttypmod FROM pg_attribute
		WHERE attrelid = 'papercut_search'::regclass AND attname = 'embedding' AND NOT attisdropped`).Scan(&dims)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoEmbeddingColumn
	}
	if err != nil {
		return 0, fmt.Errorf("read the embedding column's dimension: %w", err)
	}
	return dims, nil
}
