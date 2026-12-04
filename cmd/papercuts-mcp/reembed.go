package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// errServerRunning is returned by reembed when it cannot take the serve key
// exclusively.
var errServerRunning = errors.New("a papercuts-mcp server is running; stop it first (or wait for the reembed or reindex that holds the serve lock)")

// countTimeout bounds the stale count reembed reports after it was
// interrupted.
const countTimeout = 5 * time.Second

// reembed re-embeds papercuts under the exclusive serve lock
// (docs/design/mvp.md § 6.4). With --dims N, which must equal
// EMBEDDING_DIMENSIONS, it first changes the vector column to vector(N)
// unless it already is. Plain reembed embeds the stale rows and the rows from
// another model; --all marks every row stale first. It runs backfill passes
// until no row is stale, or until they stop making progress
// (reembedPasses), and exits 1 when rows are still stale. A rerun resumes. SIGINT or SIGTERM stops it, and
// the lock is released either way.
func reembed(args []string, lookup env, stderr io.Writer) int {
	fs := newFlagSet("reembed", stderr)
	dims := fs.Int("dims", 0, fmt.Sprintf("change the vector column to `N` dimensions (1 to %d, and equal to %s) before re-embedding", config.MaxEmbeddingDimensions, config.EnvEmbeddingDimensions))
	all := fs.Bool("all", false, "re-embed every papercut, not only the stale ones and those embedded by another model")
	if code, ok := parseFlags(fs, args, 0); !ok {
		return code
	}
	dimsSet := isSet(fs, "dims")
	if dimsSet && (*dims < 1 || *dims > config.MaxEmbeddingDimensions) {
		return usageError(stderr, "reembed: --dims must be from 1 to %d, got %d", config.MaxEmbeddingDimensions, *dims)
	}
	cfg, log, ok := setup(config.ScopeFull, lookup, stderr)
	if !ok {
		return exitError
	}
	if !cfg.Embedding.Enabled {
		return fail(stderr, "reembed", fmt.Errorf("embeddings are disabled (%s=false), so there is nothing to embed with", config.EnvEmbeddingEnabled))
	}
	// The embedder rejects vectors of any length other than
	// EMBEDDING_DIMENSIONS, so a different --dims could never finish.
	if dimsSet && *dims != cfg.Embedding.Dimensions {
		return fail(stderr, "reembed", fmt.Errorf("--dims %d differs from %s=%d; set %s=%d (the embedder's output dimension) and rerun",
			*dims, config.EnvEmbeddingDimensions, cfg.Embedding.Dimensions, config.EnvEmbeddingDimensions, *dims))
	}
	ctx, stop := shutdownSignal(context.Background())
	defer stop()
	// A second signal kills the process.
	context.AfterFunc(ctx, stop)
	if err := runReembed(ctx, cfg, log, *dims, *all); err != nil {
		return fail(stderr, "reembed", err)
	}
	return exitOK
}

