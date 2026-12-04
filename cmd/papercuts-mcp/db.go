package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// migrationSource is the migration set the commands run. Tests replace it
// with fixtures.
var migrationSource = migrations.Embedded

// connectTimeout bounds the first ping, so an unreachable database fails
// the command instead of hanging it.
const connectTimeout = 30 * time.Second

// dbError is an error whose message is already redacted.
type dbError struct{ msg string }

func (e *dbError) Error() string { return e.msg }

// openPool opens a pool on the configured database and pings it. Its error
// names the connection failure and never contains the password.
func openPool(ctx context.Context, cfg *config.Config) (*pgxpool.Pool, error) {
	pcfg, err := pgxpool.ParseConfig(cfg.DatabaseURL.Reveal())
	if err != nil {
		return nil, parseError(cfg)
	}
	// The password can also come from PGPASSWORD or a passfile; this is the
	// one pgx resolved.
	secrets := []string{pcfg.ConnConfig.Password, cfg.DatabaseURL.Reveal()}
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err == nil {
		pctx, cancel := context.WithTimeout(ctx, connectTimeout)
		err = pool.Ping(pctx)
		cancel()
		if err != nil {
			pool.Close()
		}
	}
	if err != nil {
		return nil, connectError(cfg.RedactedDatabaseURL(), err, secrets...)
	}
	return pool, nil
}

// openConn opens a dedicated connection, outside any pool, for a command
// that holds a session advisory lock (docs/design/mvp.md § 6.4). appName is
// its application_name, so pg_stat_activity shows which backend holds the
// lock. Its error names the connection failure and never contains the
// password.
func openConn(ctx context.Context, cfg *config.Config, appName string) (*pgx.Conn, error) {
	ccfg, err := pgx.ParseConfig(cfg.DatabaseURL.Reveal())
	if err != nil {
		return nil, parseError(cfg)
	}
	ccfg.RuntimeParams["application_name"] = appName
	cctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, ccfg)
	if err != nil {
		return nil, connectError(cfg.RedactedDatabaseURL(), err, ccfg.Password, cfg.DatabaseURL.Reveal())
	}
	return conn, nil
}

// parseError reports that the configured database URL does not parse. It
// names the URL in redacted form only, because pgx's parse errors can quote
// the connection string.
func parseError(cfg *config.Config) error {
	return &dbError{msg: fmt.Sprintf("cannot parse %s (%s)", config.EnvDatabaseURL, cfg.RedactedDatabaseURL())}
}

// connectError formats a connection failure for the database at redactedURL,
// removing every non-empty secret from err's text.
func connectError(redactedURL string, err error, secrets ...string) error {
	msg := err.Error()
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "xxxxx")
		}
	}
	return &dbError{msg: fmt.Sprintf("cannot connect to the database at %s: %s", redactedURL, msg)}
}

// newRunner builds a migration runner over pool for the command's
// migration set. The returned close function closes the *sql.DB adapter,
// not the pool.
func newRunner(pool *pgxpool.Pool, opts migrations.Options) (*migrations.Runner, func(), error) {
	db := stdlib.OpenDBFromPool(pool)
	r, err := migrations.New(db, migrationSource(), opts)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return r, func() { _ = db.Close() }, nil
}

// errSchemaNewer is wrapped by migrateOnStartup when the database holds a
// migration this binary does not embed.
var errSchemaNewer = errors.New("the database schema is newer than this binary")

// migrateOnStartup is serve's migration step. With auto-migrate on it applies
// pending migrations; with it off it requires them to be current. Either way
// it refuses a database that is ahead of the binary. serve exits 1 on any
// error it returns.
func migrateOnStartup(ctx context.Context, cfg *config.Config, runner *migrations.Runner, log *slog.Logger) error {
	st, err := checkNotNewer(ctx, runner)
	if err != nil {
		return err
	}
	if !cfg.AutoMigrate {
		if len(st.Pending) > 0 {
			return fmt.Errorf("migration version(s) %s are pending and %s=false; run `papercuts-mcp migrate up` first",
				joinVersions(st.Pending), config.EnvAutoMigrate)
		}
		log.InfoContext(ctx, "database migrations are current")
		return nil
	}
	results, err := runner.Up(ctx)
	for _, r := range results {
		log.InfoContext(ctx, "applied database migration",
			slog.Int64("version", r.Version), slog.String("name", r.Name), slog.Duration("duration", r.Duration))
	}
	if err != nil {
		return err
	}
	if len(results) == 0 {
		log.InfoContext(ctx, "no database migrations pending")
	}
	// The first check ran without the migration lock: a newer binary may
	// have migrated past this one while Up waited for it.
	_, err = checkNotNewer(ctx, runner)
	return err
}

// checkNotNewer returns the migration state, or an error wrapping
// errSchemaNewer when the database is ahead of the binary.
func checkNotNewer(ctx context.Context, runner *migrations.Runner) (migrations.State, error) {
	st, err := runner.State(ctx)
	if err != nil {
		return st, fmt.Errorf("check migrations: %w", err)
	}
	if len(st.Unknown) > 0 {
		return st, fmt.Errorf("%w: it has migration version(s) %s applied, which this binary does not include; run a newer papercuts-mcp",
			errSchemaNewer, joinVersions(st.Unknown))
	}
	return st, nil
}

func joinVersions(vs []int64) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = fmt.Sprintf("%04d", v)
	}
	return strings.Join(parts, ", ")
}

// closer is the cleanup for resources a command opened.
type closer func()

// openRunner opens the pool and a runner on it. The returned closer closes
// both.
func openRunner(ctx context.Context, cfg *config.Config, opts migrations.Options) (*pgxpool.Pool, *migrations.Runner, closer, error) {
	pool, err := openPool(ctx, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	runner, closeDB, err := newRunner(pool, opts)
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	return pool, runner, func() { closeDB(); pool.Close() }, nil
}
