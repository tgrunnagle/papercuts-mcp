package store

import "errors"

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
