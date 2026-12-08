// Command papercuts-mcp is the papercuts MCP server and its maintenance commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/search"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// version is set at link time with -ldflags "-X main.version=...".
var version = "dev"

// Exit codes.
const (
	exitOK    = 0
	exitError = 1 // runtime or configuration failure
	exitUsage = 2 // unknown subcommand, argument, or flag
)

const usage = `usage: papercuts-mcp [command]

Commands:
  serve                       run the MCP server (the default)
  migrate up|down|status      apply, roll back, or show database migrations
  reembed [--dims N] [--all]  re-embed stale papercuts and those from another model (--all: every
                              papercut), first changing the vector dimension to N with --dims
  reindex                     rebuild the search projection
  healthcheck                 check that a local server answers /healthz
  version                     print the version

Configuration comes from environment variables; see docs/design/mvp.md § 9.
Exit codes: 0 success, 1 runtime or configuration failure, 2 usage error.
`

func main() {
	os.Exit(run(os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

// env is the process environment lookup, os.LookupEnv outside tests.
type env func(string) (string, bool)

// run dispatches args (without the program name) and returns the exit code.
func run(args []string, lookup env, stdout, stderr io.Writer) int {
	name := "serve"
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	switch name {
	case "serve":
		return serve(args, lookup, stderr)
	case "migrate":
		return migrate(args, lookup, stdout, stderr)
	case "reembed":
		return reembed(args, lookup, stderr)
	case "reindex":
		return reindex(args, lookup, stderr)
	case "healthcheck":
		return healthcheck(args, lookup, stderr)
	case "version":
		return printVersion(args, lookup, stdout, stderr)
	case "help", "-h", "-help", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	default:
		return usageError(stderr, "unknown command %q", name)
	}
}

// Test seams for serve.
var (
	// shutdownTimeout is how long serve drains in-flight requests after a
	// shutdown signal (docs/design/mvp.md § 3.2).
	shutdownTimeout = 15 * time.Second
	// poolCloseTimeout bounds the pool close after a drain that timed out,
	// when abandoned requests may still hold connections.
	poolCloseTimeout = 5 * time.Second
	// shutdownSignal returns a context that is done on SIGINT or SIGTERM.
	shutdownSignal = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	}
	// newMCPServer builds the MCP server /mcp serves, given the pool its
	// handlers use.
	newMCPServer = buildMCPServer
	// listen opens the listener serve serves on.
	listen = net.Listen
	// listening is told the address serve listens on.
	listening = func(net.Addr) {}
	// newEmbedder builds the embedder from the EMBEDDING_* configuration.
	newEmbedder = embed.New
	// discoveryTimeout bounds the authorization server discovery at startup.
	discoveryTimeout = 10 * time.Second
)

// serve runs the server. Startup and shutdown are plain ordered calls:
// discover the authorization server (with auth enabled), open the pool,
// migrate, take the serve lock, check the embedding dimension, mark rows from
// another model stale, start the backfill worker, listen, serve until a
// signal or until the serve lock is lost; then drain, stop the worker, close
// the pool, and release the serve lock. New steps are added to these
// sequences as plain calls; there is no hook registry.
func serve(args []string, lookup env, stderr io.Writer) int {
	if code, ok := parseFlags(newFlagSet("serve", stderr), args, 0); !ok {
		return code
	}
	cfg, log, ok := setup(config.ScopeServe, lookup, stderr)
	if !ok {
		return exitError
	}
	ctx := context.Background()
	if n, ok := httpserver.BindNotice(cfg.HTTPAddr, cfg.PublishHost, cfg.Auth.Enabled); ok {
		log.Log(ctx, n.Level, n.Message, slog.String("addr", cfg.HTTPAddr))
	}
	// Discovery runs first, so a wrong issuer fails before anything else
	// starts (docs/design/mvp.md § 9).
	verifier, err := newVerifier(ctx, cfg, log)
	if err != nil {
		return fail(stderr, "serve", err)
	}
	pool, runner, closeAll, err := openRunner(ctx, cfg, migrations.Options{EmbeddingDimensions: cfg.Embedding.Dimensions})
	if err != nil {
		return fail(stderr, "serve", err)
	}
	// Each startup step extends startupCleanup with what it must undo; it is
	// cleared once the server runs.
	startupCleanup := closeAll
	defer func() {
		if startupCleanup != nil {
			startupCleanup()
		}
	}()
	if err := migrateOnStartup(ctx, cfg, runner, log); err != nil {
		return fail(stderr, "serve", err)
	}
	// The serve lock is taken before any other lock (docs/design/mvp.md
	// § 4.5) and released last, after the pool closes.
	lock, err := acquireServeLock(ctx, cfg, log)
	if err != nil {
		return fail(stderr, "serve", err)
	}
	startupCleanup = func() { closeAll(); lock.release(ctx) }
	if err := checkDimensions(ctx, cfg, pool); err != nil {
		return fail(stderr, "serve", err)
	}
	if err := markOtherModelStale(ctx, cfg, pool, log); err != nil {
		return fail(stderr, "serve", err)
	}
	mcpServer, err := newMCPServer(version, cfg, pool, log)
	if err != nil {
		return fail(stderr, "serve", err)
	}
	h, err := httpserver.NewHandler(httpserver.Options{
		MCP:            mcpServer,
		AllowedOrigins: cfg.AllowedOrigins,
		Logger:         log,
		Ping:           pool.Ping,
		Migrations:     runner.State,
		Auth:           cfg.Auth,
		Verifier:       verifier,
	})
	if err != nil {
		return fail(stderr, "serve", err)
	}
	// The worker starts after the startup checks and before the listener
	// (docs/design/mvp.md § 6.3); a failed listen stops it again.
	stopWorker := startBackfill(ctx, cfg, pool, log)
	startupCleanup = func() { stopWorker(); closeAll(); lock.release(ctx) }
	ln, err := listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fail(stderr, "serve", fmt.Errorf("cannot listen on %s (%s): %w", cfg.HTTPAddr, config.EnvHTTPAddr, err))
	}
	startupCleanup = nil

	sigCtx, stop := shutdownSignal(ctx)
	defer stop()
	// Restore the default signal behavior once the first signal arrives, so
	// a second one kills the process during the drain and the pool close.
	context.AfterFunc(sigCtx, stop)
	// A lost serve lock shuts the server down like a signal.
	serveCtx, shutdown := context.WithCancel(sigCtx)
	defer shutdown()
	go func() {
		select {
		case <-lock.Lost():
			shutdown()
		case <-serveCtx.Done():
		}
	}()
	log.InfoContext(ctx, "serving MCP over streamable HTTP", slog.String("addr", ln.Addr().String()))
	listening(ln.Addr())
	err = httpserver.Serve(serveCtx, ln, h, shutdownTimeout)
	drained := err == nil
	switch {
	case drained:
		log.InfoContext(ctx, "HTTP server drained")
	case errors.Is(err, httpserver.ErrDrainTimeout):
		log.WarnContext(ctx, "HTTP server stopped with requests still in flight", slog.Duration("timeout", shutdownTimeout))
	default:
		log.ErrorContext(ctx, "HTTP server failed")
	}
	workerStopped := stopWorker()
	// The pool closes last, after every step that may still use it. A worker
	// that missed its stop timeout may still hold a connection, like an
	// abandoned request, so the close is bounded then too.
	closePool(ctx, closeAll, drained && workerStopped, log)
	lock.release(ctx)
	if err != nil {
		return fail(stderr, "serve", err)
	}
	if err := lock.Err(); err != nil {
		return fail(stderr, "serve", err)
	}
	return exitOK
}

// newVerifier discovers the authorization server within discoveryTimeout and
// returns the bearer token verifier, or nil with auth disabled.
func newVerifier(ctx context.Context, cfg *config.Config, log *slog.Logger) (mcpauth.TokenVerifier, error) {
	if !cfg.Auth.Enabled {
		return nil, nil
	}
	dctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	v, err := auth.New(dctx, cfg.Auth, auth.Options{Logger: log})
	if err != nil {
		return nil, fmt.Errorf("cannot discover the authorization server metadata of %s=%s: %w", config.EnvAuthIssuer, cfg.Auth.Issuer, err)
	}
	// token_profile names the token rules, so an operator who chose rfc9068
	// for an issuer that does not type its tokens at+jwt sees why every token
	// is refused.
	log.InfoContext(ctx, "bearer token authentication enabled",
		slog.String("issuer", cfg.Auth.Issuer), slog.String("resource", cfg.Auth.Resource),
		slog.String("token_profile", cfg.Auth.TokenProfile))
	return v.Verify, nil
}

// buildMCPServer builds the MCP server and the services its tools call:
// the search index over pool, the redactor, the query embedder, and the
// papercuts service, which runs get and every write with the duplicate
// check's thresholds from cfg (docs/design/mvp.md § 7.4, § 8.3).
func buildMCPServer(version string, cfg *config.Config, pool *pgxpool.Pool, log *slog.Logger) (*mcp.Server, error) {
	lists, err := search.New(pool, cfg.SearchTrigramThreshold)
	if err != nil {
		return nil, err
	}
	st := store.New(pool)
	r := redact.New(cfg.Redact)
	e := newEmbedder(cfg.Embedding)
	svc := papercuts.NewService(st, r, e, papercuts.ServiceOptions{
		DedupVectorThreshold:      cfg.DedupVectorThreshold,
		DedupTrigramThreshold:     cfg.DedupTrigramThreshold,
		DedupRegressionWindowDays: cfg.DedupRegressionWindowDays,
		Logger:                    log,
	})
	return mcpserver.New(version, mcpserver.Options{
		Searcher: papercuts.NewSearcher(search.NewEngine(lists, cfg.Embedding.Dimensions), r, e,
			papercuts.SearcherOptions{EmbedTimeout: cfg.Embedding.Timeout, Logger: log}),
		Getter: svc,
		Writer: svc,
		Logger: log,
	}), nil
}

// startBackfill starts the embedding backfill worker (docs/design/mvp.md
// § 6.3) and returns the function that stops it, which waits at most
// embed.StopTimeout and reports whether the worker ended. With
// EMBEDDING_ENABLED=false there is no worker and the returned function only
// reports true.
func startBackfill(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, log *slog.Logger) (stop func() bool) {
	if !cfg.Embedding.Enabled {
		return func() bool { return true }
	}
	w := embed.NewBackfill(store.New(pool), newEmbedder(cfg.Embedding), embed.BackfillOptions{
		Interval: cfg.Embedding.BackfillInterval,
		Logger:   log,
	})
	stopFn := w.Start(ctx)
	log.InfoContext(ctx, "embedding backfill worker started", slog.Duration("interval", cfg.Embedding.BackfillInterval))
	return func() bool {
		if err := stopFn(); err != nil {
			log.WarnContext(ctx, "embedding backfill worker did not stop in time; continuing shutdown",
				slog.Duration("timeout", embed.StopTimeout))
			return false
		}
		log.InfoContext(ctx, "embedding backfill worker stopped")
		return true
	}
}

// closePool closes the pool. After an incomplete drain, or a worker that did
// not stop, an abandoned request or the worker may still hold a connection,
// which would block the close, so it waits at most poolCloseTimeout.
func closePool(ctx context.Context, closeAll closer, clean bool, log *slog.Logger) {
	if clean {
		closeAll()
		log.InfoContext(ctx, "database pool closed")
		return
	}
	done := make(chan struct{})
	go func() { closeAll(); close(done) }()
	select {
	case <-done:
		log.InfoContext(ctx, "database pool closed")
	case <-time.After(poolCloseTimeout):
		log.WarnContext(ctx, "database pool did not close in time; exiting anyway", slog.Duration("timeout", poolCloseTimeout))
	}
}

func migrate(args []string, lookup env, stdout, stderr io.Writer) int {
	fs := newFlagSet("migrate", stderr)
	if code, ok := parseFlags(fs, args, 1); !ok {
		return code
	}
	dir := fs.Arg(0)
	scope := config.ScopeDatabase
	switch dir {
	case "up":
		// Migration 0002 creates the vector column from EMBEDDING_DIMENSIONS.
		scope = config.ScopeFull
	case "down", "status":
	default:
		return usageError(stderr, "migrate: want up, down, or status, got %q", dir)
	}
	cfg, _, ok := setup(scope, lookup, stderr)
	if !ok {
		return exitError
	}
	// Only up needs the dimension; down and status register 0002 without
	// one (docs/design/mvp.md § 6.4).
	var opts migrations.Options
	if dir == "up" {
		opts.EmbeddingDimensions = cfg.Embedding.Dimensions
	}
	ctx := context.Background()
	_, runner, closeAll, err := openRunner(ctx, cfg, opts)
	if err != nil {
		return fail(stderr, "migrate "+dir, err)
	}
	defer closeAll()
	switch dir {
	case "up":
		results, err := runner.Up(ctx)
		for _, r := range results {
			_, _ = fmt.Fprintf(stdout, "applied %s\n", r)
		}
		if err != nil {
			return fail(stderr, "migrate up", err)
		}
		if len(results) == 0 {
			_, _ = fmt.Fprintln(stdout, "no migrations pending")
		}
	case "down":
		r, err := runner.Down(ctx)
		if err != nil {
			return fail(stderr, "migrate down", err)
		}
		if r == nil {
			_, _ = fmt.Fprintln(stdout, "no migration to roll back")
		} else {
			_, _ = fmt.Fprintf(stdout, "rolled back %s\n", r)
		}
	case "status":
		sts, err := runner.Status(ctx)
		if err != nil {
			return fail(stderr, "migrate status", err)
		}
		for _, st := range sts {
			_, _ = fmt.Fprintln(stdout, formatStatus(st))
		}
	}
	return exitOK
}

// formatStatus prints one migrate status line: version, name, and state.
func formatStatus(st migrations.Status) string {
	switch {
	case st.Unknown:
		return fmt.Sprintf("%04d  %-20s  applied (not in this binary)", st.Version, "?")
	case st.Applied:
		return fmt.Sprintf("%04d  %-20s  applied", st.Version, st.Name)
	default:
		return fmt.Sprintf("%04d  %-20s  pending", st.Version, st.Name)
	}
}

// reindex rebuilds the search projection (docs/design/mvp.md § 4.6) on a
// dedicated connection that holds the serve key exclusively until it exits.
// It logs one summary line.
func reindex(args []string, lookup env, stderr io.Writer) int {
	if code, ok := parseFlags(newFlagSet("reindex", stderr), args, 0); !ok {
		return code
	}
	cfg, log, ok := setup(config.ScopeDatabase, lookup, stderr)
	if !ok {
		return exitError
	}
	ctx := context.Background()
	conn, err := openConn(ctx, cfg, "papercuts-mcp reindex")
	if err != nil {
		return fail(stderr, "reindex", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	res, err := store.Reindex(ctx, conn)
	if err != nil {
		return fail(stderr, "reindex", err)
	}
	log.InfoContext(ctx, "reindex finished",
		slog.Int64("updated", res.Updated), slog.Int64("inserted", res.Inserted), slog.Int64("marked_stale", res.MarkedStale))
	return exitOK
}

// printVersion validates the base configuration, like every subcommand, and
// prints the version.
func printVersion(args []string, lookup env, stdout, stderr io.Writer) int {
	if code, ok := parseFlags(newFlagSet("version", stderr), args, 0); !ok {
		return code
	}
	if _, _, ok := setup(config.ScopeBase, lookup, stderr); !ok {
		return exitError
	}
	_, _ = fmt.Fprintf(stdout, "papercuts-mcp %s\n", version)
	return exitOK
}

// setup loads the configuration for scope and builds the logger. On a
// configuration error it prints one line per invalid variable and returns
// ok false; the caller exits with exitError.
func setup(scope config.Scope, lookup env, stderr io.Writer) (cfg *config.Config, log *slog.Logger, ok bool) {
	cfg, err := config.Load(lookup, scope)
	if err != nil {
		var errs config.Errors
		if errors.As(err, &errs) {
			for _, fe := range errs {
				_, _ = fmt.Fprintf(stderr, "papercuts-mcp: invalid configuration: %v\n", fe)
			}
		} else {
			_, _ = fmt.Fprintf(stderr, "papercuts-mcp: invalid configuration: %v\n", err)
		}
		return nil, nil, false
	}
	return cfg, newLogger(stderr, cfg), true
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseFlags parses args and requires exactly nargs positional arguments.
// When ok is false the caller returns code: 0 for -h, 2 for a usage error.
func parseFlags(fs *flag.FlagSet, args []string, nargs int) (code int, ok bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, false
		}
		// flag has already printed the error and the flag defaults.
		_, _ = fmt.Fprint(fs.Output(), usage)
		return exitUsage, false
	}
	if fs.NArg() != nargs {
		if nargs == 0 {
			return usageError(fs.Output(), "%s: unexpected argument %q", fs.Name(), fs.Arg(0)), false
		}
		return usageError(fs.Output(), "%s: want %d argument(s), got %d", fs.Name(), nargs, fs.NArg()), false
	}
	return exitOK, true
}

func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func usageError(stderr io.Writer, format string, args ...any) int {
	_, _ = fmt.Fprintf(stderr, "papercuts-mcp: "+format+"\n\n", args...)
	_, _ = fmt.Fprint(stderr, usage)
	return exitUsage
}

// fail prints a runtime error for command name and returns exitError.
func fail(stderr io.Writer, name string, err error) int {
	_, _ = fmt.Fprintf(stderr, "papercuts-mcp: %s: %v\n", name, err)
	return exitError
}
