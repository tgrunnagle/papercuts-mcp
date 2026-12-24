//go:build integration

package store_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

func TestOccurrenceUpdatesProjection(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "occurrences", nil).Papercut.ID

	before := projection(t, pool, id)
	a := appendAddendum(t, s, id, papercuts.AddendumOccurrence, nil)
	after := projection(t, pool, id)
	if after.OccurrenceCount != before.OccurrenceCount+1 {
		t.Errorf("occurrence_count %d -> %d, want +1", before.OccurrenceCount, after.OccurrenceCount)
	}
	var lastSeen time.Time
	if err := pool.QueryRow(ctx, "SELECT last_seen_at FROM papercut_search WHERE papercut_id = $1", id).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if !lastSeen.Equal(a.CreatedAt) {
		t.Errorf("last_seen_at = %v, want the occurrence's created_at %v", lastSeen, a.CreatedAt)
	}

	// An occurrence whose transaction started before a later-committed one
	// has an earlier created_at; last_seen_at must not move back to it.
	started, release := make(chan struct{}), make(chan struct{})
	errc := make(chan error, 1)
	go func() {
		errc <- s.WriteTx(ctx, func(tx pgx.Tx) error {
			// now() is fixed at the transaction's first statement.
			if _, err := tx.Exec(ctx, "SELECT now()"); err != nil {
				return err
			}
			close(started)
			<-release
			_, err := s.AppendAddendum(ctx, tx, store.NewAddendum{PapercutID: id, Kind: papercuts.AddendumOccurrence})
			return err
		})
	}()
	<-started
	time.Sleep(20 * time.Millisecond)
	later := appendAddendum(t, s, id, papercuts.AddendumOccurrence, nil)
	close(release)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	// The delayed occurrence is inserted after the later one, so its id is
	// higher.
	var delayed time.Time
	if err := pool.QueryRow(ctx, "SELECT created_at FROM addendums WHERE papercut_id = $1 AND id > $2", id, later.ID).
		Scan(&delayed); err != nil {
		t.Fatal(err)
	}
	if !delayed.Before(later.CreatedAt) {
		t.Fatalf("test setup: the delayed occurrence's created_at %v is not before %v", delayed, later.CreatedAt)
	}
	final := projection(t, pool, id)
	if err := pool.QueryRow(ctx, "SELECT last_seen_at FROM papercut_search WHERE papercut_id = $1", id).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if !lastSeen.Equal(later.CreatedAt) {
		t.Errorf("last_seen_at = %v, want %v (it moved backwards)", lastSeen, later.CreatedAt)
	}
	if final.OccurrenceCount != 4 {
		t.Errorf("occurrence_count = %d, want 4", final.OccurrenceCount)
	}
}

func TestWorkaroundMarksStale(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "workaround", new("old way")).Papercut.ID
	// As if the backfill worker had embedded the row.
	exec(t, pool, "UPDATE papercut_search SET embedded_version = embedding_version, embedding_model = 'm' WHERE papercut_id = $1", id)
	before := projection(t, pool, id)

	appendAddendum(t, s, id, papercuts.AddendumWorkaround, new("use the zygomorphic flag"))
	after := projection(t, pool, id)
	if after.CurrentWorkaround == nil || *after.CurrentWorkaround != "use the zygomorphic flag" {
		t.Errorf("current_workaround = %v", after.CurrentWorkaround)
	}
	if after.EmbeddingVersion != before.EmbeddingVersion+1 {
		t.Errorf("embedding_version %d -> %d, want +1", before.EmbeddingVersion, after.EmbeddingVersion)
	}
	if after.EmbeddedVersion == nil || *after.EmbeddedVersion == after.EmbeddingVersion {
		t.Errorf("row is not stale: embedded_version %v, embedding_version %d", after.EmbeddedVersion, after.EmbeddingVersion)
	}
	if n := count(t, pool, `SELECT count(*) FROM papercut_search
		WHERE papercut_id = $1 AND search_tsv @@ to_tsquery('simple', 'zygomorphic')`, id); n != 1 {
		t.Error("search_tsv does not match the new workaround")
	}
}

