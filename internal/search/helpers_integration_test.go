//go:build integration

package search

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

var ctx = context.Background()

const (
	// testModel is the configured model in these tests.
	testModel = "test-model"
	// testDims is the column's dimension: testdb's default, the
	// EMBEDDING_DIMENSIONS default.
	testDims = 768
)

var anyState = Filter{State: StateAny}

// env is a fresh migrated database with the store, the service (for state
// changes and addendums, so fixtures are written the way production writes
// them), and the lists at the default trigram threshold.
type env struct {
	pool  *pgxpool.Pool
	st    *store.Store
	svc   *papercuts.Service
	lists *Lists
}

func newEnv(t *testing.T) env {
	t.Helper()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: testDims})
	st := store.New(pool)
	return env{pool: pool, st: st, svc: papercuts.NewService(st, redact.New(true), nil, papercuts.ServiceOptions{}), lists: mustLists(t, pool, testTrigramThreshold)}
}

func mustLists(t *testing.T, pool *pgxpool.Pool, threshold float64) *Lists {
	t.Helper()
	l, err := New(pool, threshold)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// singleConnPool returns a pool of one connection on e's database, so a
// query after a list call runs on the connection the list used.
func (e env) singleConnPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// report is a NewPapercut with defaults: a description of the title, medium
// severity, and no context or vector.
func report(title string) store.NewPapercut {
	return store.NewPapercut{Title: title, Description: "description of " + title, Severity: papercuts.SeverityMedium}
}

// withVec embeds np with v under testModel.
func withVec(np store.NewPapercut, v []float32) store.NewPapercut {
	np.Embedding, np.EmbeddingModel = v, testModel
	return np
}

func repo(name string) map[string]any { return map[string]any{"repo_name": name} }

// create stores one report and returns its id.
func (e env) create(t *testing.T, np store.NewPapercut) int64 {
	t.Helper()
	rec, err := e.st.Create(ctx, np)
	if err != nil {
		t.Fatalf("create %q: %v", np.Title, err)
	}
	return rec.Papercut.ID
}

// seed stores many reports in one write transaction and returns their ids
// in order.
func (e env) seed(t *testing.T, nps []store.NewPapercut) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(nps))
	err := e.st.WriteTx(ctx, func(tx pgx.Tx) error {
		for _, np := range nps {
			rec, err := e.st.InsertPapercut(ctx, tx, np)
			if err != nil {
				return err
			}
			ids = append(ids, rec.Papercut.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed %d papercuts: %v", len(nps), err)
	}
	return ids
}

// close resolves id through the service, applying ctxPatch to its metadata
// context when it is not nil.
func (e env) close(t *testing.T, id int64, res papercuts.Resolution, ctxPatch map[string]any) {
	t.Helper()
	req := papercuts.UpdateRequest{
		ID: id, Active: papercuts.Some(false),
		Resolution: papercuts.Some(res), ResolutionNote: papercuts.Some("closed in a test"),
	}
	if ctxPatch != nil {
		req.ContextPatch = papercuts.Some[any](ctxPatch)
	}
	if _, err := e.svc.Update(ctx, req); err != nil {
		t.Fatalf("close %d: %v", id, err)
	}
}

func (e env) reopen(t *testing.T, id int64) {
	t.Helper()
	if _, err := e.svc.Update(ctx, papercuts.UpdateRequest{ID: id, Active: papercuts.Some(true)}); err != nil {
		t.Fatalf("reopen %d: %v", id, err)
	}
}

func (e env) patchContext(t *testing.T, id int64, patch map[string]any) {
	t.Helper()
	if _, err := e.svc.Update(ctx, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](patch)}); err != nil {
		t.Fatalf("patch context of %d: %v", id, err)
	}
}

func (e env) occurrence(t *testing.T, id int64, actx map[string]any) {
	t.Helper()
	if _, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Context: actx}); err != nil {
		t.Fatalf("record occurrence on %d: %v", id, err)
	}
}

func (e env) addendum(t *testing.T, id int64, kind papercuts.AddendumKind, body string) {
	t.Helper()
	if _, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: kind, Body: body}); err != nil {
		t.Fatalf("add %s to %d: %v", kind, id, err)
	}
}

func (e env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (e env) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e env) fullText(t *testing.T, q string, f Filter) []int64 {
	t.Helper()
	ids, err := e.lists.FullText(ctx, q, f)
	if err != nil {
		t.Fatalf("full-text %q: %v", q, err)
	}
	return ids
}

func (e env) trigram(t *testing.T, q string, f Filter) []int64 {
	t.Helper()
	ids, err := e.lists.Trigram(ctx, q, f)
	if err != nil {
		t.Fatalf("trigram %q: %v", q, err)
	}
	return ids
}

func (e env) vector(t *testing.T, v []float32, f Filter) []VectorHit {
	t.Helper()
	hits, err := e.lists.Vector(ctx, v, testModel, testDims, f)
	if err != nil {
		t.Fatalf("vector: %v", err)
	}
	return hits
}

func hitIDs(hits []VectorHit) []int64 {
	ids := make([]int64, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
	}
	return ids
}

// assertSet fails unless got holds exactly want, in any order.
func assertSet(t *testing.T, what string, got []int64, want ...int64) {
	t.Helper()
	g, w := slices.Clone(got), slices.Clone(want)
	slices.Sort(g)
	slices.Sort(w)
	if !slices.Equal(g, w) {
		t.Errorf("%s = %v, want %v (any order)", what, got, want)
	}
}

