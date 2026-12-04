package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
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

// ChangeEmbeddingDimension changes the embedding column to vector(dims) in
// one transaction on conn (docs/design/mvp.md § 6.4, reembed --dims): it sets
// embedding, embedding_model, and embedded_version to NULL on every row,
// drops the HNSW index, alters the column, and recreates the index, which is
// fast because the column is empty. When any step fails, nothing changes.
//
// The caller holds the serve key exclusively, so the transaction does not
// take it shared. The index matches the one migration 0002 creates.
func ChangeEmbeddingDimension(ctx context.Context, conn *pgx.Conn, dims int) error {
	// Checked before any change: dims is formatted into the DDL.
	if dims < 1 || dims > migrations.MaxEmbeddingDimensions {
		return fmt.Errorf("embedding dimension must be from 1 to %d, got %d", migrations.MaxEmbeddingDimensions, dims)
	}
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		for _, stmt := range []string{
			"UPDATE papercut_search SET embedding = NULL, embedding_model = NULL, embedded_version = NULL",
			"DROP INDEX search_embedding_idx",
			fmt.Sprintf("ALTER TABLE papercut_search ALTER COLUMN embedding TYPE vector(%d)", dims),
			"CREATE INDEX search_embedding_idx ON papercut_search USING hnsw (embedding vector_cosine_ops)",
		} {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("change the embedding dimension to %d: %w", dims, err)
			}
		}
		return nil
	})
}
