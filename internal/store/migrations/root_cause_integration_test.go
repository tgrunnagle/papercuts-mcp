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

// rcRow is the part of a papercut_search row migration 0003 can affect,
// read as text, with NULL as "<null>", so rows compare whole with ==.
type rcRow struct {
	ID               int64
	Workaround       string
	OccurrenceCount  int
	LastSeenAt       string
	SearchTSV        string
	Embedding        string
	EmbeddingModel   string
	EmbeddingVersion int
	EmbeddedVersion  string
}

// rcRows reads every papercut_search row, ordered by papercut_id, without
// current_root_cause, which exists only while 0003 is applied.
func rcRows(t *testing.T, pool *pgxpool.Pool) []rcRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT papercut_id, coalesce(current_workaround, '<null>'), occurrence_count, last_seen_at::text,
		       search_tsv::text, coalesce(embedding::text, '<null>'), coalesce(embedding_model, '<null>'),
		       embedding_version, coalesce(embedded_version::text, '<null>')
		FROM papercut_search ORDER BY papercut_id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rcRow, error) {
		var x rcRow
		err := r.Scan(&x.ID, &x.Workaround, &x.OccurrenceCount, &x.LastSeenAt, &x.SearchTSV,
			&x.Embedding, &x.EmbeddingModel, &x.EmbeddingVersion, &x.EmbeddedVersion)
		return x, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// write appends an addendum through the store, as the service does.
func write(t *testing.T, s *store.Store, id int64, kind papercuts.AddendumKind, body string) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx pgx.Tx) error {
		_, err := s.AppendAddendum(context.Background(), tx, store.NewAddendum{PapercutID: id, Kind: kind, Body: &body})
		return err
	})
	if err != nil {
		t.Fatalf("append %s to %d: %v", kind, id, err)
	}
}

// report creates a papercut through the store.
func report(t *testing.T, s *store.Store, title string, workaround *string) int64 {
	t.Helper()
	rec, err := s.Create(context.Background(), store.NewPapercut{
		Title: title, Description: "description of " + title, Workaround: workaround, Severity: papercuts.SeverityMedium,
	})
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return rec.Papercut.ID
}

// markEmbedded gives every row a vector and makes it current, as if the
// backfill worker had run.
func markEmbedded(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	mustExec(t, pool, `UPDATE papercut_search
		SET embedding = $1::vector, embedding_model = 'm', embedded_version = embedding_version`, vectorLiteral(768))
}