// assertOrder fails unless got is exactly want, in order.
func assertOrder(t *testing.T, what string, got []int64, want ...int64) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// vecAt is a unit-length testDims vector at angle radians from queryVec in
// the plane of the first two axes, so its cosine distance from queryVec is
// 1 - cos(angle). A salt of 0 or more adds a component of 0.001 on one other
// axis, which keeps vectors at the same angle distinct and moves the
// distance by less than 1e-6.
func vecAt(angle float64, salt int) []float32 {
	v := make([]float32, testDims)
	v[0], v[1] = float32(math.Cos(angle)), float32(math.Sin(angle))
	if salt >= 0 {
		v[2+salt%(testDims-2)] = 0.001
	}
	return v
}

// queryVec is the query vector of the vector tests.
var queryVec = vecAt(0, -1)

// filterCorpus is the fixture every list's filter tests share: five
// papercuts titled "gadget …", embedded at increasing angles from queryVec,
// one per filter dimension.
type filterCorpus struct {
	low, medium, high int64 // active, by severity
	fixed, obsolete   int64 // inactive, medium severity
	// high and fixed are bugs; the others are friction.
}

// stale is when filterCorpus.low was last seen, and when obsolete was
// resolved; every other time in the corpus is the test's own.
var stale = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

func (e env) seedFilterCorpus(t *testing.T) filterCorpus {
	t.Helper()
	gadget := func(name string, sev papercuts.Severity, rp string, angle float64) store.NewPapercut {
		np := withVec(report("gadget "+name), vecAt(angle, -1))
		np.Severity, np.Context = sev, repo(rp)
		return np
	}
	bug := func(np store.NewPapercut) store.NewPapercut {
		np.Type = papercuts.TypeBug
		return np
	}
	ids := e.seed(t, []store.NewPapercut{
		gadget("low", papercuts.SeverityLow, "c/d", 0.05),
		gadget("medium", papercuts.SeverityMedium, "a/b", 0.2),
		bug(gadget("high", papercuts.SeverityHigh, "c/d", 0.4)),
		bug(gadget("fixed", papercuts.SeverityMedium, "c/d", 0.3)),
		gadget("obsolete", papercuts.SeverityMedium, "c/d", 0.35),
	})
	c := filterCorpus{low: ids[0], medium: ids[1], high: ids[2], fixed: ids[3], obsolete: ids[4]}
	e.close(t, c.fixed, papercuts.ResolutionFixed, nil)
	e.close(t, c.obsolete, papercuts.ResolutionObsolete, nil)
	e.exec(t, "UPDATE papercut_search SET last_seen_at = $2 WHERE papercut_id = $1", c.low, stale)
	e.exec(t, "UPDATE papercut_metadata SET resolved_at = $2 WHERE papercut_id = $1", c.obsolete, stale)
	return c
}

// filterCase is one filter over filterCorpus and the papercuts it keeps.
type filterCase struct {
	name string
	f    Filter
	want func(filterCorpus) []int64
}

func ptr[T any](v T) *T { return &v }

var filterCases = []filterCase{
	{"state active", Filter{State: StateActive},
		func(c filterCorpus) []int64 { return []int64{c.low, c.medium, c.high} }},
	{"state inactive", Filter{State: StateInactive},
		func(c filterCorpus) []int64 { return []int64{c.fixed, c.obsolete} }},
	{"state any", anyState,
		func(c filterCorpus) []int64 { return []int64{c.low, c.medium, c.high, c.fixed, c.obsolete} }},
	{"type bug", Filter{State: StateAny, Type: ptr(papercuts.TypeBug)},
		func(c filterCorpus) []int64 { return []int64{c.high, c.fixed} }},
	{"type friction", Filter{State: StateAny, Type: ptr(papercuts.TypeFriction)},
		func(c filterCorpus) []int64 { return []int64{c.low, c.medium, c.obsolete} }},
	{"type bug, active", Filter{State: StateActive, Type: ptr(papercuts.TypeBug)},
		func(c filterCorpus) []int64 { return []int64{c.high} }},
	{"resolution fixed", Filter{State: StateInactive, Resolution: ptr(papercuts.ResolutionFixed)},
		func(c filterCorpus) []int64 { return []int64{c.fixed} }},
	{"severity_min medium", Filter{State: StateActive, SeverityMin: ptr(papercuts.SeverityMedium)},
		func(c filterCorpus) []int64 { return []int64{c.medium, c.high} }},
	{"severity_min high", Filter{State: StateAny, SeverityMin: ptr(papercuts.SeverityHigh)},
		func(c filterCorpus) []int64 { return []int64{c.high} }},
	{"context_filter", Filter{State: StateAny, ContextFilter: repo("a/b")},
		func(c filterCorpus) []int64 { return []int64{c.medium} }},
	{"seen_since", Filter{State: StateAny, SeenSince: ptr(stale.Add(time.Hour))},
		func(c filterCorpus) []int64 { return []int64{c.medium, c.high, c.fixed, c.obsolete} }},
	{"resolved_since", Filter{State: StateInactive, ResolvedSince: ptr(stale.Add(time.Hour))},
		func(c filterCorpus) []int64 { return []int64{c.fixed} }},
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
