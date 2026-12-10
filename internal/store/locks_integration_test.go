//go:build integration

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

func TestWritesRefusedUnderExclusiveLock(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "before maintenance", nil).Papercut.ID
	before := snapshot(t, pool)
	holdServeKey(t, pool, false)

	_, err := s.Create(ctx, store.NewPapercut{Title: "t", Description: "d", Severity: papercuts.SeverityLow})
	if !errors.Is(err, store.ErrMaintenance) {
		t.Errorf("Create: %v, want ErrMaintenance", err)
	}
	if _, err := tryAppend(s, id, papercuts.AddendumOccurrence, nil); !errors.Is(err, store.ErrMaintenance) {
		t.Errorf("AppendAddendum: %v, want ErrMaintenance", err)
	}
	called := false
	err = s.WriteTx(ctx, func(tx pgx.Tx) error {
		called = true
		_, err := s.UpdateMetadata(ctx, tx, papercuts.Metadata{PapercutID: id, Severity: papercuts.SeverityHigh, Active: true})
		return err
	})
	if !errors.Is(err, store.ErrMaintenance) || called {
		t.Errorf("UpdateMetadata: %v (fn called %v), want ErrMaintenance before fn runs", err, called)
	}
	if err.Error() != "the database is under maintenance (reembed or reindex is running)" {
		t.Errorf("message = %q", err)
	}

	for table, want := range map[string]int{"papercuts": 1, "addendums": 0, "papercut_metadata": 1, "papercut_search": 1} {
		if n := count(t, pool, "SELECT count(*) FROM "+table); n != want {
			t.Errorf("%s has %d rows, want %d", table, n, want)
		}
	}
	if n := count(t, pool, "SELECT count(*) FROM papercut_metadata WHERE severity = 'medium'"); n != 1 {
		t.Error("metadata changed")
	}
	if after := snapshot(t, pool); after[0] != before[0] {
		t.Errorf("projection changed: %v -> %v", before, after)
	}
}

func TestMaintenanceRefusalDoesNotBlock(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "no wait", nil).Papercut.ID
	holdServeKey(t, pool, false)

	start := time.Now()
	_, err := tryAppend(s, id, papercuts.AddendumNote, new("n"))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("refusal took %v, want under 1s", elapsed)
	}
	if !errors.Is(err, store.ErrMaintenance) {
		t.Errorf("got %v, want ErrMaintenance", err)
	}
}

func TestSharedLockAllowsConcurrentWrites(t *testing.T) {
	s, pool := newStore(t)
	a := create(t, s, "first writer", nil).Papercut.ID
	b := create(t, s, "second writer", nil).Papercut.ID

	// Each writer holds its transaction open until the other is inside its
	// own, so both hold the shared lock at once, and then until the other has
	// counted the locks too: a writer that committed first would release its
	// lock before the other counted it.
	inA, inB := make(chan struct{}), make(chan struct{})
	countedA, countedB := make(chan struct{}), make(chan struct{})
	write := func(id int64, in, theirIn, counted, theirCounted chan struct{}) error {
		return s.WriteTx(ctx, func(tx pgx.Tx) error {
			if _, err := s.AppendAddendum(ctx, tx, store.NewAddendum{PapercutID: id, Kind: papercuts.AddendumOccurrence}); err != nil {
				return err
			}
			close(in)
			select {
			case <-theirIn:
			case <-time.After(10 * time.Second):
				return errors.New("the other writer never got its lock")
			}
			var held int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND mode = 'ShareLock' AND granted
				  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&held)
			close(counted)
			select {
			case <-theirCounted:
			case <-time.After(10 * time.Second):
				return errors.New("the other writer never counted the locks")
			}
			if err != nil {
				return err
			}
			if held < 2 {
				return errors.New("fewer than two shared advisory locks are held")
			}
			return nil
		})
	}
	errc := make(chan error, 2)
	go func() { errc <- write(a, inA, inB, countedA, countedB) }()
	go func() { errc <- write(b, inB, inA, countedB, countedA) }()
	for range 2 {
		if err := <-errc; err != nil {
			t.Error(err)
		}
	}
	if n := count(t, pool, "SELECT count(*) FROM addendums"); n != 2 {
		t.Errorf("%d addendums committed, want 2", n)
	}
}

func TestReadsDuringMaintenance(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "readable", nil).Papercut.ID
	appendAddendum(t, s, id, papercuts.AddendumNote, new("n"))
	holdServeKey(t, pool, false)

	found, missing, err := s.Get(ctx, store.GetQuery{IDs: []int64{id}, AddendumLimit: 1})
	if err != nil || len(found) != 1 || len(missing) != 0 || len(found[0].Addendums) != 1 {
		t.Errorf("get under maintenance: %d found, missing %v, err %v", len(found), missing, err)
	}
}

func TestWriteTxReleasesLocksOnPanic(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "panicking writer", nil).Papercut.ID

	func() {
		defer func() { _ = recover() }()
		_ = s.WriteTx(ctx, func(tx pgx.Tx) error {
			if _, err := s.LockMetadata(ctx, tx, id); err != nil {
				return err
			}
			panic("handler bug")
		})
	}()

	// The panicked transaction's row and serve locks must be gone: a later
	// write to the same papercut, and reindex, both go through.
	done := make(chan error, 1)
	go func() {
		done <- s.WriteTx(ctx, func(tx pgx.Tx) error {
			_, err := s.LockMetadata(ctx, tx, id)
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write blocked on the panicked transaction's row lock")
	}
	reindex(t, pool)
}
