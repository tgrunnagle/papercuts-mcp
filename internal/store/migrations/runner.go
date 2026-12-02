// Package migrations holds the embedded database migrations and the runner
// that applies them with goose (docs/design/mvp.md § 2 D4, § 5, § 6.4).
//
// Migrations are frozen once merged: goose records versions, not file
// contents, so an edit to an applied migration is silently skipped. Schema
// changes are new migrations.
package migrations

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// versionTable is goose's bookkeeping table.
const versionTable = goose.DefaultTablename

// Options are the values the migrations are registered with. A migration
// never reads the environment; whatever it needs arrives here.
type Options struct {
	// EmbeddingDimensions is the vector dimension migration 0002 creates the
	// embedding column with. Zero means none was supplied: the up step of
	// 0002 then fails, while its down step and every status check still work.
	EmbeddingDimensions int
}

// Source is a migration set: SQL files in FS plus Go migrations built from
// the Options. Production uses Embedded; tests can supply fixtures.
type Source struct {
	// FS holds the SQL migrations, named <version>_<name>.sql. It may be nil.
	FS fs.FS
	// Go builds the Go migrations. It may be nil.
	Go func(Options) []GoMigration
}

// GoMigration is a migration written in Go. Each step runs in a transaction.
type GoMigration struct {
	Version int64
	Name    string
	Up      func(ctx context.Context, tx *sql.Tx) error
	Down    func(ctx context.Context, tx *sql.Tx) error
}

// Result is one migration that was applied or rolled back.
type Result struct {
	Version  int64
	Name     string
	Duration time.Duration
}

// String formats the result as "0001_init (12ms)".
func (r Result) String() string {
	return fmt.Sprintf("%04d_%s (%s)", r.Version, r.Name, r.Duration.Round(time.Millisecond))
}

// Status is the state of one migration.
type Status struct {
	Version int64
	// Name is empty for an applied version this runner does not embed.
	Name    string
	Applied bool
	// Unknown is true for an applied version this runner does not embed: the
	// database is ahead of the binary.
	Unknown bool
}

// State compares the database with the runner's migration set.
type State struct {
	// Pending lists the embedded versions that are not applied, ascending.
	Pending []int64
	// Unknown lists the applied versions the runner does not embed,
	// ascending. When it is not empty the database is ahead of the binary.
	Unknown []int64
}

// Current reports whether no embedded migration is pending and the database
// is not ahead of the binary.
func (s State) Current() bool { return len(s.Pending) == 0 && len(s.Unknown) == 0 }

// MigrationError reports a migration that failed. Every migration before it
// in the same run was applied (or rolled back) and stays so.
type MigrationError struct {
	Version   int64
	Name      string
	Direction string // "up" or "down"
	Err       error
}

func (e *MigrationError) Error() string {
	return fmt.Sprintf("migration %04d_%s failed (%s): %v", e.Version, e.Name, e.Direction, e.Err)
}

func (e *MigrationError) Unwrap() error { return e.Err }

// Runner applies, rolls back, and inspects one migration set against one
// database. Up and Down hold goose's Postgres session advisory lock while they
// run, so concurrent runners on one database apply each migration once.
type Runner struct {
	db       *sql.DB
	provider *goose.Provider
	names    map[int64]string
	versions []int64 // embedded, ascending
}

// New builds a runner for src on db. The caller keeps ownership of db.
func New(db *sql.DB, src Source, opts Options) (*Runner, error) {
	locker, err := lock.NewPostgresSessionLocker(
		// Poll every second for up to five minutes, so a second process
		// starting alongside the first waits for it instead of failing.
		lock.WithLockTimeout(1, 300),
	)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	var gms []*goose.Migration
	if src.Go != nil {
		for _, m := range src.Go(opts) {
			names[m.Version] = m.Name
			gms = append(gms, goose.NewGoMigration(m.Version,
				&goose.GoFunc{RunTx: m.Up}, &goose.GoFunc{RunTx: m.Down}))
		}
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, src.FS,
		goose.WithSessionLocker(locker),
		goose.WithDisableGlobalRegistry(true),
		goose.WithGoMigrations(gms...),
		goose.WithLogger(goose.NopLogger()),
	)
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}
	r := &Runner{db: db, provider: p, names: names}
	for _, s := range p.ListSources() {
		r.versions = append(r.versions, s.Version)
		if s.Path != "" {
			r.names[s.Version] = nameFromPath(s.Path)
		}
	}
	return r, nil
}

// nameFromPath turns "0001_init.sql" into "init".
func nameFromPath(p string) string {
	base := strings.TrimSuffix(path.Base(p), path.Ext(p))
	if _, name, ok := strings.Cut(base, "_"); ok {
		return name
	}
	return base
}

// Up applies every pending migration in order and returns those it applied.
// On failure it returns the ones applied before the failure and a
// *MigrationError naming the failing version.
func (r *Runner) Up(ctx context.Context) ([]Result, error) {
	res, err := r.provider.Up(ctx)
	return r.results(completed(res, err)), r.wrap(err)
}

