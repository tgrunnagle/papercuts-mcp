package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Advisory-lock keys (docs/design/mvp.md § 6.4, § 7.4, § 6.3). Every
// advisory lock the module takes uses one of these; no other package
// hard-codes a key. The values spell "pcmcp" in their high bytes, which keeps
// them clear of goose's migration lock key.
const (
	// ServeLockKey is held shared by every running serve (on a dedicated
	// session connection) and by every write transaction (for the length of
	// the transaction), and exclusively by reindex and reembed.
	ServeLockKey int64 = 0x70636d6370000001
	// DuplicateCheckLockKey serializes the duplicate check on report with
	// the create that follows it.
	DuplicateCheckLockKey int64 = 0x70636d6370000002
	// BackfillLockKey lets one backfill worker run a cycle at a time.
	BackfillLockKey int64 = 0x70636d6370000003
)

// ErrMaintenance is returned by a write when reindex or reembed holds the
// serve key exclusively. The write has changed nothing.
var ErrMaintenance = errors.New("the database is under maintenance (reembed or reindex is running)")

// TryServeLockShared takes the serve key shared as a session lock on conn,
// without waiting, as serve does for its lifetime (docs/design/mvp.md § 6.4).
// ok is false when reindex or reembed holds the key exclusively. conn must be
// a dedicated connection outside any pool, which would drop the lock without
// notice when it recycles the connection.
func TryServeLockShared(ctx context.Context, conn *pgx.Conn) (ok bool, err error) {
	return tryLock(ctx, conn, "SELECT pg_try_advisory_lock_shared($1)")
}

// TryServeLockExclusive takes the serve key exclusively as a session lock on
// conn, without waiting, as reindex and reembed do. ok is false when a serve
// holds the key shared, or another reindex or reembed holds it. conn must be
// a dedicated connection outside any pool.
func TryServeLockExclusive(ctx context.Context, conn *pgx.Conn) (ok bool, err error) {
	return tryLock(ctx, conn, "SELECT pg_try_advisory_lock($1)")
}

// UnlockServeLockShared frees the serve key that TryServeLockShared took on
// conn. On a lost connection the server has freed it already, so a failure
// is ignored.
func UnlockServeLockShared(ctx context.Context, conn *pgx.Conn) {
	_, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock_shared($1)", ServeLockKey)
}

// UnlockServeLockExclusive frees the serve key that TryServeLockExclusive
// took on conn. On a lost connection the server has freed it already, so a
// failure is ignored.
func UnlockServeLockExclusive(ctx context.Context, conn *pgx.Conn) {
	_, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", ServeLockKey)
}

func tryLock(ctx context.Context, conn *pgx.Conn, sql string) (bool, error) {
	var granted bool
	if err := conn.QueryRow(ctx, sql, ServeLockKey).Scan(&granted); err != nil {
		return false, fmt.Errorf("take the serve lock: %w", err)
	}
	return granted, nil
}
