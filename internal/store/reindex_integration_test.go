//go:build integration

package store_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// reindex runs store.Reindex on a fresh dedicated connection.
func reindex(t *testing.T, pool *pgxpool.Pool) store.ReindexResult {
	t.Helper()
	res, err := store.Reindex(ctx, rawConn(t, pool))
	if err != nil {
		t.Fatalf("reindex: %v", err)
	}
	return res
}

// corpus creates papercuts with addendums of every kind through the
// incremental write path and returns their ids.
func corpus(t *testing.T, s *store.Store) []int64 {
	t.Helper()
	plain := create(t, s, "plain report", nil).Papercut.ID
	withW := create(t, s, "report with workaround", new("reboot the router")).Papercut.ID
	busy := create(t, s, "busy report", nil).Papercut.ID

	appendAddendum(t, s, withW, papercuts.AddendumNote, new("seen on arm64 only"))
	appendAddendum(t, s, withW, papercuts.AddendumOccurrence, new("again today"))
	appendAddendum(t, s, busy, papercuts.AddendumWorkaround, new("first workaround"))
	appendAddendum(t, s, busy, papercuts.AddendumOccurrence, nil)
	appendAddendum(t, s, busy, papercuts.AddendumNote, new("a note in between"))
	appendAddendum(t, s, busy, papercuts.AddendumWorkaround, new("second workaround"))
	appendAddendum(t, s, busy, papercuts.AddendumStateChange, nil)
	appendAddendum(t, s, busy, papercuts.AddendumOccurrence, nil)
	return []int64{plain, withW, busy}
}

func wantSnapshot(t *testing.T, pool *pgxpool.Pool, what string, want []string) {
	t.Helper()
	if got := snapshot(t, pool); !slices.Equal(got, want) {
		t.Errorf("%s: projection differs\n got  %v\n want %v", what, got, want)
	}
}

func TestReindexMatchesIncrementalWrites(t *testing.T) {
	s, pool := newStore(t)
	corpus(t, s)
	before := snapshot(t, pool)
	res := reindex(t, pool)
	if res != (store.ReindexResult{}) {
		t.Errorf("reindex result = %+v, want nothing changed", res)
	}
	wantSnapshot(t, pool, "after reindex", before)
}

func TestReindexRepairsDrift(t *testing.T) {
	s, pool := newStore(t)
	ids := corpus(t, s)
	want := snapshot(t, pool)

	exec(t, pool, "UPDATE papercut_search SET occurrence_count = 7 WHERE papercut_id = $1", ids[0])
	exec(t, pool, "UPDATE papercut_search SET last_seen_at = last_seen_at - interval '3 days' WHERE papercut_id = $1", ids[1])
	exec(t, pool, "UPDATE papercut_search SET search_tsv = ''::tsvector WHERE papercut_id = $1", ids[2])

	res := reindex(t, pool)
	if res.Updated != 3 || res.Inserted != 0 || res.MarkedStale != 0 {
		t.Errorf("reindex result = %+v, want 3 updated", res)
	}
	wantSnapshot(t, pool, "after repair", want)
}

func TestReindexInsertsMissingRows(t *testing.T) {
	s, pool := newStore(t)
	ids := corpus(t, s)
	// As if the backfill worker had embedded every row.
	exec(t, pool, "UPDATE papercut_search SET embedded_version = embedding_version, embedding_model = 'm'")
	want := projection(t, pool, ids[2])
	exec(t, pool, "DELETE FROM papercut_search WHERE papercut_id = $1", ids[2])

	res := reindex(t, pool)
	if res.Inserted != 1 || res.Updated != 0 {
		t.Errorf("reindex result = %+v, want 1 inserted", res)
	}
	got := projection(t, pool, ids[2])
	if got.EmbeddingVersion != 1 || got.EmbeddedVersion != nil || got.EmbeddingModel != nil {
		t.Errorf("re-created row is not stale: %+v", got)
	}
	if *got.CurrentWorkaround != *want.CurrentWorkaround || got.OccurrenceCount != want.OccurrenceCount ||
		got.LastSeenAt != want.LastSeenAt || got.SearchTSV != want.SearchTSV {
		t.Errorf("re-created row = %+v, want the derived values of %+v", got, want)
	}
}