// Down rolls back the most recently applied migration. It returns nil and no
// error when nothing is applied, and an error naming the version when the
// newest applied migration is not in the runner's set.
func (r *Runner) Down(ctx context.Context) (*Result, error) {
	res, err := r.provider.Down(ctx)
	if errors.Is(err, goose.ErrNoNextVersion) {
		return nil, nil
	}
	if err != nil {
		return nil, r.downError(ctx, err)
	}
	out := r.results([]*goose.MigrationResult{res})
	return &out[0], nil
}

// DownTo rolls back every applied migration above version, newest first. It
// rolls back nothing when one of them is not in the runner's set.
func (r *Runner) DownTo(ctx context.Context, version int64) ([]Result, error) {
	res, err := r.provider.DownTo(ctx, version)
	return r.results(completed(res, err)), r.downError(ctx, err)
}

// downError explains goose's bare "version not found": the database holds a
// migration the runner does not embed, so it cannot be rolled back.
func (r *Runner) downError(ctx context.Context, err error) error {
	if !errors.Is(err, goose.ErrVersionNotFound) {
		return r.wrap(err)
	}
	st, serr := r.State(ctx)
	if serr != nil || len(st.Unknown) == 0 {
		return err
	}
	return fmt.Errorf("cannot roll back migration %04d: it is not in this binary; run a newer papercuts-mcp",
		st.Unknown[len(st.Unknown)-1])
}

// State compares the applied versions with the embedded ones. It applies no
// migration and takes no migration lock; on an empty database it may create
// goose's version table.
func (r *Runner) State(ctx context.Context) (State, error) {
	applied, err := r.applied(ctx)
	if err != nil {
		return State{}, err
	}
	st := State{Unknown: r.unknown(applied)}
	for _, v := range r.versions {
		if !applied[v] {
			st.Pending = append(st.Pending, v)
		}
	}
	return st, nil
}

// Current reports whether the migrations are current: no embedded migration
// is pending and the database holds no applied version the runner does not
// embed. It applies no migration and takes no migration lock.
func (r *Runner) Current(ctx context.Context) (bool, error) {
	st, err := r.State(ctx)
	if err != nil {
		return false, err
	}
	return st.Current(), nil
}

// Status lists every embedded migration as applied or pending, followed by
// any applied version the runner does not embed, ordered by version.
func (r *Runner) Status(ctx context.Context) ([]Status, error) {
	applied, err := r.applied(ctx)
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, v := range r.versions {
		out = append(out, Status{Version: v, Name: r.names[v], Applied: applied[v]})
	}
	for _, v := range r.unknown(applied) {
		out = append(out, Status{Version: v, Applied: true, Unknown: true})
	}
	slices.SortFunc(out, func(a, b Status) int { return cmp.Compare(a.Version, b.Version) })
	return out, nil
}

// unknown returns the applied versions the runner does not embed, ascending.
func (r *Runner) unknown(applied map[int64]bool) []int64 {
	var out []int64
	for v := range applied {
		if _, ok := r.names[v]; !ok {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// applied returns the set of applied versions, excluding goose's version 0.
func (r *Runner) applied(ctx context.Context) (map[int64]bool, error) {
	// GetVersions creates the version table if it is missing and, unlike
	// Status, takes no lock.
	if _, _, err := r.provider.GetVersions(ctx); err != nil {
		return nil, fmt.Errorf("read migration versions: %w", err)
	}
	rows, err := r.db.QueryContext(ctx,
		"SELECT DISTINCT version_id FROM "+versionTable+" WHERE is_applied AND version_id > 0")
	if err != nil {
		return nil, fmt.Errorf("read migration versions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]bool{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("read migration versions: %w", err)
		}
		out[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read migration versions: %w", err)
	}
	return out, nil
}

// completed returns the migrations a run completed: res on success, and the
// ones before the failure on a partial error.
func completed(res []*goose.MigrationResult, err error) []*goose.MigrationResult {
	var pe *goose.PartialError
	if errors.As(err, &pe) {
		return pe.Applied
	}
	return res
}

func (r *Runner) results(in []*goose.MigrationResult) []Result {
	out := make([]Result, 0, len(in))
	for _, m := range in {
		if m == nil || m.Source == nil {
			continue
		}
		out = append(out, Result{Version: m.Source.Version, Name: r.names[m.Source.Version], Duration: m.Duration})
	}
	return out
}

// wrap turns goose's partial error into a *MigrationError naming the failing
// version.
func (r *Runner) wrap(err error) error {
	if err == nil {
		return nil
	}
	var pe *goose.PartialError
	if errors.As(err, &pe) && pe.Failed != nil && pe.Failed.Source != nil {
		v := pe.Failed.Source.Version
		return &MigrationError{Version: v, Name: r.names[v], Direction: pe.Failed.Direction, Err: pe.Err}
	}
	return err
}
