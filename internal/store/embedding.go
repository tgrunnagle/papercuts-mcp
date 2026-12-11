package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// StaleRow is a papercut whose embedding is stale (docs/design/mvp.md § 4.6):
// what the backfill worker needs to embed it and write the vector back.
type StaleRow struct {
	PapercutID int64
	// Version is the embedding_version read with the row; the write-back
	// only lands while it is still current.
	Version     int32
	Title       string
	Description string
	// CurrentRootCause is nil when the papercut has none.
	CurrentRootCause *string
	// CurrentWorkaround is nil when the papercut has none.
	CurrentWorkaround *string
}

// StaleRows returns up to limit stale rows with papercut_id greater than
// afterID, in papercut_id order, with the text they embed. A caller that
// passes the last id it was given walks every stale row once, so a row that
// failed or was skipped is not returned again in the same walk. The
// predicate matches search_stale_idx's, so the partial index serves it.
func (s *Store) StaleRows(ctx context.Context, afterID int64, limit int) ([]StaleRow, error) {
	rows, err := s.pool.Query(ctx, staleRowsSQL, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("select stale rows: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StaleRow, error) {
		var sr StaleRow
		err := r.Scan(&sr.PapercutID, &sr.Version, &sr.Title, &sr.Description, &sr.CurrentRootCause, &sr.CurrentWorkaround)
		return sr, err
	})
}

// staleRowsSQL is StaleRows' query.
const staleRowsSQL = `
	SELECT s.papercut_id, s.embedding_version, p.title, p.description, s.current_root_cause, s.current_workaround
	FROM papercut_search s
	JOIN papercuts p ON p.id = s.papercut_id
	WHERE s.embedded_version IS DISTINCT FROM s.embedding_version
	  AND s.papercut_id > $1
	ORDER BY s.papercut_id
	LIMIT $2`

// CountStale returns the number of stale rows.
func (s *Store) CountStale(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM papercut_search
		WHERE embedded_version IS DISTINCT FROM embedding_version`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count stale rows: %w", err)
	}
	return n, nil
}

// MarkOtherModelStale marks stale every row embedded by a model other than
// model (docs/design/mvp.md § 6.4): it sets embedded_version to NULL where
// embedding_model is non-NULL and differs, and keeps the vector until the
// backfill replaces it. It returns the number of rows it marked; a row that
// is stale already is not counted.
//
// With serveLock true the update is a WriteTx, which takes the serve key
// shared first and returns ErrMaintenance while reindex or reembed holds it.
// reembed, which holds the key exclusively itself, passes false.
func (s *Store) MarkOtherModelStale(ctx context.Context, model string, serveLock bool) (int64, error) {
	const update = `
		UPDATE papercut_search SET embedded_version = NULL
		WHERE embedding_model IS NOT NULL AND embedding_model <> $1 AND embedded_version IS NOT NULL`
	return s.markStale(ctx, serveLock, update, model)
}

// MarkAllStale marks every row stale, so the backfill re-embeds it (reembed
// --all). It returns the number of rows it marked. It does not take the
// serve key: only reembed calls it, holding the key exclusively.
func (s *Store) MarkAllStale(ctx context.Context) (int64, error) {
	return s.markStale(ctx, false, `UPDATE papercut_search SET embedded_version = NULL WHERE embedded_version IS NOT NULL`)
}

func (s *Store) markStale(ctx context.Context, serveLock bool, update string, args ...any) (int64, error) {
	if !serveLock {
		tag, err := s.pool.Exec(ctx, update, args...)
		if err != nil {
			return 0, fmt.Errorf("mark rows stale: %w", err)
		}
		return tag.RowsAffected(), nil
	}
	var n int64
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, update, args...)
		if err != nil {
			return fmt.Errorf("mark rows stale: %w", err)
		}
		n = tag.RowsAffected()
		return nil
	})
	return n, err
}

// TryBackfillLock takes the backfill cycle lock (docs/design/mvp.md § 6.3)
// without waiting. On success it returns ok true and release, which ends the
// lock's transaction and frees the lock; the caller must call it. ok false
// means another worker holds the lock.
//
// The lock is a transaction-level advisory lock, in a transaction on a
// pooled connection that runs nothing but the lock call, so it takes no row
// locks, writes nothing, and cannot leak onto the pool. The caller runs its
// other queries elsewhere, never in that transaction.
func (s *Store) TryBackfillLock(ctx context.Context) (release func(context.Context) error, ok bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin backfill lock transaction: %w", err)
	}
	var granted bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", BackfillLockKey).Scan(&granted); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, false, fmt.Errorf("take backfill lock: %w", err)
	}
	if !granted {
		if err := tx.Rollback(ctx); err != nil {
			return nil, false, fmt.Errorf("end backfill lock transaction: %w", err)
		}
		return nil, false, nil
	}
	return func(ctx context.Context) error {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("release backfill lock: %w", err)
		}
		return nil
	}, true, nil
}

// EmbeddingWrite is one row's write-back: the vector of the text read at
// Version, and the model that made it.
type EmbeddingWrite struct {
	PapercutID int64
	Version    int32
	Embedding  []float32
	Model      string
}

// WriteEmbedding stores w's vector in its own short transaction
// (docs/design/mvp.md § 6.3), only while the row's embedding_version is
// still w.Version. It reports whether the row was updated: false means the
// text changed since it was read (a workaround addendum landed), so the row
// stays stale.
//
// With serveLock true the transaction is a WriteTx, whose first statement
// takes the serve key shared; while reindex or reembed holds it, nothing is
// written and ErrMaintenance is returned. reembed, which holds the key
// exclusively itself, passes false.
func (s *Store) WriteEmbedding(ctx context.Context, w EmbeddingWrite, serveLock bool) (bool, error) {
	const update = `
		UPDATE papercut_search
		SET embedding = $3::text::vector, embedded_version = $2, embedding_model = $4
		WHERE papercut_id = $1 AND embedding_version = $2`
	args := []any{w.PapercutID, w.Version, vectorLiteral(w.Embedding), w.Model}
	if !serveLock {
		tag, err := s.pool.Exec(ctx, update, args...)
		if err != nil {
			return false, fmt.Errorf("write embedding of papercut %d: %w", w.PapercutID, err)
		}
		return tag.RowsAffected() == 1, nil
	}
	var written bool
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, update, args...)
		if err != nil {
			return fmt.Errorf("write embedding of papercut %d: %w", w.PapercutID, err)
		}
		written = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return written, nil
}

// vectorLiteral formats v as a pgvector text literal, such as [0.5,-1].
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 12)
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
