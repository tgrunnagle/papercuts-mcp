package embed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

const (
	// BatchSize is the most rows one embedder call is given.
	BatchSize = 32
	// MaxBackoff caps the wait between cycles while the embedder is failing.
	MaxBackoff = 5 * time.Minute
	// StopTimeout bounds how long the stop function Start returns waits for
	// the worker to end.
	StopTimeout = 5 * time.Second
	// releaseTimeout bounds the commit that frees the cycle lock, which runs
	// after the worker's context may be done.
	releaseTimeout = 2 * time.Second
)

// ErrStopTimeout is returned by Start's stop function when the worker did
// not end within StopTimeout.
var ErrStopTimeout = errors.New("the backfill worker did not stop in time")

// BackfillStore is the persistence the backfill worker uses; *store.Store
// implements it.
type BackfillStore interface {
	TryBackfillLock(ctx context.Context) (release func(context.Context) error, ok bool, err error)
	StaleRows(ctx context.Context, afterID int64, limit int) ([]store.StaleRow, error)
	CountStale(ctx context.Context) (int, error)
	WriteEmbedding(ctx context.Context, w store.EmbeddingWrite, serveLock bool) (bool, error)
}

var _ BackfillStore = (*store.Store)(nil)

// BackfillOptions configures a Backfill.
type BackfillOptions struct {
	// Interval is the wait between cycles while the embedder works
	// (EMBEDDING_BACKFILL_INTERVAL).
	Interval time.Duration
	// Logger receives the per-cycle lines; nil discards them.
	Logger *slog.Logger
	// SkipServeLock makes write-backs skip the shared serve lock. Only
	// reembed sets it, because it holds the serve key exclusively itself
	// (docs/design/mvp.md § 6.4).
	SkipServeLock bool
	// OnBatch, when set, is called by Pass after each batch it embeds and
	// writes back, with that batch's counts. reembed logs a line from it.
	OnBatch func(ctx context.Context, batch BatchResult)
}

// BatchResult counts what one batch of a pass did.
type BatchResult struct {
	// Rows is the number of rows in the batch.
	Rows int
	// Embedded, Skipped, and Failed count the batch's rows as PassResult
	// does.
	Embedded, Skipped, Failed int
}

// Backfill is the backfill worker (docs/design/mvp.md § 6.3): it embeds the
// stale rows of the search projection, in batches of BatchSize, and writes
// each vector back only while the row's text is unchanged.
//
// Run, or Start, runs a cycle every interval, backing off while the embedder
// fails. Cycle runs one cycle under the backfill lock, so only one worker
// across every serve process embeds at a time. Pass is one walk over the
// stale rows without that lock, for reembed.
type Backfill struct {
	store     BackfillStore
	embedder  Embedder
	interval  time.Duration
	log       *slog.Logger
	serveLock bool
	onBatch   func(context.Context, BatchResult)
	// cursor is the id after which the next pass starts; 0 is the lowest.
	cursor int64

	// Test seams.
	batchSize int
	now       func() time.Time
	sleep     func(ctx context.Context, d time.Duration) bool
}

// NewBackfill returns a worker that embeds stale rows of st with e.
func NewBackfill(st BackfillStore, e Embedder, o BackfillOptions) *Backfill {
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Backfill{
		store: st, embedder: e, interval: o.Interval, log: log, serveLock: !o.SkipServeLock, onBatch: o.OnBatch,
		batchSize: BatchSize, now: time.Now, sleep: sleep,
	}
}

// PassResult counts what one pass did.
type PassResult struct {
	// Embedded is the number of rows whose vector was written.
	Embedded int
	// Skipped is the number of rows embedded but not written: the text
	// changed meanwhile, or maintenance held the serve key.
	Skipped int
	// Failed is the number of rows the embedder failed on, alone.
	Failed int
	// Stale is the number of rows still stale when the pass ended.
	Stale int
	// EmbedErr is the last embedder error of the pass, or nil.
	EmbedErr error
	// Complete is true when the pass offered every row that was stale when
	// it reached it: it walked to its end, or it ended early on the walk's
	// final batch. It is false when it ended early with rows not yet
	// offered, which the next pass resumes with.
	Complete bool
}

