package embed

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// errStore is the error memStore returns for a failure it was told to make.
var errStore = errors.New("mem store: failed")

// memStore is an in-memory BackfillStore with one stale row that stays
// stale until it is written. failLock and failStale make the next calls of
// TryBackfillLock and StaleRows fail.
type memStore struct {
	written             bool
	failLock, failStale int
}

func (m *memStore) TryBackfillLock(context.Context) (func(context.Context) error, bool, error) {
	if m.failLock > 0 {
		m.failLock--
		return nil, false, errStore
	}
	return func(context.Context) error { return nil }, true, nil
}

func (m *memStore) StaleRows(_ context.Context, after int64, _ int) ([]store.StaleRow, error) {
	if m.failStale > 0 {
		m.failStale--
		return nil, errStore
	}
	if m.written || after >= 1 {
		return nil, nil
	}
	return []store.StaleRow{{PapercutID: 1, Version: 1, Title: "t", Description: "d"}}, nil
}

func (m *memStore) CountStale(context.Context) (int, error) {
	if m.written {
		return 0, nil
	}
	return 1, nil
}

func (m *memStore) WriteEmbedding(context.Context, store.EmbeddingWrite, bool) (bool, error) {
	m.written = true
	return true, nil
}

// TestBackfillBackoff drives Run with a fake clock: sleep records each wait
// instead of sleeping.
func TestBackfillBackoff(t *testing.T) {
	const interval = 30 * time.Second
	st := &memStore{}
	f := NewFake("m", 4)
	var logs bytes.Buffer
	b := NewBackfill(st, f, BackfillOptions{
		Interval: interval,
		Logger:   slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	const failing = 6
	f.FailNext(failing)

	var waits []time.Duration
	var warnsAt []int
	rctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.sleep = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		warnsAt = append(warnsAt, strings.Count(logs.String(), "level=WARN"))
		if len(waits) == failing+2 {
			cancel()
			return false
		}
		return true
	}
	b.Run(rctx)

	want := []time.Duration{
		60 * time.Second, 120 * time.Second, 240 * time.Second, // doubling from the interval
		5 * time.Minute, 5 * time.Minute, 5 * time.Minute, // capped
		interval, interval, // after a success, and after a cycle with nothing to do
	}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	for i := range want {
		if waits[i] != want[i] {
			t.Errorf("wait %d = %s, want %s (all: %v)", i, waits[i], want[i], waits)
		}
	}
	for i := range failing {
		if warnsAt[i] != i+1 {
			t.Errorf("after failed cycle %d, %d warn lines logged, want %d", i+1, warnsAt[i], i+1)
		}
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != failing {
		t.Errorf("%d warn lines, want one per failed cycle (%d):\n%s", got, failing, logs.String())
	}
	if got := strings.Count(logs.String(), "level=INFO"); got != 1 {
		t.Errorf("%d info lines, want 1 (the cycle that embedded):\n%s", got, logs.String())
	}
	if !st.written {
		t.Error("the row was never written")
	}
}

// TestBackfillBackoffLongInterval: an interval above MaxBackoff is never
// shortened.
func TestBackfillBackoffLongInterval(t *testing.T) {
	f := NewFake("m", 4)
	f.FailNext(2)
	b := NewBackfill(&memStore{}, f, BackfillOptions{Interval: 10 * time.Minute})
	var waits []time.Duration
	rctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.sleep = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) < 2
	}
	b.Run(rctx)
	if len(waits) != 2 {
		t.Fatalf("waits = %v, want 2", waits)
	}
	for _, w := range waits {
		if w != 10*time.Minute {
			t.Errorf("waits = %v, want 10m each", waits)
		}
	}
}

// TestBackfillBackoffOnStoreError: a cycle that returns an error, from the
// backfill lock or the stale-row query, logs one warn line and doubles the
// wait like an embedder failure.
func TestBackfillBackoffOnStoreError(t *testing.T) {
	const interval = 30 * time.Second
	st := &memStore{failLock: 2, failStale: 1}
	var logs bytes.Buffer
	b := NewBackfill(st, NewFake("m", 4), BackfillOptions{
		Interval: interval,
		Logger:   slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	var waits []time.Duration
	var warnsAt []int
	rctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.sleep = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		warnsAt = append(warnsAt, strings.Count(logs.String(), "level=WARN"))
		return len(waits) < 5
	}
	b.Run(rctx)

	want := []time.Duration{60 * time.Second, 120 * time.Second, 240 * time.Second, interval, interval}
	wantWarns := []int{1, 2, 3, 3, 3}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	for i := range want {
		if waits[i] != want[i] || warnsAt[i] != wantWarns[i] {
			t.Errorf("after cycle %d: wait %s and %d warn lines; want %s and %d", i+1, waits[i], warnsAt[i], want[i], wantWarns[i])
		}
	}
	if got := strings.Count(logs.String(), "embedding backfill cycle failed"); got != 3 {
		t.Errorf("%d failed-cycle lines, want 3:\n%s", got, logs.String())
	}
	if !st.written {
		t.Error("the row was never written after the store recovered")
	}
}