// TestRootCauseMarksStale covers #73 AC1.6 on the write path: a root_cause
// addendum sets current_root_cause to the highest-id root_cause body, puts it
// in search_tsv at weight A, and raises embedding_version by 1, so the row
// is stale; StaleRows then returns it with the root cause.
func TestRootCauseMarksStale(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "test_multiple_episodes_with_reset fails", new("rerun it")).Papercut.ID
	exec(t, pool, "UPDATE papercut_search SET embedded_version = embedding_version, embedding_model = 'm' WHERE papercut_id = $1", id)
	before := projection(t, pool, id)

	appendAddendum(t, s, id, papercuts.AddendumRootCause, new("a race in the reset handler"))
	appendAddendum(t, s, id, papercuts.AddendumRootCause, new("the state endpoint returns NaN"))
	after := projection(t, pool, id)
	if after.CurrentRootCause == nil || *after.CurrentRootCause != "the state endpoint returns NaN" {
		t.Errorf("current_root_cause = %v, want the higher id's body", after.CurrentRootCause)
	}
	if after.CurrentWorkaround == nil || *after.CurrentWorkaround != "rerun it" {
		t.Errorf("current_workaround = %v, want it kept", after.CurrentWorkaround)
	}
	if after.EmbeddingVersion != before.EmbeddingVersion+2 {
		t.Errorf("embedding_version %d -> %d after two root causes, want +2", before.EmbeddingVersion, after.EmbeddingVersion)
	}
	if after.EmbeddedVersion == nil || *after.EmbeddedVersion == after.EmbeddingVersion {
		t.Errorf("row is not stale: embedded_version %v, embedding_version %d", after.EmbeddedVersion, after.EmbeddingVersion)
	}
	// The current root cause is at weight A; the superseded one is gone, as
	// root_cause bodies are not in the weight-D part.
	if n := count(t, pool, `SELECT count(*) FROM papercut_search
		WHERE papercut_id = $1 AND search_tsv @@ to_tsquery('simple', 'nan:A & endpoint:A')`, id); n != 1 {
		t.Errorf("search_tsv %s does not hold the root cause at weight A", after.SearchTSV)
	}
	if n := count(t, pool, `SELECT count(*) FROM papercut_search
		WHERE papercut_id = $1 AND search_tsv @@ to_tsquery('simple', 'handler')`, id); n != 0 {
		t.Errorf("search_tsv %s still holds the superseded root cause", after.SearchTSV)
	}

	rows, err := s.StaleRows(ctx, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].PapercutID != id || rows[0].Version != int32(after.EmbeddingVersion) {
		t.Fatalf("StaleRows = %+v, %v; want papercut %d at version %d", rows, err, id, after.EmbeddingVersion)
	}
	if rc := rows[0].CurrentRootCause; rc == nil || *rc != "the state endpoint returns NaN" {
		t.Errorf("stale row root cause = %v, want the current root cause", rc)
	}

	// A later note keeps the root cause in search_tsv and does not mark the
	// row stale again.
	appendAddendum(t, s, id, papercuts.AddendumNote, new("seen in CI"))
	note := projection(t, pool, id)
	if note.EmbeddingVersion != after.EmbeddingVersion || note.CurrentRootCause == nil {
		t.Errorf("after a note: embedding_version %d -> %d, current_root_cause %v; want unchanged",
			after.EmbeddingVersion, note.EmbeddingVersion, note.CurrentRootCause)
	}
	if n := count(t, pool, `SELECT count(*) FROM papercut_search
		WHERE papercut_id = $1 AND search_tsv @@ to_tsquery('simple', 'nan:A')`, id); n != 1 {
		t.Errorf("search_tsv %s lost the root cause after a note", note.SearchTSV)
	}
}

func TestNoteIsSearchable(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "note search", nil).Papercut.ID
	create(t, s, "unrelated", nil)
	const q = `SELECT papercut_id FROM papercut_search WHERE search_tsv @@ websearch_to_tsquery('simple', 'quixotic')`
	if n := count(t, pool, "SELECT count(*) FROM ("+q+") x"); n != 0 {
		t.Fatalf("%d matches before the note", n)
	}
	appendAddendum(t, s, id, papercuts.AddendumNote, new("happens only on quixotic runners"))
	var got int64
	if err := pool.QueryRow(ctx, q).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != id {
		t.Errorf("match = %d, want %d", got, id)
	}
}

func TestStateChangeLeavesProjection(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "state change", new("w")).Papercut.ID
	appendAddendum(t, s, id, papercuts.AddendumNote, new("a note"))
	before := snapshot(t, pool)
	appendAddendum(t, s, id, papercuts.AddendumStateChange, nil)
	after := snapshot(t, pool)
	if len(before) != 1 || before[0] != after[0] {
		t.Errorf("projection changed:\n before %v\n after  %v", before, after)
	}
}

// concurrentOccurrences appends n occurrences to id from n goroutines.
func concurrentOccurrences(t *testing.T, s *store.Store, id int64, n int) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			_, err := tryAppend(s, id, papercuts.AddendumOccurrence, nil)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestConcurrentOccurrencesNoLostUpdate(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "concurrent", nil).Papercut.ID
	concurrentOccurrences(t, s, id, 20)
	if got := projection(t, pool, id).OccurrenceCount; got != 21 {
		t.Errorf("occurrence_count = %d, want 21", got)
	}
}