// Pass walks the stale rows once, in id order, and embeds and writes back
// each. It does not take the backfill lock. It starts after the last id the
// previous pass reached, when that pass ended early, and wraps around to the
// lowest id, so rows the embedder always rejects cannot hold back the rows
// behind them: a later pass resumes past them. It ends when every stale row
// has been offered, when the embedder fails on every row of a batch (each
// alone; the embedder is likely down), when maintenance holds the serve key,
// or when ctx is done. A row that failed or was skipped is not selected again
// in the same pass.
//
// When a batch fails, its rows are retried one at a time, so a row the
// embedder always rejects does not hold back the others in its batch. The
// embedder is offered each row at most twice per pass.
//
// It returns an error for a database failure or a done ctx; an embedder
// failure is counted in the result instead. A Backfill runs one Pass at a
// time.
func (b *Backfill) Pass(ctx context.Context) (PassResult, error) {
	var res PassResult
	start := b.cursor
	// last is true in the leg of the walk that ends the pass: the only leg
	// when the pass starts at the lowest id, else the leg after the wrap,
	// which ends at start.
	after, last := start, start == 0
	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		rows, err := b.store.StaleRows(ctx, after, b.batchSize)
		if err != nil {
			return res, err
		}
		// final is true when this batch ends the walk: the last leg returned
		// fewer rows than asked for, or reached the start id.
		final := last && len(rows) < b.batchSize
		end := false
		if last && start > 0 {
			if i := slices.IndexFunc(rows, func(r store.StaleRow) bool { return r.PapercutID > start }); i >= 0 {
				rows, end = rows[:i], true
			}
		}
		if len(rows) == 0 {
			if last {
				b.cursor = 0
				res.Complete = true
				break
			}
			after, last = 0, true
			continue
		}
		after = rows[len(rows)-1].PapercutID
		final = final || end || (last && start > 0 && after >= start)
		before := res
		stop, err := b.batch(ctx, rows, &res)
		if err != nil {
			return res, err
		}
		if b.onBatch != nil {
			b.onBatch(ctx, BatchResult{
				Rows: len(rows), Embedded: res.Embedded - before.Embedded,
				Skipped: res.Skipped - before.Skipped, Failed: res.Failed - before.Failed,
			})
		}
		if stop {
			b.cursor = after
			res.Complete = final
			break
		}
		if end {
			b.cursor = 0
			res.Complete = true
			break
		}
	}
	n, err := b.store.CountStale(ctx)
	if err != nil {
		return res, err
	}
	res.Stale = n
	return res, nil
}

// batch embeds rows and writes them back. It reports true when the pass
// should end: every row failed, or maintenance holds the serve key.
func (b *Backfill) batch(ctx context.Context, rows []store.StaleRow, res *PassResult) (bool, error) {
	texts := make([]string, len(rows))
	for i, r := range rows {
		texts[i] = papercuts.EmbeddedText(r.Title, r.Description, r.CurrentRootCause, r.CurrentWorkaround)
	}
	vecs, err := b.embedder.EmbedDocuments(ctx, texts)
	if cerr := ctx.Err(); cerr != nil {
		return true, cerr
	}
	if err != nil {
		res.EmbedErr = err
		if len(rows) == 1 {
			res.Failed++
			return true, nil
		}
		return b.retryAlone(ctx, rows, texts, res)
	}
	for i, r := range rows {
		if stop, werr := b.write(ctx, r, vecs[i], res); stop || werr != nil {
			return true, werr
		}
	}
	return false, nil
}

// retryAlone embeds and writes back each row of a failed batch on its own.
// It reports true when the pass should end: no row succeeded, or
// maintenance holds the serve key.
func (b *Backfill) retryAlone(ctx context.Context, rows []store.StaleRow, texts []string, res *PassResult) (bool, error) {
	ok := 0
	for i, r := range rows {
		v, err := b.embedder.EmbedDocuments(ctx, texts[i:i+1])
		if cerr := ctx.Err(); cerr != nil {
			return true, cerr
		}
		if err != nil {
			res.Failed++
			res.EmbedErr = err
			continue
		}
		ok++
		if stop, werr := b.write(ctx, r, v[0], res); stop || werr != nil {
			return true, werr
		}
	}
	return ok == 0, nil
}

