//go:build integration

package embed_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

var ctx = context.Background()

const (
	model = "fake-model"
	dims  = 768
)

type env struct {
	pool *pgxpool.Pool
	st   *store.Store
	// svc writes without embedding, so every report it creates is stale.
	svc *papercuts.Service
	// fake is the worker's embedder.
	fake *embed.Fake
}

func newEnv(t *testing.T) env {
	t.Helper()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: dims})
	st := store.New(pool)
	return env{pool: pool, st: st, svc: papercuts.NewService(st, redact.New(true), nil, papercuts.ServiceOptions{}), fake: embed.NewFake(model, dims)}
}

// worker returns a backfill worker over the env's store and fake.
func (e env) worker(opts embed.BackfillOptions) *embed.Backfill {
	if opts.Interval == 0 {
		opts.Interval = time.Hour
	}
	return embed.NewBackfill(e.st, e.fake, opts)
}

// report creates a stale papercut and returns its id.
func (e env) report(t *testing.T, title string) int64 {
	t.Helper()
	res, err := e.svc.Create(ctx, papercuts.Report{Title: title, Description: "description of " + title}, nil)
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return res.Record.Papercut.ID
}

func (e env) addWorkaround(t *testing.T, ctx context.Context, id int64, body string) {
	t.Helper()
	if _, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: body}); err != nil {
		t.Fatalf("add workaround to %d: %v", id, err)
	}
}

// text is the embedded text of id as it is now.
func (e env) text(t *testing.T, id int64) string {
	t.Helper()
	var title, desc string
	var rc, w *string
	if err := e.pool.QueryRow(ctx, `
		SELECT p.title, p.description, s.current_root_cause, s.current_workaround
		FROM papercuts p JOIN papercut_search s ON s.papercut_id = p.id WHERE p.id = $1`, id).Scan(&title, &desc, &rc, &w); err != nil {
		t.Fatal(err)
	}
	return papercuts.EmbeddedText(title, desc, rc, w)
}

type row struct {
	hasVector        bool
	model            *string
	embeddingVersion int
	embeddedVersion  *int
}

func (r row) stale() bool {
	return r.embeddedVersion == nil || *r.embeddedVersion != r.embeddingVersion
}

func (e env) row(t *testing.T, id int64) row {
	t.Helper()
	var r row
	if err := e.pool.QueryRow(ctx, `
		SELECT embedding IS NOT NULL, embedding_model, embedding_version, embedded_version
		FROM papercut_search WHERE papercut_id = $1`, id).
		Scan(&r.hasVector, &r.model, &r.embeddingVersion, &r.embeddedVersion); err != nil {
		t.Fatal(err)
	}
	return r
}

// embeddedFrom checks that id is current and its vector is the fake's
// vector of text.
func (e env) embeddedFrom(t *testing.T, id int64, text string) {
	t.Helper()
	r := e.row(t, id)
	if r.stale() || !r.hasVector || r.model == nil || *r.model != model {
		t.Errorf("papercut %d: %+v; want a current vector from %s", id, r, model)
		return
	}
	v := embed.Vector(text, dims)
	parts := make([]string, len(v))
	for i, f := range v {
		parts[i] = strconv.FormatFloat(float64(f), 'g', -1, 32)
	}
	var same bool
	if err := e.pool.QueryRow(ctx, "SELECT embedding = $2::text::vector FROM papercut_search WHERE papercut_id = $1",
		id, "["+strings.Join(parts, ",")+"]").Scan(&same); err != nil {
		t.Fatal(err)
	}
	if !same {
		t.Errorf("papercut %d: the stored vector is not the embedding of %q", id, text)
	}
}

