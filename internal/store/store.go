package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store runs the record, metadata, and projection queries over a pool.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a Store over pool. The caller owns the pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// WriteTx runs fn in a write transaction and commits it when fn returns nil.
//
// The transaction is begun at READ COMMITTED whatever the server or role
// default is: the locked re-reads that writers make are only correct at that
// level, because under REPEATABLE READ the snapshot is taken before the lock
// wait. Its first statement takes the serve key shared for the length of the
// transaction (docs/design/mvp.md § 6.4, "Closing the gap"). When reindex or
// reembed holds the key exclusively, WriteTx rolls back without waiting and
// returns ErrMaintenance; fn is not called.
//
// When fn returns an error the transaction is rolled back and the error is
// returned unchanged.
func (s *Store) WriteTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	// Unconditional, so a panic in fn also ends the transaction and frees its
	// locks; after a commit, Rollback is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var granted bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock_shared($1)", ServeLockKey).Scan(&granted); err != nil {
		return err
	}
	if !granted {
		return ErrMaintenance
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ErrNotFound is returned by a write that names a papercut that does not
// exist.
var ErrNotFound = errors.New("papercut not found")
