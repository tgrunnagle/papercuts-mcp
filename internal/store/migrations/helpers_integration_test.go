//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// Postgres error codes the tests expect.
const (
	codeCheck      = "23514" // check_violation
	codeForeignKey = "23503" // foreign_key_violation
	codeNotNull    = "23502" // not_null_violation
	codeRestrict   = "23001" // restrict_violation, raised by the insert-only trigger
)

// fixture builds a migration source from SQL bodies; body i becomes version
// i+1. Each body is the up step; the down step drops table t<version>.
func fixture(ups ...string) migrations.Source {
	fs := fstest.MapFS{}
	for i, up := range ups {
		v := i + 1
		fs[fmt.Sprintf("%04d_step%d.sql", v, v)] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
			"-- +goose Up\n%s\n-- +goose Down\nDROP TABLE IF EXISTS t%d;\n", up, v))}
	}
	return migrations.Source{FS: fs}
}

// createTables is a fixture of n migrations, each creating table t<version>.
func createTables(n int) migrations.Source {
	ups := make([]string, n)
	for i := range ups {
		ups[i] = fmt.Sprintf("CREATE TABLE t%d (x int);", i+1)
	}
	return fixture(ups...)
}

func sqlDB(t *testing.T, pool *pgxpool.Pool) *sql.DB {
	t.Helper()
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func runner(t *testing.T, pool *pgxpool.Pool, src migrations.Source, opts migrations.Options) *migrations.Runner {
	t.Helper()
	r, err := migrations.New(sqlDB(t, pool), src, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// production is the embedded migration set at dimension dims.
func production(t *testing.T, pool *pgxpool.Pool, dims int) *migrations.Runner {
	t.Helper()
	return runner(t, pool, migrations.Embedded(), migrations.Options{EmbeddingDimensions: dims})
}

func up(t *testing.T, r *migrations.Runner) []migrations.Result {
	t.Helper()
	res, err := r.Up(context.Background())
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	return res
}

// appliedVersions reads goose's version table directly, ascending. It is
// empty when the table does not exist yet.
func appliedVersions(t *testing.T, pool *pgxpool.Pool) []int64 {
	t.Helper()
	if !tableExists(t, pool, "goose_db_version") {
		return nil
	}
	rows, err := pool.Query(context.Background(),
		"SELECT version_id FROM goose_db_version WHERE version_id > 0 ORDER BY version_id")
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func versionsOf(res []migrations.Result) []int64 {
	out := make([]int64, len(res))
	for i, r := range res {
		out[i] = r.Version
	}
	return out
}

func tableExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// columnType returns the column's type, or "" when the table exists and the
// column does not. Any other failure fails the test.
func columnType(t *testing.T, pool *pgxpool.Pool, table, column string) string {
	t.Helper()
	var typ string
	err := pool.QueryRow(context.Background(), `
		SELECT format_type(atttypid, atttypmod) FROM pg_attribute
		WHERE attrelid = $1::regclass AND attname = $2 AND NOT attisdropped`, table, column).Scan(&typ)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("column type of %s.%s: %v", table, column, err)
	}
	return typ
}

// embeddedVersions returns the versions of the production migrations.
func embeddedVersions(t *testing.T) []int64 {
	t.Helper()
	st, err := production(t, testdb.Empty(t), 0).State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st.Pending
}

func exec(t *testing.T, pool *pgxpool.Pool, stmt string, args ...any) error {
	t.Helper()
	_, err := pool.Exec(context.Background(), stmt, args...)
	return err
}

func mustExec(t *testing.T, pool *pgxpool.Pool, stmt string, args ...any) {
	t.Helper()
	if err := exec(t, pool, stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

// wantCode fails unless err is a Postgres error with code.
func wantCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		t.Errorf("%s: err = %v, want Postgres error %s", what, err, code)
		return
	}
	if pe.Code != code {
		t.Errorf("%s: code %s (%s), want %s", what, pe.Code, pe.Message, code)
	}
}

// newPapercut inserts a papercut with its metadata and search rows and
// returns its id.
func newPapercut(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	ctx := context.Background()
	var id int64
	if err := pool.QueryRow(ctx,
		"INSERT INTO papercuts (title, description) VALUES ('a title', 'a description') RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, "INSERT INTO papercut_metadata (papercut_id) VALUES ($1)", id)
	mustExec(t, pool, "INSERT INTO papercut_search (papercut_id, last_seen_at, search_tsv) VALUES ($1, now(), to_tsvector('simple', 'a title'))", id)
	return id
}

// newRecord inserts only a papercuts row and returns its id.
func newRecord(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		"INSERT INTO papercuts (title, description) VALUES ('a title', 'a description') RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// snapshot lists the public schema's columns, constraints, indexes,
// triggers, and enum values, one per line, so two schemas can be compared.
func snapshot(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	queries := []string{
		`SELECT 'column ' || c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
		        || CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
		        || CASE WHEN a.attidentity <> '' THEN ' identity ' || a.attidentity::text ELSE '' END
		        || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
		   FROM pg_attribute a
		   JOIN pg_class c ON c.oid = a.attrelid
		   LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		  WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r'
		    AND c.relname <> 'goose_db_version' AND a.attnum > 0 AND NOT a.attisdropped`,
		`SELECT 'constraint ' || conrelid::regclass || ' ' || pg_get_constraintdef(oid)
		   FROM pg_constraint WHERE connamespace = 'public'::regnamespace AND conrelid <> 0
		    AND conrelid <> 'goose_db_version'::regclass`,
		`SELECT 'index ' || indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`,
		`SELECT 'trigger ' || tgrelid::regclass || ' ' || pg_get_triggerdef(oid)
		   FROM pg_trigger WHERE NOT tgisinternal`,
		`SELECT 'enum ' || t.typname || ' ' || string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder)
		   FROM pg_enum e JOIN pg_type t ON t.oid = e.enumtypid GROUP BY t.typname`,
	}
	var out []string
	for _, q := range queries {
		rows, err := pool.Query(context.Background(), q)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

// withPrefix returns the lines that start with prefix and contain every
// string in contains.
func withPrefix(lines []string, prefix string, contains ...string) []string {
	var out []string
next:
	for _, l := range lines {
		if !strings.HasPrefix(l, prefix) {
			continue
		}
		for _, c := range contains {
			if !strings.Contains(l, c) {
				continue next
			}
		}
		out = append(out, l)
	}
	return out
}
