//go:build integration

package migrations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

func TestUpIsIdempotent(t *testing.T) {
	pool := testdb.Empty(t)
	r := production(t, pool, 768)

	first := up(t, r)
	if got, want := versionsOf(first), embeddedVersions(t); !slices.Equal(got, want) {
		t.Fatalf("first up applied %v, want %v", got, want)
	}
	before := appliedVersions(t, pool)

	if second := up(t, production(t, pool, 768)); len(second) != 0 {
		t.Errorf("second up applied %v, want nothing", versionsOf(second))
	}
	if after := appliedVersions(t, pool); !slices.Equal(before, after) {
		t.Errorf("applied versions changed from %v to %v", before, after)
	}
}

func TestDownRollsBackOne(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Empty(t)
	r := runner(t, pool, createTables(2), migrations.Options{})
	up(t, r)

	res, err := r.Down(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.Version != 2 {
		t.Fatalf("down rolled back %v, want version 2", res)
	}
	if got := appliedVersions(t, pool); !slices.Equal(got, []int64{1}) {
		t.Errorf("applied after down = %v, want [1]", got)
	}
	if !tableExists(t, pool, "t1") || tableExists(t, pool, "t2") {
		t.Error("down did not roll back exactly t2")
	}

	up(t, r)
	if ok, err := r.Current(ctx); err != nil || !ok {
		t.Errorf("Current after down then up = %v, %v; want true", ok, err)
	}
}

func TestDownWithNothingApplied(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Empty(t)
	r := runner(t, pool, createTables(1), migrations.Options{})
	for _, when := range []string{"on an empty database", "after rolling everything back"} {
		res, err := r.Down(ctx)
		if res != nil || err != nil {
			t.Errorf("down %s = %v, %v; want nil, nil", when, res, err)
		}
		up(t, r)
		if _, err := r.Down(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDownOnNewerSchema(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Empty(t)
	up(t, runner(t, pool, createTables(3), migrations.Options{}))
	older := runner(t, pool, createTables(2), migrations.Options{})

	res, err := older.Down(ctx)
	if res != nil || err == nil || !strings.Contains(err.Error(), "cannot roll back migration 0003: it is not in this binary") {
		t.Errorf("down = %v, %v; want an error naming 0003", res, err)
	}
	downTo, err := older.DownTo(ctx, 0)
	if len(downTo) != 0 || err == nil || !strings.Contains(err.Error(), "cannot roll back migration 0003") {
		t.Errorf("down to 0 = %v, %v; want nothing rolled back and an error naming 0003", downTo, err)
	}
	if got := appliedVersions(t, pool); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Errorf("applied versions = %v, want [1 2 3]", got)
	}
}

func TestConcurrentUpAppliesOnce(t *testing.T) {
	url := testdb.EmptyURL(t)
	// Each step sleeps so the two runners overlap; a second application of
	// either step would fail on CREATE TABLE.
	src := fixture(
		"SELECT pg_sleep(0.5); CREATE TABLE t1 (x int);",
		"SELECT pg_sleep(0.5); CREATE TABLE t2 (x int);",
	)
	runners := make([]*migrations.Runner, 2)
	var pool *pgxpool.Pool
	for i := range runners {
		p, err := pgxpool.New(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		pool = p
		runners[i] = runner(t, p, src, migrations.Options{})
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, len(runners))
	applied := make([][]migrations.Result, len(runners))
	for i, r := range runners {
		wg.Go(func() {
			<-start
			applied[i], errs[i] = r.Up(context.Background())
		})
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("runner %d: %v", i, err)
		}
	}
	all := append(versionsOf(applied[0]), versionsOf(applied[1])...)
	slices.Sort(all)
	if !slices.Equal(all, []int64{1, 2}) {
		t.Errorf("the runners applied %v between them, want each of [1 2] once", all)
	}
	var rows int
	if err := pool.QueryRow(context.Background(),
		"SELECT count(*) FROM goose_db_version WHERE version_id > 0").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Errorf("goose_db_version has %d rows for versions above 0, want 2", rows)
	}
}

func TestFailedMigrationStops(t *testing.T) {
	pool := testdb.Empty(t)
	r := runner(t, pool, fixture(
		"CREATE TABLE t1 (x int);",
		"CREATE TABLE t2 (x int); THIS IS NOT SQL;",
		"CREATE TABLE t3 (x int);",
	), migrations.Options{})

	res, err := r.Up(context.Background())
	var me *migrations.MigrationError
	if !errors.As(err, &me) || me.Version != 2 {
		t.Fatalf("up error = %v, want a MigrationError for version 2", err)
	}
	if !strings.Contains(err.Error(), "0002") {
		t.Errorf("error %q does not name version 0002", err)
	}
	if got := versionsOf(res); !slices.Equal(got, []int64{1}) {
		t.Errorf("up reported %v applied, want [1]", got)
	}
	if got := appliedVersions(t, pool); !slices.Equal(got, []int64{1}) {
		t.Errorf("applied versions = %v, want [1]", got)
	}
	if tableExists(t, pool, "t2") || tableExists(t, pool, "t3") {
		t.Error("the failed migration or a later one left a table behind")
	}
}

func TestCurrent(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Empty(t)
	full := runner(t, pool, createTables(3), migrations.Options{})
	partial := runner(t, pool, createTables(2), migrations.Options{})

	check := func(when string, r *migrations.Runner, want bool) {
		t.Helper()
		before := appliedVersions(t, pool)
		got, err := r.Current(ctx)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got != want {
			t.Errorf("%s: Current = %v, want %v", when, got, want)
		}
		if after := appliedVersions(t, pool); !slices.Equal(before, after) {
			t.Errorf("%s: Current changed the applied versions from %v to %v", when, before, after)
		}
	}

	check("before up", full, false)
	up(t, partial)
	check("after a partial up", full, false)
	up(t, full)
	check("after a full up", full, true)
	check("with a runner that embeds fewer migrations than are applied", partial, false)

	st, err := partial.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 0 || !slices.Equal(st.Unknown, []int64{3}) {
		t.Errorf("State = %+v, want no pending and unknown [3]", st)
	}
}