func TestAppendAddendumIsAtomic(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "atomic append", nil).Papercut.ID
	exec(t, pool, "DELETE FROM papercut_search WHERE papercut_id = $1", id)
	for _, k := range papercuts.AddendumKinds {
		if _, err := tryAppend(s, id, k, new("body")); err == nil {
			t.Errorf("%s: append without a projection row succeeded", k)
		}
	}
	if n := count(t, pool, "SELECT count(*) FROM addendums"); n != 0 {
		t.Errorf("%d addendums committed, want 0", n)
	}

	if _, err := tryAppend(s, 999999, papercuts.AddendumNote, new("x")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("append to a missing papercut: %v, want ErrNotFound", err)
	}
}

func TestWritesPinReadCommitted(t *testing.T) {
	_, pool := newStore(t)
	var db string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&db); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `ALTER ROLE CURRENT_USER IN DATABASE `+pgx.Identifier{db}.Sanitize()+` SET default_transaction_isolation = 'repeatable read'`)
	// The setting applies to new sessions, so open a new pool.
	rr, err := pgxpool.New(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()

	var plain string
	if err := rr.QueryRow(ctx, "SELECT current_setting('transaction_isolation')").Scan(&plain); err != nil {
		t.Fatal(err)
	}
	if plain != "repeatable read" {
		t.Fatalf("test setup: the role default is %q, want repeatable read", plain)
	}

	s := store.New(rr)
	var level string
	if err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT current_setting('transaction_isolation')").Scan(&level)
	}); err != nil {
		t.Fatal(err)
	}
	if level != "read committed" {
		t.Errorf("WriteTx isolation = %q, want read committed", level)
	}

	id := create(t, s, "repeatable read role", nil).Papercut.ID
	concurrentOccurrences(t, s, id, 20)
	if got := projection(t, pool, id).OccurrenceCount; got != 21 {
		t.Errorf("occurrence_count = %d, want 21", got)
	}
}

func TestUpdateMetadata(t *testing.T) {
	s, pool := newStore(t)
	a := create(t, s, "to close", nil).Papercut.ID
	b := create(t, s, "target", nil).Papercut.ID

	var got papercuts.Metadata
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		locked, err := s.LockMetadata(ctx, tx, b, a, 999999)
		if err != nil {
			return err
		}
		if len(locked) != 2 || locked[0].PapercutID != min(a, b) || locked[1].PapercutID != max(a, b) {
			t.Errorf("LockMetadata returned %+v, want rows %d and %d in id order", locked, min(a, b), max(a, b))
		}
		md := locked[0]
		if md.PapercutID != a {
			md = locked[1]
		}
		res, now := papercuts.ResolutionDuplicate, time.Now()
		md.Active, md.Resolution, md.ResolutionNote, md.DuplicateOf, md.ResolvedAt = false, &res, new("same as b"), &b, &now
		md.Type, md.Severity, md.Context = papercuts.TypeBug, papercuts.SeverityLow, map[string]any{"github": map[string]any{"issue_url": "u"}}
		got, err = s.UpdateMetadata(ctx, tx, md)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || got.Resolution == nil || *got.Resolution != papercuts.ResolutionDuplicate ||
		got.DuplicateOf == nil || *got.DuplicateOf != b || got.Type != papercuts.TypeBug || got.Severity != papercuts.SeverityLow ||
		got.Context["github"] == nil || got.ResolvedAt == nil {
		t.Errorf("updated metadata = %+v", got)
	}
	if n := count(t, pool, "SELECT count(*) FROM papercut_metadata WHERE papercut_id = $1 AND updated_at > (SELECT created_at FROM papercuts WHERE id = $1)", a); n != 1 {
		t.Error("updated_at was not advanced")
	}

	err = s.WriteTx(ctx, func(tx pgx.Tx) error {
		_, err := s.UpdateMetadata(ctx, tx, papercuts.Metadata{PapercutID: 999999, Type: papercuts.TypeFriction, Severity: papercuts.SeverityLow, Active: true})
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update of a missing papercut: %v, want ErrNotFound", err)
	}
}

// TestLockMetadataReversedOrder overlaps write transactions that lock the
// same two metadata rows, naming them in opposite orders. LockMetadata locks
// in id order, so none of them deadlocks.
func TestLockMetadataReversedOrder(t *testing.T) {
	s, _ := newStore(t)
	a := create(t, s, "first", nil).Papercut.ID
	b := create(t, s, "second", nil).Papercut.ID

	const pairs = 10
	errs := make(chan error, 2*pairs)
	var wg sync.WaitGroup
	for range pairs {
		for _, ids := range [][]int64{{a, b}, {b, a}} {
			wg.Go(func() {
				errs <- s.WriteTx(ctx, func(tx pgx.Tx) error {
					if _, err := s.LockMetadata(ctx, tx, ids...); err != nil {
						return err
					}
					// Hold both locks long enough for the transactions to
					// overlap.
					_, err := tx.Exec(ctx, "SELECT pg_sleep(0.01)")
					return err
				})
			})
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "40P01" {
			t.Errorf("deadlock: %v", err)
		} else if err != nil {
			t.Error(err)
		}
	}
}
