//go:build integration

package search

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// AC4.1: nearest first, with the distances Postgres computes.
func TestVectorListOrder(t *testing.T) {
	e := newEnv(t)
	// The nearest gets the lowest id, so the id tie-break alone would put it
	// last.
	angles := []float64{0.1, 0.5, 1.0}
	var nps []store.NewPapercut
	for i, a := range angles {
		nps = append(nps, withVec(report(fmt.Sprint("report ", i)), vecAt(a, -1)))
	}
	ids := e.seed(t, nps)

	hits := e.vector(t, queryVec, anyState)
	assertOrder(t, "vector", hitIDs(hits), ids...)
	for i, h := range hits {
		// Hand-checked: 1 - cos(0.1) = 0.0049958, 1 - cos(0.5) = 0.1224174,
		// 1 - cos(1.0) = 0.4596977.
		if want := 1 - math.Cos(angles[i]); math.Abs(h.Distance-want) > 1e-6 {
			t.Errorf("distance of %d = %v, want %v", h.ID, h.Distance, want)
		}
	}
}

// Equal distances are ordered by id descending, which only the Go re-sort
// guarantees: the SQL orders by distance alone.
func TestVectorListTieBreak(t *testing.T) {
	e := newEnv(t)
	v := vecAt(0.3, -1)
	ids := e.seed(t, []store.NewPapercut{
		withVec(report("first"), v), withVec(report("second"), v), withVec(report("third"), v),
	})
	assertOrder(t, "vector", hitIDs(e.vector(t, queryVec, anyState)), ids[2], ids[1], ids[0])
}

// AC4.2: a row without a vector is not returned.
func TestVectorListSkipsUnembedded(t *testing.T) {
	e := newEnv(t)
	ids := e.seed(t, []store.NewPapercut{withVec(report("embedded"), vecAt(0.5, -1)), report("never embedded")})
	assertOrder(t, "vector", hitIDs(e.vector(t, queryVec, anyState)), ids[0])
}

// AC4.3: a vector from another model is never compared, even the nearest.
func TestVectorListModelRestriction(t *testing.T) {
	e := newEnv(t)
	other := withVec(report("other model"), queryVec)
	other.EmbeddingModel = "other-model"
	ids := e.seed(t, []store.NewPapercut{other, withVec(report("configured model"), queryVec)})
	assertOrder(t, "vector", hitIDs(e.vector(t, queryVec, anyState)), ids[1])
}

// AC4.4: a stale row keeps its vector from the configured model.
func TestVectorListIncludesStaleSameModel(t *testing.T) {
	e := newEnv(t)
	id := e.create(t, withVec(report("stale"), vecAt(0.2, -1)))
	// A workaround changes the embedded text, so the row becomes stale.
	e.addendum(t, id, papercuts.AddendumWorkaround, "restart it")
	if n := e.count(t, `SELECT count(*) FROM papercut_search
		WHERE papercut_id = $1 AND embedded_version IS DISTINCT FROM embedding_version`, id); n != 1 {
		t.Fatal("fixture: the row is not stale")
	}
	assertOrder(t, "vector", hitIDs(e.vector(t, queryVec, anyState)), id)
}

// AC4.5: at most ListLimit ids, the nearest ones.
func TestVectorListCap(t *testing.T) {
	e := newEnv(t)
	var nps []store.NewPapercut
	for i := range 60 {
		nps = append(nps, withVec(report(fmt.Sprint("report ", i)), vecAt(0.01*float64(i), i)))
	}
	ids := e.seed(t, nps)
	assertOrder(t, "vector", hitIDs(e.vector(t, queryVec, anyState)), ids[:ListLimit]...)
}

// AC4.6: a vector of the wrong length is an error naming both dimensions,
// before any SQL runs.
func TestVectorListDimensionMismatch(t *testing.T) {
	e := newEnv(t)
	short := []float32{1, 0, 0}
	check := func(name string, l *Lists) {
		t.Helper()
		hits, err := l.Vector(ctx, short, testModel, testDims, anyState)
		if err == nil || !strings.Contains(err.Error(), "3 dimensions") || !strings.Contains(err.Error(), "768") {
			t.Errorf("%s: Vector = %v, %v; want an error naming 3 and 768", name, hits, err)
		}
	}
	check("empty table", e.lists)
	e.create(t, withVec(report("embedded"), queryVec))
	check("with rows", e.lists)

	// Over a closed pool any query fails, so the dimension error proves that
	// none ran.
	closed, err := pgxpool.New(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	l := mustLists(t, closed, testTrigramThreshold)
	check("closed pool", l)
	if _, err := l.Vector(ctx, queryVec, testModel, testDims, anyState); err == nil {
		t.Error("closed pool with the right dimension: want an error from the query")
	}
}

// AC5.5: the iterative-scan settings do not stay on the pooled connection.
func TestVectorSettingsDoNotLeak(t *testing.T) {
	e := newEnv(t)
	e.create(t, withVec(report("embedded"), queryVec))
	pool := e.singleConnPool(t)
	l := mustLists(t, pool, testTrigramThreshold)

	if _, err := l.Vector(ctx, queryVec, testModel, testDims, anyState); err != nil {
		t.Fatal(err)
	}
	// The server defaults depend on the pgvector version (1.0 turned
	// iterative scans on by default), so compare with reset_val, the value
	// the session would return to, after checking that it differs from what
	// Vector sets: otherwise a leak would go unseen.
	for name, set := range map[string]string{"hnsw.iterative_scan": "relaxed_order", "hnsw.ef_search": "100"} {
		var got, def string
		if err := pool.QueryRow(ctx, "SELECT setting, reset_val FROM pg_settings WHERE name = $1", name).Scan(&got, &def); err != nil {
			t.Fatal(err)
		}
		if def == set {
			t.Fatalf("%s: the server default is %q, what Vector sets, so the test proves nothing", name, def)
		}
		if got != def {
			t.Errorf("%s after the call = %q, want the server default %q", name, got, def)
		}
	}
}

// AC5.6: the vector list applies every field of the shared filter, over the
// full-text and trigram filter corpus. Its nearest papercut is the low
// severity one, which severity_min high excludes.
func TestVectorAppliesFilter(t *testing.T) {
	e := newEnv(t)
	c := e.seedFilterCorpus(t)
	for _, tc := range filterCases {
		t.Run(tc.name, func(t *testing.T) {
			assertSet(t, "vector", hitIDs(e.vector(t, queryVec, tc.f)), tc.want(c)...)
		})
	}
	assertOrder(t, "any, by distance", hitIDs(e.vector(t, queryVec, anyState)),
		c.low, c.medium, c.fixed, c.obsolete, c.high)
}
