package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// maxDuplicateChain bounds the duplicate_of walk. The service never lets a
// cycle form (docs/design/mvp.md § 4.5), so the bound only turns a corrupt
// row into an error instead of an endless query.
const maxDuplicateChain = 1000

// DuplicateRoot follows duplicate_of from id to the first papercut that is
// not a duplicate (docs/design/mvp.md § 4.5) and returns its id, which is id
// itself when id is not a duplicate. found is false when id does not exist.
// It reads without a lock.
func (s *Store) DuplicateRoot(ctx context.Context, id int64) (root int64, found bool, err error) {
	return duplicateRoot(ctx, s.pool, id)
}

// DuplicateRootTx is DuplicateRoot inside the caller's transaction.
func (s *Store) DuplicateRootTx(ctx context.Context, tx pgx.Tx, id int64) (root int64, found bool, err error) {
	return duplicateRoot(ctx, tx, id)
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func duplicateRoot(ctx context.Context, q queryRower, id int64) (int64, bool, error) {
	var last int64
	var next *int64
	err := q.QueryRow(ctx, `
		WITH RECURSIVE chain (id, dup, depth) AS (
		  SELECT papercut_id, duplicate_of, 0 FROM papercut_metadata WHERE papercut_id = $1
		  UNION ALL
		  SELECT m.papercut_id, m.duplicate_of, c.depth + 1
		  FROM chain c JOIN papercut_metadata m ON m.papercut_id = c.dup
		  WHERE c.depth < $2
		)
		SELECT id, dup FROM chain ORDER BY depth DESC LIMIT 1`, id, maxDuplicateChain).Scan(&last, &next)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("duplicate root of papercut %d: %w", id, err)
	}
	if next != nil {
		return 0, false, fmt.Errorf("duplicate root of papercut %d: duplicate_of does not reach a root within %d steps", id, maxDuplicateChain)
	}
	return last, true, nil
}