func (e env) staleCount(t *testing.T) int {
	t.Helper()
	n, err := e.st.CountStale(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// entered waits until the fake has started a call.
func (e env) entered(t *testing.T) {
	t.Helper()
	select {
	case <-e.fake.Entered():
	case <-time.After(30 * time.Second):
		t.Fatal("the embedder was not called")
	}
}

type cycleOutcome struct {
	res embed.CycleResult
	err error
}

// startCycle runs one cycle of w in the background.
func startCycle(w *embed.Backfill) <-chan cycleOutcome {
	done := make(chan cycleOutcome, 1)
	go func() {
		res, err := w.Cycle(ctx)
		done <- cycleOutcome{res, err}
	}()
	return done
}

func wait(t *testing.T, done <-chan cycleOutcome) embed.CycleResult {
	t.Helper()
	select {
	case o := <-done:
		if o.err != nil {
			t.Fatalf("cycle: %v", o.err)
		}
		return o.res
	case <-time.After(30 * time.Second):
		t.Fatal("the cycle did not end")
		return embed.CycleResult{}
	}
}

func cycle(t *testing.T, w *embed.Backfill) embed.CycleResult {
	t.Helper()
	res, err := w.Cycle(ctx)
	if err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if !res.Locked {
		t.Fatal("the cycle did not get the backfill lock")
	}
	return res
}

// TestBackfillReembedsAfterWorkaround covers AC5.1.
func TestBackfillReembedsAfterWorkaround(t *testing.T) {
	e := newEnv(t)
	f := embed.NewFake(model, dims)
	svc := papercuts.NewService(e.st, redact.New(true), f, papercuts.ServiceOptions{})
	res, err := svc.Create(ctx, papercuts.Report{Title: "embedded", Description: "on create"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Record.Papercut.ID
	if rows, err := e.st.StaleRows(ctx, 0, 32); err != nil || len(rows) != 0 {
		t.Fatalf("stale rows before the workaround: %+v, %v; want none", rows, err)
	}
	e.addWorkaround(t, ctx, id, "pin the version")
	rows, err := e.st.StaleRows(ctx, 0, 32)
	if err != nil || len(rows) != 1 || rows[0].PapercutID != id || rows[0].Version != 2 {
		t.Fatalf("stale rows after the workaround: %+v, %v; want papercut %d at version 2", rows, err, id)
	}
	if r := cycle(t, e.worker(embed.BackfillOptions{})); r.Embedded != 1 {
		t.Errorf("cycle embedded %d rows, want 1", r.Embedded)
	}
	text := e.text(t, id)
	if !strings.HasSuffix(text, "\n\nWorkaround: pin the version") {
		t.Fatalf("embedded text %q lacks the new workaround", text)
	}
	e.embeddedFrom(t, id, text)
	if r := e.row(t, id); r.embeddingVersion != 2 {
		t.Errorf("embedding_version = %d, want 2", r.embeddingVersion)
	}
}

// TestBackfillEmbedsStaleRows covers AC6.1.
func TestBackfillEmbedsStaleRows(t *testing.T) {
	e := newEnv(t)
	failing := embed.NewFake(model, dims)
	failing.FailNext(1)
	svc := papercuts.NewService(e.st, redact.New(true), failing, papercuts.ServiceOptions{})
	res, err := svc.Create(ctx, papercuts.Report{Title: "made while down", Description: "d"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Record.Papercut.ID
	if !e.row(t, id).stale() {
		t.Fatal("the row is not stale after a failed embed")
	}
	r := cycle(t, e.worker(embed.BackfillOptions{}))
	if r.Embedded != 1 || r.Stale != 0 {
		t.Errorf("cycle = %+v; want 1 embedded, 0 stale", r)
	}
	e.embeddedFrom(t, id, e.text(t, id))
}

// TestBackfillBatches covers AC6.2.
func TestBackfillBatches(t *testing.T) {
	e := newEnv(t)
	for i := range 70 {
		e.report(t, fmt.Sprintf("stale %02d", i))
	}
	r := cycle(t, e.worker(embed.BackfillOptions{}))
	if r.Embedded != 70 || r.Stale != 0 {
		t.Errorf("cycle = %+v; want 70 embedded, 0 stale", r)
	}
	total := 0
	for i, c := range e.fake.Calls() {
		if len(c) > embed.BatchSize {
			t.Errorf("call %d had %d texts, want at most %d", i, len(c), embed.BatchSize)
		}
		total += len(c)
	}
	if total != 70 {
		t.Errorf("the embedder got %d texts, want 70", total)
	}
	if n := e.staleCount(t); n != 0 {
		t.Errorf("%d rows stale after the cycle", n)
	}
}

// TestBackfillSingleWorker covers AC6.3.
func TestBackfillSingleWorker(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "one row")
	release := e.fake.Block()
	defer release()
	first := startCycle(e.worker(embed.BackfillOptions{}))
	e.entered(t)

	other := embed.NewFake(model, dims)
	r, err := embed.NewBackfill(e.st, other, embed.BackfillOptions{Interval: time.Hour}).Cycle(ctx)
	if err != nil || r.Locked || r.Embedded != 0 {
		t.Errorf("second worker: %+v, %v; want the cycle skipped", r, err)
	}
	if n := len(other.Calls()); n != 0 {
		t.Errorf("the second worker's embedder was called %d times", n)
	}
	release()
	if r := wait(t, first); r.Embedded != 1 {
		t.Errorf("first worker embedded %d rows, want 1", r.Embedded)
	}
	e.embeddedFrom(t, id, e.text(t, id))
}

// TestBackfillWorkaroundMidEmbed covers AC6.4.
func TestBackfillWorkaroundMidEmbed(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "moving target")
	release := e.fake.Block()
	w := e.worker(embed.BackfillOptions{})
	done := startCycle(w)
	e.entered(t)
	e.addWorkaround(t, ctx, id, "new workaround")
	release()
	r := wait(t, done)
	if r.Embedded != 0 || r.Skipped != 1 {
		t.Errorf("cycle = %+v; want the write-back skipped", r)
	}
	if !e.row(t, id).stale() {
		t.Fatal("the row is not stale after a write-back of the old text")
	}

	if r := cycle(t, w); r.Embedded != 1 {
		t.Errorf("next cycle embedded %d, want 1", r.Embedded)
	}
	calls := e.fake.Calls()
	last := calls[len(calls)-1]
	if len(last) != 1 || !strings.HasSuffix(last[0], "Workaround: new workaround") {
		t.Errorf("next cycle embedded %q, want the text with the new workaround", last)
	}
	e.embeddedFrom(t, id, e.text(t, id))
}

// TestBackfillDoesNotBlockWrites covers AC6.5.
func TestBackfillDoesNotBlockWrites(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "busy row")
	release := e.fake.Block()
	defer release()
	done := startCycle(e.worker(embed.BackfillOptions{}))
	e.entered(t)

	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := e.svc.RecordOccurrence(wctx, papercuts.OccurrenceInput{ID: id}); err != nil {
		t.Errorf("occurrence while the embedder is blocked: %v", err)
	}
	e.addWorkaround(t, wctx, id, "while blocked")
	release()
	wait(t, done)
}

// TestBackfillSkipsUnderMaintenance covers AC6.6.
func TestBackfillSkipsUnderMaintenance(t *testing.T) {
	e := newEnv(t)
	for i := range 3 {
		e.report(t, fmt.Sprintf("maintenance %d", i))
	}
	conn, err := pgx.Connect(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}

	w := e.worker(embed.BackfillOptions{})
	r := cycle(t, w)
	if r.Embedded != 0 || r.Skipped == 0 || r.Stale != 3 {
		t.Errorf("cycle = %+v; want write-backs skipped and 3 rows stale", r)
	}
	if n := e.staleCount(t); n != 3 {
		t.Errorf("%d rows stale, want 3", n)
	}

	// The running worker keeps cycling rather than exiting.
	w = e.worker(embed.BackfillOptions{Interval: 20 * time.Millisecond})
	before := len(e.fake.Calls())
	stop := w.Start(ctx)
	deadline := time.Now().Add(30 * time.Second)
	for len(e.fake.Calls()) < before+3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(e.fake.Calls()) < before+3 {
		t.Error("the worker stopped cycling under maintenance")
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
	if n := e.staleCount(t); n != 3 {
		t.Errorf("%d rows stale, want 3", n)
	}

	// reembed's pass skips the shared lock, so it writes under its own
	// exclusive hold.
	pr, err := e.worker(embed.BackfillOptions{SkipServeLock: true}).Pass(ctx)
	if err != nil || pr.Embedded != 3 || pr.Stale != 0 {
		t.Errorf("pass without the serve lock = %+v, %v; want 3 embedded, 0 stale", pr, err)
	}
}

// TestBackfillIsolatesFailingRow covers AC6.8.
func TestBackfillIsolatesFailingRow(t *testing.T) {
	e := newEnv(t)
	var ids []int64
	for i := range 5 {
		ids = append(ids, e.report(t, fmt.Sprintf("row %d", i)))
	}
	e.fake.Reject(e.text(t, ids[2]))
	r := cycle(t, e.worker(embed.BackfillOptions{}))
	if r.Embedded != 4 || r.Failed != 1 || r.Stale != 1 {
		t.Errorf("cycle = %+v; want 4 embedded, 1 failed, 1 stale", r)
	}
	for i, id := range ids {
		if i == 2 {
			if !e.row(t, id).stale() {
				t.Errorf("the rejected row %d is not stale", id)
			}
			continue
		}
		e.embeddedFrom(t, id, e.text(t, id))
	}
}

// TestBackfillGracefulStop covers AC6.9.
func TestBackfillGracefulStop(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "stop mid-embed")
	release := e.fake.Block()
	defer release()
	stop := e.worker(embed.BackfillOptions{}).Start(ctx)
	e.entered(t)
	start := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("stop took %s, want at most 5s", elapsed)
	}
	if r := e.row(t, id); r.hasVector || !r.stale() {
		t.Errorf("row after the stop = %+v; want no vector", r)
	}

	conn, err := pgx.Connect(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var got bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", store.BackfillLockKey).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Error("the cycle lock is still held after the worker stopped")
	}
}

// TestBackfillCycleLockHoldsNoRowLocks covers AC6.10.
func TestBackfillCycleLockHoldsNoRowLocks(t *testing.T) {
	e := newEnv(t)
	e.report(t, "locks")
	release := e.fake.Block()
	defer release()
	done := startCycle(e.worker(embed.BackfillOptions{}))
	e.entered(t)

	var pid int32
	if err := e.pool.QueryRow(ctx, `
		SELECT pid FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND objsubid = 1
		  AND ((classid::bigint << 32) | objid::bigint) = $1`, store.BackfillLockKey).Scan(&pid); err != nil {
		t.Fatalf("find the cycle lock's backend: %v", err)
	}
	rows, err := e.pool.Query(ctx, `
		SELECT locktype || ' ' || mode FROM pg_locks
		WHERE pid = $1 AND locktype NOT IN ('virtualxid', 'advisory')`, pid)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Errorf("the cycle transaction holds other locks: %v", other)
	}
	var xid *string
	if err := e.pool.QueryRow(ctx, "SELECT backend_xid::text FROM pg_stat_activity WHERE pid = $1", pid).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	if xid != nil {
		t.Errorf("the cycle transaction has transaction id %s, so it wrote something", *xid)
	}
	release()
	wait(t, done)
}

// TestBackfillCycleTerminates covers AC6.11: with every call failing, a
// cycle offers the first batch once together and once row by row, then ends.
func TestBackfillCycleTerminates(t *testing.T) {
	e := newEnv(t)
	for i := range 40 {
		e.report(t, fmt.Sprintf("always rejected %02d", i))
	}
	e.fake.RejectAll()
	r := cycle(t, e.worker(embed.BackfillOptions{}))
	if r.Embedded != 0 || r.Stale != 40 || r.Failed != embed.BatchSize {
		t.Errorf("cycle = %+v; want nothing embedded, %d failed, and 40 stale", r, embed.BatchSize)
	}
	offered := offeredCounts(e.fake.Texts())
	if len(offered) != embed.BatchSize {
		t.Errorf("%d texts offered, want %d (the first batch)", len(offered), embed.BatchSize)
	}
	for txt, n := range offered {
		if n != 2 {
			t.Errorf("%q was offered %d times, want 2 (once in the batch, once alone)", txt, n)
		}
	}
}

// TestBackfillRejectedRowsDoNotStarve: more always-rejected rows than fit in
// a batch, at the lowest ids, end a cycle early, but the next cycle resumes
// after them and embeds the healthy rows behind them.
func TestBackfillRejectedRowsDoNotStarve(t *testing.T) {
	e := newEnv(t)
	var rejected []string
	for i := range embed.BatchSize + 8 {
		rejected = append(rejected, e.text(t, e.report(t, fmt.Sprintf("always rejected %02d", i))))
	}
	healthy := []int64{e.report(t, "healthy 1"), e.report(t, "healthy 2"), e.report(t, "healthy 3")}
	e.fake.Reject(rejected...)
	w := e.worker(embed.BackfillOptions{})

	r := cycle(t, w)
	if r.Embedded != 0 || r.Stale != len(rejected)+len(healthy) {
		t.Errorf("first cycle = %+v; want it to end on the first batch with nothing embedded", r)
	}
	checkOfferedAtMostTwice(t, e.fake.Texts())

	before := len(e.fake.Texts())
	r = cycle(t, w)
	if r.Embedded != len(healthy) || r.Stale != len(rejected) {
		t.Errorf("second cycle = %+v; want the %d healthy rows embedded and %d stale", r, len(healthy), len(rejected))
	}
	checkOfferedAtMostTwice(t, e.fake.Texts()[before:])
	for _, id := range healthy {
		e.embeddedFrom(t, id, e.text(t, id))
	}
}

func offeredCounts(texts []string) map[string]int {
	n := map[string]int{}
	for _, txt := range texts {
		n[txt]++
	}
	return n
}

// checkOfferedAtMostTwice checks the texts one cycle offered the embedder.
func checkOfferedAtMostTwice(t *testing.T, texts []string) {
	t.Helper()
	for txt, n := range offeredCounts(texts) {
		if n > 2 {
			t.Errorf("%q was offered %d times in one cycle, want at most 2", txt, n)
		}
	}
}