// runReembed is reembed after its flags and configuration are checked.
// newDims is the --dims value, or 0 without it.
func runReembed(ctx context.Context, cfg *config.Config, log *slog.Logger, newDims int, all bool) error {
	conn, err := openConn(ctx, cfg, "papercuts-mcp reembed")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	ok, err := store.TryServeLockExclusive(ctx, conn)
	if err != nil {
		return err
	}
	if !ok {
		return errServerRunning
	}
	defer func() {
		// On a lost connection the server has released the lock already.
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", store.ServeLockKey)
	}()

	col, err := store.EmbeddingDimensions(ctx, conn)
	if err != nil {
		return err
	}
	switch want := cfg.Embedding.Dimensions; {
	case newDims != 0 && col != newDims:
		if err := store.ChangeEmbeddingDimension(ctx, conn, newDims); err != nil {
			return err
		}
		log.InfoContext(ctx, "changed the embedding column's dimension; every row is stale",
			slog.Int("from", col), slog.Int("to", newDims))
	case col != want:
		return fmt.Errorf("the embedding column has %d dimensions but %s=%d; run `papercuts-mcp reembed --dims %d` to change the column",
			col, config.EnvEmbeddingDimensions, want, want)
	}

	pool, err := openPool(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	st := store.New(pool)
	if all {
		n, err := st.MarkAllStale(ctx)
		if err != nil {
			return err
		}
		log.InfoContext(ctx, "marked every row stale (--all)", slog.Int64("rows", n))
	} else {
		n, err := st.MarkOtherModelStale(ctx, cfg.Embedding.Model, false)
		if err != nil {
			return err
		}
		if n > 0 {
			log.InfoContext(ctx, "marked rows embedded by another model stale",
				slog.Int64("rows", n), slog.String("model", cfg.Embedding.Model))
		}
	}
	return reembedPasses(ctx, st, newEmbedder(cfg.Embedding), log)
}

// reembedPasses runs backfill passes, without the shared serve lock, until
// no row is stale or the passes stop making progress, so rows the embedder
// always rejects cannot hold the exclusive lock forever. They stop making
// progress when a complete pass, one that offered every stale row, embeds
// nothing, or when passes in a row that each end early without embedding
// anything have together offered every stale row: each resumes after the
// last, so the run gives up only once the embedder has failed on every stale
// row, whether a run of rejected rows or a down embedder. It logs one info
// line per batch and one summary line.
func reembedPasses(ctx context.Context, st *store.Store, e embed.Embedder, log *slog.Logger) error {
	b := embed.NewBackfill(st, e, embed.BackfillOptions{
		Logger:        log,
		SkipServeLock: true,
		OnBatch: func(ctx context.Context, br embed.BatchResult) {
			attrs := []any{slog.Int("rows", br.Rows), slog.Int("embedded", br.Embedded), slog.Int("failed", br.Failed)}
			if n, err := st.CountStale(ctx); err == nil {
				attrs = append(attrs, slog.Int("stale", n))
			}
			log.InfoContext(ctx, "reembed batch", attrs...)
		},
	})
	// failedInStreak counts the rows the embedder failed on in the current
	// run of passes that ended early without embedding anything. Nothing
	// else writes while reembed holds the serve key exclusively, so those
	// rows are distinct until the walk wraps, and once they number the stale
	// rows every stale row has been offered.
	embedded, failedInStreak := 0, 0
	for passes := 1; ; passes++ {
		res, err := b.Pass(ctx)
		embedded += res.Embedded
		summary := []any{slog.Int("embedded", embedded), slog.Int("passes", passes)}
		if err != nil {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), countTimeout)
			n, cerr := st.CountStale(cctx)
			cancel()
			if cerr != nil {
				log.WarnContext(ctx, "reembed stopped", append(summary, slog.String("error", err.Error()))...)
				return fmt.Errorf("stopped after embedding %d rows: %w; rerun reembed to resume", embedded, err)
			}
			log.WarnContext(ctx, "reembed stopped", append(summary, slog.Int("stale", n), slog.String("error", err.Error()))...)
			return fmt.Errorf("stopped after embedding %d rows, with %d rows still stale: %w; rerun reembed to resume", embedded, n, err)
		}
		if res.Stale == 0 {
			log.InfoContext(ctx, "reembed finished", append(summary, slog.Int("stale", 0))...)
			return nil
		}
		if res.Embedded > 0 {
			failedInStreak = 0
			continue
		}
		failedInStreak += res.Failed
		var why string
		switch {
		case res.Complete:
			why = "a pass that offered every stale row embedded none of them"
		case failedInStreak < res.Stale:
			continue
		default:
			why = "passes in a row that together offered every stale row embedded none of them"
		}
		log.WarnContext(ctx, "reembed stopped: "+why,
			append(summary, slog.Int("stale", res.Stale), slog.String("error", fmt.Sprint(res.EmbedErr)))...)
		return fmt.Errorf("%d rows are still stale: %s (last embedder error: %v); fix the cause and rerun reembed to resume",
			res.Stale, why, res.EmbedErr)
	}
}