// TestRootCauseMigrationMarksNothingStale covers #73 AC1.7: on rows written
// without root causes, 0003's up step leaves search_tsv, the vectors, and
// embedding_version and embedded_version exactly as they were, so no row is
// marked stale and nothing is re-embedded.
func TestRootCauseMigrationMarksNothingStale(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	s := store.New(pool)
	report(t, s, "plain report", nil)
	w := report(t, s, "report with a workaround", new("reboot the router"))
	write(t, s, w, papercuts.AddendumNote, "seen on arm64 only")
	write(t, s, w, papercuts.AddendumWorkaround, "pin the firmware")
	markEmbedded(t, pool)

	r := production(t, pool, 768)
	if res, err := r.DownTo(ctx, 2); err != nil || !slices.Equal(versionsOf(res), []int64{4, 3}) {
		t.Fatalf("down to 2 = %v, %v; want 0004 and 0003 rolled back", versionsOf(res), err)
	}
	before := rcRows(t, pool)
	if got := versionsOf(up(t, r)); !slices.Equal(got, []int64{3, 4}) {
		t.Fatalf("up applied %v, want [3 4]", got)
	}
	if after := rcRows(t, pool); !slices.Equal(after, before) {
		t.Errorf("0003 up changed papercut_search\n before %+v\n after  %+v", before, after)
	}
	var stale, withRootCause int
	if err := pool.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE embedded_version IS DISTINCT FROM embedding_version),
			count(*) FILTER (WHERE current_root_cause IS NOT NULL)
		FROM papercut_search`).Scan(&stale, &withRootCause); err != nil {
		t.Fatal(err)
	}
	if stale != 0 || withRootCause != 0 {
		t.Errorf("after 0003 up: %d stale rows and %d with a root cause, want none", stale, withRootCause)
	}
}

// TestRootCauseMigrationDownUp covers #73 AC1.9: 0003 down then up runs
// without error on the second up and keeps every root_cause addendum. After
// it current_root_cause is NULL everywhere while search_tsv and the vectors
// written before the down still hold the root cause, until the papercut's
// next root_cause addendum or a reindex repairs the row; reindex brings
// every row back to the projection the incremental writes made.
func TestRootCauseMigrationDownUp(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	s := store.New(pool)
	relabelled := report(t, s, "test_multiple_episodes_with_reset fails", new("rerun it"))
	write(t, s, relabelled, papercuts.AddendumRootCause, "a race in the reset handler")
	write(t, s, relabelled, papercuts.AddendumRootCause, "the state endpoint returns NaN")
	repaired := report(t, s, "test_rollout_buffer fails", nil)
	write(t, s, repaired, papercuts.AddendumRootCause, "the buffer overflows its ring")
	write(t, s, repaired, papercuts.AddendumNote, "only with 8 workers")
	markEmbedded(t, pool)
	want := rcRows(t, pool)
	wantRC := map[int64]string{relabelled: "the state endpoint returns NaN", repaired: "the buffer overflows its ring"}

	r := production(t, pool, 768)
	if res, err := r.DownTo(ctx, 2); err != nil || !slices.Equal(versionsOf(res), []int64{4, 3}) {
		t.Fatalf("down to 2 = %v, %v; want 0004 and 0003 rolled back", versionsOf(res), err)
	}
	if got := columnType(t, pool, "papercut_search", "current_root_cause"); got != "" {
		t.Fatalf("current_root_cause survived down as %q", got)
	}
	if got := versionsOf(up(t, r)); !slices.Equal(got, []int64{3, 4}) {
		t.Fatalf("second up applied %v, want [3 4]", got)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM addendums WHERE kind = 'root_cause'"); n != 3 {
		t.Errorf("%d root_cause addendums after down and up, want 3", n)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM papercut_search WHERE current_root_cause IS NOT NULL"); n != 0 {
		t.Errorf("%d rows with a current_root_cause after down and up, want none", n)
	}
	// search_tsv and the vectors are as they were, root causes included.
	if got := rcRows(t, pool); !slices.Equal(got, want) {
		t.Errorf("down and up changed papercut_search\n before %+v\n after  %+v", want, got)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM papercut_search
		WHERE papercut_id = $1 AND search_tsv @@ to_tsquery('simple', 'nan:A')`, relabelled); n != 1 {
		t.Error("search_tsv lost the root cause across down and up")
	}

	// The next root_cause addendum takes the highest-id body.
	write(t, s, relabelled, papercuts.AddendumRootCause, "the state endpoint divides by zero")
	if got := rootCause(t, pool, relabelled); got == nil || *got != "the state endpoint divides by zero" {
		t.Errorf("current_root_cause after a new root cause = %v, want its body", got)
	}
	wantRC[relabelled] = "the state endpoint divides by zero"
	if got := rootCause(t, pool, repaired); got != nil {
		t.Errorf("untouched row has current_root_cause %q before reindex, want NULL", *got)
	}

	conn, err := pgx.Connect(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	res, err := store.Reindex(ctx, conn)
	if err != nil {
		t.Fatalf("reindex: %v", err)
	}
	if res.Updated != 1 || res.MarkedStale != 1 {
		t.Errorf("reindex result = %+v, want only the untouched row updated and marked stale", res)
	}
	for id, body := range wantRC {
		if got := rootCause(t, pool, id); got == nil || *got != body {
			t.Errorf("papercut %d: current_root_cause after reindex = %v, want %q", id, got, body)
		}
	}
	// The untouched row is back to its incremental projection, re-embedding
	// aside.
	got := rcRows(t, pool)
	for i := range got {
		if got[i].ID != repaired {
			continue
		}
		w := want[i]
		w.EmbeddingVersion++
		if got[i] != w {
			t.Errorf("repaired row after reindex = %+v, want %+v", got[i], w)
		}
	}
}

func rootCause(t *testing.T, pool *pgxpool.Pool, id int64) *string {
	t.Helper()
	var rc *string
	if err := pool.QueryRow(context.Background(),
		"SELECT current_root_cause FROM papercut_search WHERE papercut_id = $1", id).Scan(&rc); err != nil {
		t.Fatal(err)
	}
	return rc
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}
