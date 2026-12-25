//go:build integration

package migrations_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// metadataRows reads every papercut_metadata row as JSON text, ordered by
// papercut_id, without type, which exists only while 0004 is applied.
func metadataRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		"SELECT (to_jsonb(m) - 'type')::text FROM papercut_metadata m ORDER BY papercut_id")
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// searchRows reads every papercut_search row in full as JSON text, ordered by
// papercut_id. rcRows leaves out current_root_cause, which 0004 must keep too.
func searchRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		"SELECT to_jsonb(s)::text FROM papercut_search s ORDER BY papercut_id")
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// seedTyped creates an active bug with a root cause, a bug resolved as
// fixed, and a friction papercut closed as a duplicate of the first, and
// marks every row embedded.
func seedTyped(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	s := store.New(pool)
	active := report(t, s, "active bug", new("restart it"))
	write(t, s, active, papercuts.AddendumRootCause, "a race in the reset handler")
	fixed := report(t, s, "fixed bug", nil)
	dup := report(t, s, "duplicate friction", nil)
	mustExec(t, pool, "UPDATE papercut_metadata SET type = 'bug' WHERE papercut_id = ANY($1)", []int64{active, fixed})
	mustExec(t, pool, `UPDATE papercut_metadata SET severity = 'high', active = false, resolution = 'fixed',
		resolution_note = 'patched', resolved_at = now(), context = '{"fix": {"kind": "code"}}' WHERE papercut_id = $1`, fixed)
	mustExec(t, pool, `UPDATE papercut_metadata SET active = false, resolution = 'duplicate',
		resolution_note = 'same', resolved_at = now(), duplicate_of = $2 WHERE papercut_id = $1`, dup, active)
	markEmbedded(t, pool)
}

// downPapercutType rolls 0004 back and checks that its column and enum are
// gone.
func downPapercutType(t *testing.T, pool *pgxpool.Pool, r *migrations.Runner) {
	t.Helper()
	if res, err := r.DownTo(context.Background(), 3); err != nil || !slices.Equal(versionsOf(res), []int64{4}) {
		t.Fatalf("down to 3 = %v, %v; want 0004 rolled back", versionsOf(res), err)
	}
	if got := columnType(t, pool, "papercut_metadata", "type"); got != "" {
		t.Fatalf("papercut_metadata.type survived down as %q", got)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM pg_type WHERE typname = 'papercut_type'"); n != 0 {
		t.Fatal("the papercut_type enum survived down")
	}
}

// TestPapercutTypeMigrationUp covers #88 AC1.7: on a database with
// papercuts, 0004's up step gives every row type friction, leaves every
// other metadata column and every papercut_search row as it was, and marks
// no embedding stale.
func TestPapercutTypeMigrationUp(t *testing.T) {
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	seedTyped(t, pool)
	r := production(t, pool, 768)
	downPapercutType(t, pool, r)

	metadata, search := metadataRows(t, pool), searchRows(t, pool)
	if len(metadata) != 3 || len(search) != 3 {
		t.Fatalf("setup: %d metadata and %d search rows, want 3 of each", len(metadata), len(search))
	}
	if got := versionsOf(up(t, r)); !slices.Equal(got, []int64{4}) {
		t.Fatalf("up applied %v, want [4]", got)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM papercut_metadata WHERE type = 'friction'"); n != 3 {
		t.Errorf("%d rows of type friction after up, want 3", n)
	}
	if got := metadataRows(t, pool); !slices.Equal(got, metadata) {
		t.Errorf("0004 up changed papercut_metadata\n before %v\n after  %v", metadata, got)
	}
	if got := searchRows(t, pool); !slices.Equal(got, search) {
		t.Errorf("0004 up changed papercut_search\n before %v\n after  %v", search, got)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM papercut_search
		WHERE embedded_version IS DISTINCT FROM embedding_version`); n != 0 {
		t.Errorf("%d stale rows after 0004 up, want none", n)
	}
}

// TestPapercutTypeMigrationDownUp covers #88 AC1.8: 0004 down then up runs
// without error and keeps every papercut, but loses the types set before the
// down: every row then has type friction.
func TestPapercutTypeMigrationDownUp(t *testing.T) {
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	seedTyped(t, pool)
	metadata, search := metadataRows(t, pool), searchRows(t, pool)
	if n := countRows(t, pool, "SELECT count(*) FROM papercut_metadata WHERE type = 'bug'"); n != 2 {
		t.Fatalf("setup: %d bugs, want 2", n)
	}

	r := production(t, pool, 768)
	downPapercutType(t, pool, r)
	if got := versionsOf(up(t, r)); !slices.Equal(got, []int64{4}) {
		t.Fatalf("second up applied %v, want [4]", got)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM papercuts"); n != 3 {
		t.Errorf("%d papercuts after down and up, want 3", n)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM papercut_metadata WHERE type = 'friction'"); n != 3 {
		t.Errorf("%d rows of type friction after down and up, want 3", n)
	}
	if got := metadataRows(t, pool); !slices.Equal(got, metadata) {
		t.Errorf("down and up changed papercut_metadata\n before %v\n after  %v", metadata, got)
	}
	if got := searchRows(t, pool); !slices.Equal(got, search) {
		t.Errorf("down and up changed papercut_search\n before %v\n after  %v", search, got)
	}
}
