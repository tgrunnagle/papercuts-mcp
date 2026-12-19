//go:build integration

package search

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// The selective-filter tests of docs/design/mvp.md § 7.1. On a 500-row
// corpus the planner prefers an exact scan to the HNSW index, which is right
// in production but would let these tests pass without the iterative-scan
// settings. They therefore run the list's own SQL inside a transaction with
// enable_seqscan and enable_sort off, and assert that the plan uses
// search_embedding_idx. enable_seqscan alone is not enough: the planner then
// scans the three tables by primary key and sorts by distance, and the HNSW
// index is the only way to get the rows in distance order without a sort.

const (
	corpusSize = 500
	// embeddingIndex is the HNSW index of migration 0002.
	embeddingIndex = "search_embedding_idx"
)

// selectiveVariant is where the selective corpus's five matches match.
type selectiveVariant int

const (
	matchInReport     selectiveVariant = iota // report context repo_name a/b
	matchInOccurrence                         // occurrence addendum context repo_name a/b
	matchInactive                             // the only inactive rows
)

// seedSelective stores corpusSize embedded papercuts, at increasing distance
// from queryVec, and returns the ids of the five that variant makes match.
// The nearest match is the 58th nearest row, so an HNSW scan that stops at
// the default ef_search of 40 candidates reaches none of them. The matches
// are spread through the corpus rather than kept apart from it, as real ones
// would be, so the index graph links them to their neighbours.
func (e env) seedSelective(t *testing.T, variant selectiveVariant) []int64 {
	t.Helper()
	var nps []store.NewPapercut
	var matchAt []int
	for i := range corpusSize {
		angle := 1.2 * float64(i) / corpusSize
		match := i%100 == 57
		if match {
			matchAt = append(matchAt, i)
		}
		np := withVec(report(fmt.Sprint("report ", i)), vecAt(angle, i))
		np.Context = repo("c/d")
		if match && variant == matchInReport {
			np.Context = repo("a/b")
		}
		nps = append(nps, np)
	}
	ids := e.seed(t, nps)
	var want []int64
	for _, i := range matchAt {
		id := ids[i]
		want = append(want, id)
		switch variant {
		case matchInOccurrence:
			e.occurrence(t, id, repo("a/b"))
		case matchInactive:
			e.close(t, id, papercuts.ResolutionFixed, nil)
		}
	}
	// Without statistics the planner takes the tables for empty and scans
	// them by primary key whatever enable_seqscan says.
	e.exec(t, "ANALYZE")
	return want
}

// forcedRun runs the vector list's SQL for f in a transaction with the index
// plan forced, through vectorTx when settings is true and otherwise bare with
// iterative scans off (pgvector 1.0 turned them on by default), and returns
// its hits and the query's EXPLAIN output.
func (e env) forcedRun(t *testing.T, f Filter, settings bool) (hits []VectorHit, plan string) {
	t.Helper()
	sql, a, err := vectorQuery(queryVec, testModel, testDims, f)
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginTxFunc(ctx, e.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		forced := []string{"SET LOCAL enable_seqscan = off", "SET LOCAL enable_sort = off"}
		if !settings {
			forced = append(forced, "SET LOCAL hnsw.iterative_scan = off")
		}
		for _, s := range forced {
			if _, err := tx.Exec(ctx, s); err != nil {
				return err
			}
		}
		var err error
		if settings {
			hits, err = vectorTx(ctx, tx, sql, a)
		} else {
			hits, err = collectHits(tx.Query(ctx, sql, a...))
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+sql, a...)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		plan = strings.Join(lines, "\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits, plan
}

func assertIndexPlan(t *testing.T, plan string) {
	t.Helper()
	if !strings.Contains(plan, embeddingIndex) {
		t.Fatalf("the plan does not use %s, so the test proves nothing:\n%s", embeddingIndex, plan)
	}
}

// AC5.1: a selective context filter still returns every match through the
// index.
func TestVectorSelectiveFilter(t *testing.T) {
	e := newEnv(t)
	want := e.seedSelective(t, matchInReport)
	f := Filter{State: StateAny, ContextFilter: repo("a/b")}

	hits, plan := e.forcedRun(t, f, true)
	assertIndexPlan(t, plan)
	assertSet(t, "forced index plan", hitIDs(hits), want...)
	assertSet(t, "Vector", hitIDs(e.vector(t, queryVec, f)), want...)
}

// AC5.2: with iterative scans off the same SQL and plan miss matches, so the
// iterative scan, not the planner, delivers AC5.1.
func TestVectorSelectiveFilterNeedsIterativeScan(t *testing.T) {
	e := newEnv(t)
	e.seedSelective(t, matchInReport)

	hits, plan := e.forcedRun(t, Filter{State: StateAny, ContextFilter: repo("a/b")}, false)
	assertIndexPlan(t, plan)
	if len(hits) >= 5 {
		t.Errorf("with iterative scans off the list returned %d of 5 matches, want fewer", len(hits))
	}
	t.Logf("with iterative scans off: %d of 5 matches", len(hits))
}

// AC5.3: the same holds for matches through occurrence addendums, and for a
// selective state.
func TestVectorSelectiveFilterVariants(t *testing.T) {
	for name, tc := range map[string]struct {
		variant selectiveVariant
		f       Filter
	}{
		"occurrence context": {matchInOccurrence, Filter{State: StateAny, ContextFilter: repo("a/b")}},
		"state inactive":     {matchInactive, Filter{State: StateInactive}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			want := e.seedSelective(t, tc.variant)
			hits, plan := e.forcedRun(t, tc.f, true)
			assertIndexPlan(t, plan)
			assertSet(t, "forced index plan", hitIDs(hits), want...)
		})
	}
}

// AC5.4: distances are non-decreasing in list order under relaxed_order.
//
// This is a smoke check of the forced index plan, not a test of the re-sort:
// on this corpus Postgres already returns the rows in distance order, so the
// test would pass without sortHits. TestSortHits and TestVectorListTieBreak
// pin the sort.
func TestVectorResortedByDistance(t *testing.T) {
	e := newEnv(t)
	e.seedSelective(t, matchInReport)
	for name, f := range map[string]Filter{
		"no selective filter": anyState,
		"selective filter":    {State: StateAny, ContextFilter: repo("a/b")},
	} {
		hits, plan := e.forcedRun(t, f, true)
		assertIndexPlan(t, plan)
		if len(hits) == 0 {
			t.Fatalf("%s: no hits", name)
		}
		for i := 1; i < len(hits); i++ {
			if hits[i].Distance < hits[i-1].Distance {
				t.Errorf("%s: distance at %d (%v) < distance at %d (%v)", name, i, hits[i].Distance, i-1, hits[i-1].Distance)
			}
		}
	}
}
