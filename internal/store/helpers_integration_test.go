//go:build integration

package store_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

var ctx = context.Background()

// newStore returns a Store over a fresh migrated database, and the pool for
// direct checks.
func newStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t, migrations.Options{})
	return store.New(pool), pool
}

// create stores a report with the given title and workaround.
func create(t *testing.T, s *store.Store, title string, workaround *string) store.Record {
	t.Helper()
	rec, err := s.Create(ctx, store.NewPapercut{
		Title:       title,
		Description: "description of " + title,
		Workaround:  workaround,
		Context:     map[string]any{"repo_name": "papercuts-mcp"},
		Severity:    papercuts.SeverityMedium,
	})
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return rec
}

// appendAddendum appends one addendum in its own write transaction.
func appendAddendum(t *testing.T, s *store.Store, id int64, kind papercuts.AddendumKind, body *string) papercuts.Addendum {
	t.Helper()
	a, err := tryAppend(s, id, kind, body)
	if err != nil {
		t.Fatalf("append %s to %d: %v", kind, id, err)
	}
	return a
}

func tryAppend(s *store.Store, id int64, kind papercuts.AddendumKind, body *string) (papercuts.Addendum, error) {
	var a papercuts.Addendum
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		var err error
		a, err = s.AppendAddendum(ctx, tx, store.NewAddendum{PapercutID: id, Kind: kind, Body: body})
		return err
	})
	return a, err
}

// count runs a count(*) query.
func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func exec(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// projectionRow is one papercut_search row, read for comparison.
type projectionRow struct {
	CurrentWorkaround *string
	CurrentRootCause  *string
	OccurrenceCount   int
	LastSeenAt        string
	SearchTSV         string
	EmbeddingModel    *string
	EmbeddingVersion  int
	EmbeddedVersion   *int
}

func projection(t *testing.T, pool *pgxpool.Pool, id int64) projectionRow {
	t.Helper()
	var r projectionRow
	err := pool.QueryRow(ctx, `
		SELECT current_workaround, current_root_cause, occurrence_count, last_seen_at::text, search_tsv::text,
		       embedding_model, embedding_version, embedded_version
		FROM papercut_search WHERE papercut_id = $1`, id).
		Scan(&r.CurrentWorkaround, &r.CurrentRootCause, &r.OccurrenceCount, &r.LastSeenAt, &r.SearchTSV,
			&r.EmbeddingModel, &r.EmbeddingVersion, &r.EmbeddedVersion)
	if err != nil {
		t.Fatalf("read projection of %d: %v", id, err)
	}
	return r
}

// snapshot returns every papercut_search row, every column included, as
// text, ordered by papercut_id.
func snapshot(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, "SELECT s::text FROM papercut_search s ORDER BY papercut_id")
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// rawConn opens a connection outside the pool, closed when the test ends.
func rawConn(t *testing.T, pool *pgxpool.Pool) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn
}

// holdServeKey takes the serve key on a raw connection, exclusively or
// shared, and holds it until the test ends.
func holdServeKey(t *testing.T, pool *pgxpool.Pool, shared bool) {
	t.Helper()
	fn := "pg_advisory_lock"
	if shared {
		fn = "pg_advisory_lock_shared"
	}
	if _, err := rawConn(t, pool).Exec(ctx, "SELECT "+fn+"($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}
}
