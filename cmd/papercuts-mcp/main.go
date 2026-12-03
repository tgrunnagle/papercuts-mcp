// Command papercuts-mcp is the papercuts MCP server and its maintenance commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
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
  serve                     run the MCP server (the default)
  migrate up|down|status    apply, roll back, or show database migrations
  reembed [--dims N]        re-embed every papercut, optionally changing the vector dimension
  reindex                   rebuild the search projection
  healthcheck               check that a local server answers /healthz
  version                   print the version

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
		return simple("healthcheck", config.ScopeBase, args, lookup, stderr)
	case "version":
		return printVersion(args, lookup, stdout, stderr)
	case "help", "-h", "-help", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	default:
		return usageError(stderr, "unknown command %q", name)
	}
}

func serve(args []string, lookup env, stderr io.Writer) int {
	if code, ok := parseFlags(newFlagSet("serve", stderr), args, 0); !ok {
		return code
	}
	cfg, log, ok := setup(config.ScopeFull, lookup, stderr)
	if !ok {
		return exitError
	}
	ctx := context.Background()
	if n, ok := httpserver.BindNotice(cfg.HTTPAddr, cfg.PublishHost); ok {
		log.Log(ctx, n.Level, n.Message, slog.String("addr", cfg.HTTPAddr))
	}
	_, runner, closeAll, err := openRunner(ctx, cfg, migrations.Options{EmbeddingDimensions: cfg.Embedding.Dimensions})
	if err != nil {
		return fail(stderr, "serve", err)
	}
	defer closeAll()
	if err := migrateOnStartup(ctx, cfg, runner, log); err != nil {
		return fail(stderr, "serve", err)
	}
	return notImplemented(stderr, "serve")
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

func reembed(args []string, lookup env, stderr io.Writer) int {
	fs := newFlagSet("reembed", stderr)
	dims := fs.Int("dims", 0, fmt.Sprintf("change the vector column to `N` dimensions (1 to %d) before re-embedding", config.MaxEmbeddingDimensions))
	if code, ok := parseFlags(fs, args, 0); !ok {
		return code
	}
	if isSet(fs, "dims") && (*dims < 1 || *dims > config.MaxEmbeddingDimensions) {
		return usageError(stderr, "reembed: --dims must be from 1 to %d, got %d", config.MaxEmbeddingDimensions, *dims)
	}
	if _, _, ok := setup(config.ScopeFull, lookup, stderr); !ok {
		return exitError
	}
	return notImplemented(stderr, "reembed")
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
	conn, err := openConn(ctx, cfg)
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

// simple runs a command that takes no arguments.
func simple(name string, scope config.Scope, args []string, lookup env, stderr io.Writer) int {
	if code, ok := parseFlags(newFlagSet(name, stderr), args, 0); !ok {
		return code
	}
	if _, _, ok := setup(scope, lookup, stderr); !ok {
		return exitError
	}
	return notImplemented(stderr, name)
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

func notImplemented(stderr io.Writer, name string) int {
	_, _ = fmt.Fprintf(stderr, "%s: not implemented\n", name)
	return exitError
}
