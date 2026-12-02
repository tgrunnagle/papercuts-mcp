//go:build integration

package testdb_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

func TestNewReturnsMigratedDatabase(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{})

	var exts []string
	rows, err := pool.Query(ctx, "SELECT extname FROM pg_extension WHERE extname IN ('vector', 'pg_trgm') ORDER BY extname")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			t.Fatal(err)
		}
		exts = append(exts, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(exts) != 2 || exts[0] != "pg_trgm" || exts[1] != "vector" {
		t.Errorf("extensions = %v, want [pg_trgm vector]", exts)
	}

	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	r, err := migrations.New(db, migrations.Embedded(), migrations.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := r.Current(ctx); err != nil || !ok {
		t.Errorf("Current = %v, %v; want true", ok, err)
	}
}

func TestDatabasesAreIsolated(t *testing.T) {
	ctx := context.Background()
	a := testdb.New(t, migrations.Options{})
	b := testdb.New(t, migrations.Options{})

	var nameA, nameB string
	if err := a.QueryRow(ctx, "SELECT current_database()").Scan(&nameA); err != nil {
		t.Fatal(err)
	}
	if err := b.QueryRow(ctx, "SELECT current_database()").Scan(&nameB); err != nil {
		t.Fatal(err)
	}
	if nameA == nameB {
		t.Fatalf("both pools are on database %q", nameA)
	}

	if _, err := a.Exec(ctx, "CREATE TABLE only_in_a (x int); INSERT INTO only_in_a VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	var found bool
	if err := b.QueryRow(ctx, "SELECT to_regclass('only_in_a') IS NOT NULL").Scan(&found); err != nil {
		t.Fatal(err)
	}
	if found {
		t.Error("a table created through one pool is visible through the other")
	}
}
