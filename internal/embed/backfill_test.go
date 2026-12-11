package embed

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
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

// rowsStore is an in-memory BackfillStore with stale rows 1..n, which honors
// StaleRows' afterID and limit and records each afterID it is given.
type rowsStore struct {
	n       int64
	written map[int64]bool
	afters  []int64
}

func newRowsStore(n int64) *rowsStore { return &rowsStore{n: n, written: map[int64]bool{}} }

func (s *rowsStore) TryBackfillLock(context.Context) (func(context.Context) error, bool, error) {
	return func(context.Context) error { return nil }, true, nil
}

func (s *rowsStore) StaleRows(_ context.Context, after int64, limit int) ([]store.StaleRow, error) {
	s.afters = append(s.afters, after)
	var rows []store.StaleRow
	for id := after + 1; id <= s.n && len(rows) < limit; id++ {
		if !s.written[id] {
			rows = append(rows, store.StaleRow{PapercutID: id, Version: 1, Title: rowTitle(id), Description: "d"})
		}
	}
	return rows, nil
}

func (s *rowsStore) CountStale(context.Context) (int, error) {
	return int(s.n) - len(s.written), nil
}

func (s *rowsStore) WriteEmbedding(_ context.Context, w store.EmbeddingWrite, _ bool) (bool, error) {
	s.written[w.PapercutID] = true
	return true, nil
}

func rowTitle(id int64) string { return "t" + strconv.FormatInt(id, 10) }

// rowText is the embedded text of rowsStore's row id.
func rowText(id int64) string { return papercuts.EmbeddedText(rowTitle(id), "d", nil, nil) }

// pass runs one Pass with a fresh fake that rejects the rows rejected, and
// returns the result and how often each row was offered.
func pass(t *testing.T, b *Backfill, s *rowsStore, rejected ...int64) (PassResult, map[int64]int) {
	t.Helper()
	f := NewFake("m", 4)
	for _, id := range rejected {
		f.Reject(rowText(id))
	}
	b.embedder = f
	s.afters = nil
	res, err := b.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	offered := map[int64]int{}
	for _, txt := range f.Texts() {
		for id := int64(1); id <= s.n; id++ {
			if txt == rowText(id) {
				offered[id]++
			}
		}
	}
	return res, offered
}

// TestBackfillPassWraps covers the resume cursor: a pass that starts past
// the lowest id wraps around, ends at its start id, and resets the cursor;
// a pass that stops in the wrapped leg leaves the cursor there.
func TestBackfillPassWraps(t *testing.T) {
	s := newRowsStore(7)
	b := NewBackfill(s, NewFake("m", 4), BackfillOptions{})
	b.batchSize = 3

	// (a) The previous pass stopped after id 2. Row 3 is always rejected,
	// so the wrapped leg's first batch, [1 2 3], straddles the start id: row
	// 3 was already offered in this pass and must not be offered again.
	b.cursor = 2
	res, offered := pass(t, b, s, 3)
	if res.Embedded != 6 || res.Failed != 1 || res.Stale != 1 {
		t.Errorf("pass from id 2 = %+v; want 6 embedded, 1 failed, 1 stale", res)
	}
	if offered[3] != 2 {
		t.Errorf("row 3 offered %d times in one pass, want 2 (once in its batch, once alone)", offered[3])
	}
	for id := int64(1); id <= 7; id++ {
		if offered[id] > 2 {
			t.Errorf("row %d offered %d times in one pass, want at most 2", id, offered[id])
		}
	}
	if b.cursor != 0 {
		t.Errorf("cursor = %d after a pass that wrapped to its start, want 0", b.cursor)
	}
	// After 2: [3 4 5], after 5: [6 7], after 7: none, so wrap; after 0:
	// [1 2 3] cut to [1 2], which ends the pass without another query.
	if want := []int64{2, 5, 7, 0}; !slices.Equal(s.afters, want) {
		t.Errorf("StaleRows afters = %v, want %v", s.afters, want)
	}

	// (b) The pass that follows a complete pass starts from the lowest id.
	pass(t, b, s, 3)
	if len(s.afters) == 0 || s.afters[0] != 0 {
		t.Errorf("StaleRows afters = %v; want the pass to start at 0", s.afters)
	}

	// (c) A stop in the wrapped leg leaves the cursor at the last id it
	// reached, and the next pass resumes there.
	s = newRowsStore(7)
	b.store = s
	b.cursor = 4
	res, _ = pass(t, b, s, 1, 2, 3, 5)
	if b.cursor != 3 {
		t.Errorf("cursor = %d after the wrapped batch [1 2 3] failed, want 3", b.cursor)
	}
	if res.Embedded != 2 {
		t.Errorf("pass from id 4 = %+v; want rows 6 and 7 embedded", res)
	}
	pass(t, b, s, 1, 2, 3, 5)
	if len(s.afters) == 0 || s.afters[0] != 3 {
		t.Errorf("StaleRows afters = %v; want the pass to resume after 3", s.afters)
	}
	if !s.written[4] {
		t.Error("row 4 was not embedded by the resumed pass")
	}
}

// TestBackfillOnBatch: Pass reports each batch's counts to OnBatch.
func TestBackfillOnBatch(t *testing.T) {
	s := newRowsStore(5)
	var got []BatchResult
	b := NewBackfill(s, NewFake("m", 4), BackfillOptions{
		OnBatch: func(_ context.Context, br BatchResult) { got = append(got, br) },
	})
	b.batchSize = 3
	pass(t, b, s, 2)
	want := []BatchResult{{Rows: 3, Embedded: 2, Failed: 1}, {Rows: 2, Embedded: 2}}
	if !slices.Equal(got, want) {
		t.Errorf("OnBatch got %+v, want %+v", got, want)
	}
}

// TestBackfillPassComplete: a pass is complete when it offered every stale
// row, including when it stopped on the walk's final batch, and incomplete
// when it stopped with rows not yet offered.
func TestBackfillPassComplete(t *testing.T) {
	cases := []struct {
		name     string
		cursor   int64
		rejected []int64
		want     bool
	}{
		{"every row embedded", 0, nil, true},
		{"stopped on the first of three batches", 0, []int64{1, 2, 3}, false},
		{"stopped on the final, short batch", 0, []int64{7}, true},
		{"stopped on the wrapped batch that reaches the start id", 3, []int64{1, 2, 3}, true},
	}
	for _, tc := range cases {
		s := newRowsStore(7)
		b := NewBackfill(s, NewFake("m", 4), BackfillOptions{})
		b.batchSize = 3
		b.cursor = tc.cursor
		res, _ := pass(t, b, s, tc.rejected...)
		if res.Complete != tc.want {
			t.Errorf("%s: Complete = %v, want %v (%+v)", tc.name, res.Complete, tc.want, res)
		}
	}
}