func TestReindexMarksStaleOnlyOnWorkaroundChange(t *testing.T) {
	s, pool := newStore(t)
	ids := corpus(t, s)
	exec(t, pool, "UPDATE papercut_search SET embedded_version = embedding_version, embedding_model = 'm'")
	// ids[0] keeps a correct workaround but has a wrong count; ids[1] and
	// ids[2] get a wrong workaround.
	exec(t, pool, "UPDATE papercut_search SET occurrence_count = 9 WHERE papercut_id = $1", ids[0])
	exec(t, pool, "UPDATE papercut_search SET current_workaround = 'wrong' WHERE papercut_id = $1", ids[1])
	exec(t, pool, "UPDATE papercut_search SET current_workaround = NULL WHERE papercut_id = $1", ids[2])
	before := map[int64]projectionRow{}
	for _, id := range ids {
		before[id] = projection(t, pool, id)
	}

	res := reindex(t, pool)
	if res.Updated != 3 || res.MarkedStale != 2 {
		t.Errorf("reindex result = %+v, want 3 updated, 2 marked stale", res)
	}
	kept := projection(t, pool, ids[0])
	if kept.EmbeddingVersion != before[ids[0]].EmbeddingVersion || kept.EmbeddedVersion == nil ||
		*kept.EmbeddedVersion != *before[ids[0]].EmbeddedVersion || kept.OccurrenceCount != 1 {
		t.Errorf("row with a correct workaround: %+v, before %+v", kept, before[ids[0]])
	}
	for _, id := range ids[1:] {
		got := projection(t, pool, id)
		if got.EmbeddingVersion != before[id].EmbeddingVersion+1 || *got.EmbeddedVersion != *before[id].EmbeddedVersion {
			t.Errorf("row %d with a wrong workaround: embedding_version %d -> %d, embedded_version %v -> %v; want +1 and kept",
				id, before[id].EmbeddingVersion, got.EmbeddingVersion, *before[id].EmbeddedVersion, *got.EmbeddedVersion)
		}
		if got.EmbeddingModel == nil || *got.EmbeddingModel != "m" {
			t.Errorf("row %d lost its embedding_model", id)
		}
	}
	if w := projection(t, pool, ids[2]).CurrentWorkaround; w == nil || *w != "second workaround" {
		t.Errorf("current_workaround = %v, want the latest workaround addendum", w)
	}
	if w := projection(t, pool, ids[1]).CurrentWorkaround; w == nil || *w != "reboot the router" {
		t.Errorf("current_workaround = %v, want the report's workaround", w)
	}
}

func TestReindexRefusesWhileServeHoldsLock(t *testing.T) {
	s, pool := newStore(t)
	ids := corpus(t, s)
	exec(t, pool, "UPDATE papercut_search SET occurrence_count = 5 WHERE papercut_id = $1", ids[0])
	before := snapshot(t, pool)
	holdServeKey(t, pool, true)

	_, err := store.Reindex(ctx, rawConn(t, pool))
	if !errors.Is(err, store.ErrServerRunning) {
		t.Errorf("reindex: %v, want ErrServerRunning", err)
	}
	wantSnapshot(t, pool, "after a refused reindex", before)
}

func TestReindexIsIdempotent(t *testing.T) {
	s, pool := newStore(t)
	ids := corpus(t, s)
	exec(t, pool, "UPDATE papercut_search SET current_workaround = 'wrong', occurrence_count = 4 WHERE papercut_id = $1", ids[1])
	exec(t, pool, "DELETE FROM papercut_search WHERE papercut_id = $1", ids[0])

	reindex(t, pool)
	once := snapshot(t, pool)
	if res := reindex(t, pool); res != (store.ReindexResult{}) {
		t.Errorf("second reindex result = %+v, want nothing changed", res)
	}
	wantSnapshot(t, pool, "after the second reindex", once)
}
