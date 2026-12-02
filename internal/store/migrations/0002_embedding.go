package migrations

import (
	"context"
	"database/sql"
	"fmt"
)

// MaxEmbeddingDimensions is the largest vector pgvector's HNSW index supports
// on the vector type (docs/design/mvp.md § 6.4).
const MaxEmbeddingDimensions = 2000

// embeddingMigration is 0002: the embedding column and its HNSW index, with
// the dimension passed in at registration. It is always registered, so down
// and status work without a dimension; only its up step needs one.
func embeddingMigration(dims int) GoMigration {
	return GoMigration{
		Version: 2,
		Name:    "embedding",
		Up: func(ctx context.Context, tx *sql.Tx) error {
			// Checked before any change: dims is formatted into the DDL.
			if dims < 1 || dims > MaxEmbeddingDimensions {
				return fmt.Errorf("embedding dimension must be from 1 to %d (set EMBEDDING_DIMENSIONS), got %d",
					MaxEmbeddingDimensions, dims)
			}
			return exec(ctx, tx,
				fmt.Sprintf("ALTER TABLE papercut_search ADD COLUMN embedding vector(%d)", dims),
				"CREATE INDEX search_embedding_idx ON papercut_search USING hnsw (embedding vector_cosine_ops)",
			)
		},
		// Discards every vector and marks every row stale; the backfill
		// worker re-embeds them after the next up.
		Down: func(ctx context.Context, tx *sql.Tx) error {
			return exec(ctx, tx,
				"DROP INDEX search_embedding_idx",
				"ALTER TABLE papercut_search DROP COLUMN embedding",
				"UPDATE papercut_search SET embedding_model = NULL, embedded_version = NULL",
			)
		},
	}
}

func exec(ctx context.Context, tx *sql.Tx, stmts ...string) error {
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return err
		}
	}
	return nil
}
