//go:build integration

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// fixtureSource is a migration set of SQL bodies; body i is version i+1.
func fixtureSource(ups ...string) func() migrations.Source {
	fs := fstest.MapFS{}
	for i, up := range ups {
		v := i + 1
		fs[fmt.Sprintf("%04d_step%d.sql", v, v)] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
			"-- +goose Up\n%s\n-- +goose Down\nDROP TABLE IF EXISTS t%d;\n", up, v))}
	}
	return func() migrations.Source { return migrations.Source{FS: fs} }
}

// useSource makes the commands run src for the rest of the test.
func useSource(t *testing.T, src func() migrations.Source) {
	t.Helper()
	old := migrationSource
	migrationSource = src
	t.Cleanup(func() { migrationSource = old })
}

// startup is what serve has before its migration step: the config, a pool,
// and a runner over the current migration source.
type startup struct {
	cfg    *config.Config
	runner *migrations.Runner
	pool   *pgxpool.Pool
}

func newStartup(t *testing.T, dbURL string, kv map[string]string) startup {
	t.Helper()
	env := map[string]string{"PAPERCUTS_DATABASE_URL": dbURL}
	for k, v := range kv {
		env[k] = v
	}
	cfg, err := config.Load(lookupOf(env), config.ScopeFull)
	if err != nil {
		t.Fatal(err)
	}
	pool, runner, closeAll, err := openRunner(context.Background(), cfg,
		migrations.Options{EmbeddingDimensions: cfg.Embedding.Dimensions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeAll)
	return startup{cfg: cfg, runner: runner, pool: pool}
}

func (s startup) migrate(t *testing.T) error {
	t.Helper()
	return migrateOnStartup(context.Background(), s.cfg, s.runner, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func (s startup) current(t *testing.T) bool {
	t.Helper()
	ok, err := s.runner.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func appliedCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	err := pool.QueryRow(context.Background(),
		"SELECT count(*) FROM goose_db_version WHERE version_id > 0").Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestServeAutoMigrates(t *testing.T) {
	for name, kv := range map[string]map[string]string{
		"unset": nil,
		"true":  {"PAPERCUTS_AUTO_MIGRATE": "true"},
	} {
		s := newStartup(t, testdb.EmptyURL(t), kv)
		if err := s.migrate(t); err != nil {
			t.Errorf("auto-migrate %s: %v", name, err)
		}
		if !s.current(t) {
			t.Errorf("auto-migrate %s: migrations are not current after startup", name)
		}
	}
}

// embeddedCount returns the number of migrations the commands run.
func embeddedCount(t *testing.T) int {
	t.Helper()
	st, err := newStartup(t, testdb.EmptyURL(t), nil).runner.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(st.Pending)
}

func TestServeLogsMigrations(t *testing.T) {
	s := newStartup(t, testdb.EmptyURL(t), nil)
	// One line per applied migration, then one saying none are pending.
	for _, want := range []int{embeddedCount(t), 1} {
		var buf bytes.Buffer
		err := migrateOnStartup(context.Background(), s.cfg, s.runner, slog.New(slog.NewJSONHandler(&buf, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(buf.String(), `"level":"INFO"`); got != want {
			t.Errorf("startup logged %d info lines, want %d: %s", got, want, buf.String())
		}
	}
}

func TestServeAutoMigrateDisabled(t *testing.T) {
	s := newStartup(t, testdb.EmptyURL(t), map[string]string{"PAPERCUTS_AUTO_MIGRATE": "false"})
	err := s.migrate(t)
	if err == nil || !strings.Contains(err.Error(), "papercuts-mcp migrate up") {
		t.Errorf("flag off with migrations pending: err = %v, want one naming `papercuts-mcp migrate up`", err)
	}
	if n := appliedCount(t, s.pool); n != 0 {
		t.Errorf("flag off applied %d migrations", n)
	}

	if _, err := s.runner.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(t); err != nil {
		t.Errorf("flag off with migrations current: %v", err)
	}
}

func TestServeExitsOnMigrationFailure(t *testing.T) {
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);", "THIS IS NOT SQL;"))
	dbURL := testdb.EmptyURL(t)

	s := newStartup(t, dbURL, nil)
	err := s.migrate(t)
	var me *migrations.MigrationError
	if !errors.As(err, &me) || me.Version != 2 || !strings.Contains(err.Error(), "0002") {
		t.Errorf("startup error = %v, want one naming version 0002", err)
	}

	code, _, stderr := runWith([]string{"serve"}, map[string]string{"PAPERCUTS_DATABASE_URL": dbURL})
	if code != 1 || !strings.Contains(stderr, "papercuts-mcp: serve: migration 0002") {
		t.Errorf("serve = %d, stderr %q; want exit 1 naming migration 0002", code, stderr)
	}
}

func TestServeRefusesNewerSchema(t *testing.T) {
	dbURL := testdb.EmptyURL(t)
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);", "CREATE TABLE t2 (x int);"))
	newer := newStartup(t, dbURL, nil)
	if _, err := newer.runner.Up(context.Background()); err != nil {
		t.Fatal(err)
	}

	useSource(t, fixtureSource("CREATE TABLE t1 (x int);"))
	for _, auto := range []string{"true", "false"} {
		s := newStartup(t, dbURL, map[string]string{"PAPERCUTS_AUTO_MIGRATE": auto})
		err := s.migrate(t)
		if !errors.Is(err, errSchemaNewer) || !strings.Contains(err.Error(), "schema is newer than this binary") {
			t.Errorf("auto-migrate %s: err = %v, want the schema-newer error", auto, err)
		}
	}
}

func TestServeRefusesSchemaMigratedDuringStartup(t *testing.T) {
	// The step records version 0099 as applied, standing in for a newer
	// binary that migrates while this one waits for the migration lock, after
	// its first newer-schema check passed.
	useSource(t, fixtureSource(
		"CREATE TABLE t1 (x int); INSERT INTO goose_db_version (version_id, is_applied) VALUES (99, true);"))
	s := newStartup(t, testdb.EmptyURL(t), nil)
	err := s.migrate(t)
	if !errors.Is(err, errSchemaNewer) || !strings.Contains(err.Error(), "0099") {
		t.Errorf("startup err = %v, want the schema-newer error naming 0099", err)
	}
}

var statusLine = regexp.MustCompile(`(?m)^(\d{4})\s+(\S+)\s+(applied|pending)$`)

// statuses runs migrate status and returns the state per version.
func statuses(t *testing.T, kv map[string]string) map[string]string {
	t.Helper()
	code, stdout, stderr := runWith([]string{"migrate", "status"}, kv)
	if code != 0 {
		t.Fatalf("migrate status = %d, stderr %q", code, stderr)
	}
	out := map[string]string{}
	for _, m := range statusLine.FindAllStringSubmatch(stdout, -1) {
		out[m[1]+"_"+m[2]] = m[3]
	}
	return out
}

func TestMigrateCommands(t *testing.T) {
	kv := map[string]string{"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t)}
	if got := statuses(t, kv); got["0001_init"] != "pending" || got["0002_embedding"] != "pending" || len(got) != embeddedCount(t) {
		t.Errorf("status before up = %v", got)
	}
	code, stdout, stderr := runWith([]string{"migrate", "up"}, kv)
	if code != 0 || !strings.Contains(stdout, "applied 0001_init") || !strings.Contains(stdout, "applied 0002_embedding") {
		t.Errorf("migrate up = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if got := statuses(t, kv); got["0001_init"] != "applied" || got["0002_embedding"] != "applied" {
		t.Errorf("status after up = %v", got)
	}
	code, stdout, _ = runWith([]string{"migrate", "up"}, kv)
	if code != 0 || stdout != "no migrations pending\n" {
		t.Errorf("second migrate up = %d, stdout %q", code, stdout)
	}
}

func TestMigrateUpStopsOnFailure(t *testing.T) {
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);", "THIS IS NOT SQL;"))
	kv := map[string]string{"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t)}
	code, stdout, stderr := runWith([]string{"migrate", "up"}, kv)
	if code != 1 || !strings.Contains(stdout, "applied 0001_step1") || strings.Contains(stdout, "0002") ||
		!strings.Contains(stderr, "papercuts-mcp: migrate up: migration 0002") {
		t.Errorf("migrate up = %d, stdout %q, stderr %q; want exit 1, 0001 applied, and an error naming migration 0002",
			code, stdout, stderr)
	}
	if got := statuses(t, kv); got["0001_step1"] != "applied" || got["0002_step2"] != "pending" {
		t.Errorf("status after the failed up = %v", got)
	}
}

func TestMigrateDownAndStatusNeedNoEmbeddingConfig(t *testing.T) {
	dbURL := testdb.EmptyURL(t)
	for name, dims := range map[string]*string{"unset": nil, "abc": ptr("abc")} {
		upEnv := map[string]string{"PAPERCUTS_DATABASE_URL": dbURL, "EMBEDDING_DIMENSIONS": "768"}
		if code, _, stderr := runWith([]string{"migrate", "up"}, upEnv); code != 0 {
			t.Fatalf("%s: migrate up = %d, stderr %q", name, code, stderr)
		}
		kv := map[string]string{"PAPERCUTS_DATABASE_URL": dbURL}
		if dims != nil {
			kv["EMBEDDING_DIMENSIONS"] = *dims
		}
		if got := statuses(t, kv)["0002_embedding"]; got != "applied" {
			t.Errorf("%s: status lists 0002 as %q, want applied", name, got)
		}
		// 0003 sits on top of 0002 and needs no embedding config either.
		code, stdout, stderr := runWith([]string{"migrate", "down"}, kv)
		if code != 0 || !strings.Contains(stdout, "rolled back 0003_root_cause") {
			t.Errorf("%s: migrate down = %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
		code, stdout, stderr = runWith([]string{"migrate", "down"}, kv)
		if code != 0 || !strings.Contains(stdout, "rolled back 0002_embedding") {
			t.Errorf("%s: migrate down = %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
		if got := statuses(t, kv)["0002_embedding"]; got != "pending" {
			t.Errorf("%s: status after down lists 0002 as %q, want pending", name, got)
		}
	}
}

func TestMigrateDownWithNothingApplied(t *testing.T) {
	kv := map[string]string{"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t)}
	code, stdout, stderr := runWith([]string{"migrate", "down"}, kv)
	if code != 0 || stdout != "no migration to roll back\n" {
		t.Errorf("migrate down = %d, stdout %q, stderr %q; want exit 0 and no migration to roll back", code, stdout, stderr)
	}
}

func TestMigrateStatusOnNewerSchema(t *testing.T) {
	kv := map[string]string{"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t)}
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);", "CREATE TABLE t2 (x int);"))
	if code, _, stderr := runWith([]string{"migrate", "up"}, kv); code != 0 {
		t.Fatalf("migrate up = %d, stderr %q", code, stderr)
	}
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);"))
	code, stdout, stderr := runWith([]string{"migrate", "status"}, kv)
	if code != 0 {
		t.Fatalf("migrate status = %d, stderr %q", code, stderr)
	}
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`(?m)^0001\s+step1\s+applied$`),
		regexp.MustCompile(`(?m)^0002\s+\?\s+applied \(not in this binary\)$`),
	} {
		if !want.MatchString(stdout) {
			t.Errorf("migrate status output %q does not match %s", stdout, want)
		}
	}
}

func TestMigrateDownOnNewerSchema(t *testing.T) {
	kv := map[string]string{"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t)}
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);", "CREATE TABLE t2 (x int);"))
	if code, _, stderr := runWith([]string{"migrate", "up"}, kv); code != 0 {
		t.Fatalf("migrate up = %d, stderr %q", code, stderr)
	}
	useSource(t, fixtureSource("CREATE TABLE t1 (x int);"))
	code, stdout, stderr := runWith([]string{"migrate", "down"}, kv)
	want := "papercuts-mcp: migrate down: cannot roll back migration 0002: it is not in this binary; run a newer papercuts-mcp"
	if code != 1 || !strings.Contains(stderr, want) || stdout != "" {
		t.Errorf("migrate down = %d, stdout %q, stderr %q; want exit 1 and %q", code, stdout, stderr, want)
	}
}

func ptr(s string) *string { return &s }