// write stores one row's vector. stop is true when maintenance holds the
// serve key, so no later write-back of the pass can land either.
func (b *Backfill) write(ctx context.Context, r store.StaleRow, vec []float32, res *PassResult) (stop bool, err error) {
	written, err := b.store.WriteEmbedding(ctx, store.EmbeddingWrite{
		PapercutID: r.PapercutID, Version: r.Version, Embedding: vec, Model: b.embedder.Model(),
	}, b.serveLock)
	switch {
	case errors.Is(err, store.ErrMaintenance):
		res.Skipped++
		return true, nil
	case err != nil:
		return true, err
	case written:
		res.Embedded++
	default:
		res.Skipped++
	}
	return false, nil
}

// CycleResult is what one cycle did.
type CycleResult struct {
	PassResult
	// Locked is false when another worker held the backfill lock, so the
	// cycle was skipped.
	Locked bool
	// Duration is how long the cycle took.
	Duration time.Duration
}

// Cycle runs one cycle: it takes the backfill lock without waiting, runs a
// Pass while holding it, and frees it. When another worker holds the lock
// it returns at once with Locked false.
//
// The lock is held by a transaction that does nothing else
// (Store.TryBackfillLock); the pass reads and writes through the pool, each
// write-back in its own short transaction, so the cycle holds no row lock
// while the embedder runs.
func (b *Backfill) Cycle(ctx context.Context) (CycleResult, error) {
	start := b.now()
	release, ok, err := b.store.TryBackfillLock(ctx)
	if err != nil || !ok {
		return CycleResult{Duration: b.now().Sub(start)}, err
	}
	pr, perr := b.Pass(ctx)
	// The lock is freed even when ctx is done, so it never outlives the
	// cycle.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	rerr := release(rctx)
	cancel()
	return CycleResult{PassResult: pr, Locked: true, Duration: b.now().Sub(start)}, errors.Join(perr, rerr)
}

// Run runs a cycle at once and then one every interval until ctx is done.
// While cycles fail, the wait doubles, from the interval up to MaxBackoff
// (or the interval, when that is longer), and it returns to the interval
// after a cycle that does not fail. A cycle fails when it returns an error,
// or when the embedder failed and no row was embedded.
func (b *Backfill) Run(ctx context.Context) {
	limit := max(MaxBackoff, b.interval)
	wait := b.interval
	for {
		res, err := b.Cycle(ctx)
		if ctx.Err() != nil {
			return
		}
		if b.report(ctx, res, err) {
			wait = min(wait*2, limit)
		} else {
			wait = b.interval
		}
		if !b.sleep(ctx, wait) {
			return
		}
	}
}

// Start runs Run in a new goroutine and returns the function that stops it.
// stop cancels the worker's context, which cancels an embedder call in
// flight and frees the cycle lock, and waits up to StopTimeout for the
// worker to end, returning ErrStopTimeout if it does not.
func (b *Backfill) Start(ctx context.Context) (stop func() error) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx)
	}()
	return func() error {
		cancel()
		t := time.NewTimer(StopTimeout)
		defer t.Stop()
		select {
		case <-done:
			return nil
		case <-t.C:
			return ErrStopTimeout
		}
	}
}

// report logs a cycle and reports whether it failed. A cycle logs at most
// one line above debug: a warn line when it failed or the embedder failed on
// some rows, otherwise an info line when it embedded at least one row. There
// is no per-row line.
func (b *Backfill) report(ctx context.Context, res CycleResult, err error) (failed bool) {
	attrs := []any{
		slog.Int("embedded", res.Embedded), slog.Int("skipped", res.Skipped), slog.Int("failed", res.Failed),
		slog.Int("stale", res.Stale), slog.Duration("duration", res.Duration),
	}
	switch {
	case err != nil:
		b.log.WarnContext(ctx, "embedding backfill cycle failed", append(attrs, slog.String("error", err.Error()))...)
		return true
	case !res.Locked:
		b.log.DebugContext(ctx, "embedding backfill cycle skipped: another worker holds the backfill lock")
		return false
	case res.Failed > 0:
		b.log.WarnContext(ctx, "embedding backfill: the embedder failed",
			append(attrs, slog.String("error", fmt.Sprint(res.EmbedErr)))...)
		return res.Embedded == 0
	case res.Embedded > 0:
		b.log.InfoContext(ctx, "embedding backfill cycle embedded stale rows", attrs...)
		return false
	default:
		b.log.DebugContext(ctx, "embedding backfill cycle finished", attrs...)
		return false
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
