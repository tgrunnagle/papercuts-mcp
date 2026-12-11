//go:build integration

package papercuts_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/search"
)

const (
	searchModel = "test-model"
	searchDims  = 768 // testdb's default, the EMBEDDING_DIMENSIONS default
)

// searchEnv is a fresh database whose reports are embedded by a fake
// embedder, and the search engine over it.
type searchEnv struct {
	env
	fake   *embed.Fake
	engine *search.Engine
}

func newSearchEnv(t *testing.T) searchEnv {
	t.Helper()
	e := newEnv(t)
	fake := embed.NewFake(searchModel, searchDims)
	e.svc = papercuts.NewService(e.st, redact.New(true), fake, papercuts.ServiceOptions{})
	return searchEnv{env: e, fake: fake, engine: newEngine(t, e.pool)}
}

func newEngine(t *testing.T, pool *pgxpool.Pool) *search.Engine {
	t.Helper()
	lists, err := search.New(pool, 0.3)
	if err != nil {
		t.Fatal(err)
	}
	return search.NewEngine(lists, searchDims)
}

// searcher returns a Searcher over the engine that embeds queries with qe
// (nil: embeddings disabled).
func (e searchEnv) searcher(qe papercuts.QueryEmbedder) *papercuts.Searcher {
	return papercuts.NewSearcher(e.engine, redact.New(true), qe, papercuts.SearcherOptions{})
}

func (e searchEnv) search(t *testing.T, s *papercuts.Searcher, in papercuts.SearchInput) papercuts.SearchOutput {
	t.Helper()
	out, err := s.Search(ctx, in)
	if err != nil {
		t.Fatalf("search %+v: %v", in, err)
	}
	return out
}

// create reports a papercut with the given title and context, through the
// service, so it is embedded by the fake.
func (e searchEnv) create(t *testing.T, title string, c map[string]any) int64 {
	t.Helper()
	res, err := e.svc.Create(ctx, papercuts.Report{Title: title, Description: "description of " + title, Context: c}, nil)
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return res.Record.Papercut.ID
}

// fixture is one papercut of a seeded corpus.
type fixture struct {
	title    string
	severity papercuts.Severity
	context  map[string]any
}

// seed stores fs in one write transaction, so they share created_at (and
// last_seen_at), and returns their ids in order.
func (e searchEnv) seed(t *testing.T, fs []fixture) []int64 {
	t.Helper()
	var ids []int64
	err := e.st.WriteTx(ctx, func(tx pgx.Tx) error {
		for _, f := range fs {
			sev := f.severity
			if sev == "" {
				sev = papercuts.SeverityMedium
			}
			rec, err := e.st.InsertPapercut(ctx, tx, papercuts.NewPapercut{
				Title: f.title, Description: "description of " + f.title, Severity: sev, Context: f.context,
			})
			if err != nil {
				return err
			}
			ids = append(ids, rec.Papercut.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return ids
}

func (e searchEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (e searchEnv) setCount(t *testing.T, id int64, n int) {
	t.Helper()
	e.exec(t, "UPDATE papercut_search SET occurrence_count = $2 WHERE papercut_id = $1", id, n)
}

func (e searchEnv) setLastSeen(t *testing.T, id int64, at time.Time) {
	t.Helper()
	e.exec(t, "UPDATE papercut_search SET last_seen_at = $2 WHERE papercut_id = $1", id, at)
}

func (e searchEnv) setResolvedAt(t *testing.T, id int64, at time.Time) {
	t.Helper()
	e.exec(t, "UPDATE papercut_metadata SET resolved_at = $2 WHERE papercut_id = $1", id, at)
}

func ids(rs []papercuts.SearchResult) []int64 {
	out := make([]int64, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func find(rs []papercuts.SearchResult, id int64) (papercuts.SearchResult, bool) {
	for _, r := range rs {
		if r.ID == id {
			return r, true
		}
	}
	return papercuts.SearchResult{}, false
}

func reasons(ms ...papercuts.MatchReason) []papercuts.MatchReason { return ms }

// queryRecorder counts EmbedQuery calls and records their texts.
type queryRecorder struct {
	papercuts.QueryEmbedder
	mu    sync.Mutex
	texts []string
}

func (c *queryRecorder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	c.mu.Lock()
	c.texts = append(c.texts, text)
	c.mu.Unlock()
	return c.QueryEmbedder.EmbedQuery(ctx, text)
}

// recordingIndex records the queries handed to the index.
type recordingIndex struct {
	papercuts.SearchIndex
	queries []papercuts.IndexQuery
}

func (r *recordingIndex) Query(ctx context.Context, q papercuts.IndexQuery) ([]papercuts.SearchResult, error) {
	r.queries = append(r.queries, q)
	return r.SearchIndex.Query(ctx, q)
}

func TestSearchMatchReasons(t *testing.T) {
	e := newSearchEnv(t)
	dockerID := e.create(t, "Docker build hangs when the daemon restarts", nil)
	otherID := e.create(t, "Makefile lint target is slow", nil)

	// Without the vector list, the typo matches only through trigram.
	out := e.search(t, e.searcher(nil), papercuts.SearchInput{Query: "dicker"})
	r, ok := find(out.Results, dockerID)
	if !ok {
		t.Fatalf("dicker: results %v do not include the Docker papercut %d", ids(out.Results), dockerID)
	}
	if !slices.Equal(r.Match, reasons(papercuts.MatchTrigram)) {
		t.Errorf("dicker: match = %v, want [trigram]", r.Match)
	}
	if _, ok := find(out.Results, otherID); ok {
		t.Errorf("dicker: unrelated papercut %d matched", otherID)
	}

	// With the vector list, which ranks every embedded row, each result
	// names exactly the lists that returned it.
	out = e.search(t, e.searcher(e.fake), papercuts.SearchInput{Query: "docker"})
	if out.Degraded != nil {
		t.Errorf("degraded = %v, want none", out.Degraded)
	}
	if r, _ := find(out.Results, dockerID); !slices.Equal(r.Match, reasons(papercuts.MatchFullText, papercuts.MatchTrigram, papercuts.MatchVector)) {
		t.Errorf("docker: match of %d = %v, want [fulltext trigram vector]", dockerID, r.Match)
	}
	if r, _ := find(out.Results, otherID); !slices.Equal(r.Match, reasons(papercuts.MatchVector)) {
		t.Errorf("docker: match of %d = %v, want [vector]", otherID, r.Match)
	}
	if out.Results[0].ID != dockerID || out.Results[0].Score == nil || *out.Results[0].Score <= 0 {
		t.Errorf("docker: first result %+v, want %d with a score", out.Results[0], dockerID)
	}
}

func TestSearchPreferDoesNotAddResults(t *testing.T) {
	e := newSearchEnv(t)
	other := e.create(t, "docker compose hangs on sync", map[string]any{"repo_name": "x/y"})
	mine := e.create(t, "docker login prompt repeats", map[string]any{"repo_name": "a/b"})
	unrelated := e.create(t, "golangci-lint cache grows without bound", map[string]any{"repo_name": "a/b"})

	out := e.search(t, e.searcher(nil), papercuts.SearchInput{
		Query: "docker", ContextPrefer: map[string]any{"repo_name": "a/b"},
	})
	if _, ok := find(out.Results, unrelated); ok {
		t.Errorf("results %v include the preferred but unrelated papercut %d", ids(out.Results), unrelated)
	}
	r, ok := find(out.Results, mine)
	if !ok || !slices.Contains(r.Match, papercuts.MatchContext) {
		t.Errorf("preferred match %d: %+v, want it with match context", mine, r)
	}
	if r, ok := find(out.Results, other); !ok || slices.Contains(r.Match, papercuts.MatchContext) {
		t.Errorf("non-preferred match %d: %+v, want it without match context", other, r)
	}
}

func TestSearchDegradedVector(t *testing.T) {
	e := newSearchEnv(t)
	id := e.create(t, "docker build cache is ignored", nil)

	// A failing embedder.
	e.fake.FailNext(1)
	out := e.search(t, e.searcher(e.fake), papercuts.SearchInput{Query: "docker"})
	if !slices.Equal(out.Degraded, []string{"vector"}) {
		t.Errorf("failing: degraded = %v, want [vector]", out.Degraded)
	}
	if r, ok := find(out.Results, id); !ok || !slices.Equal(r.Match, reasons(papercuts.MatchFullText, papercuts.MatchTrigram)) {
		t.Errorf("failing: result %+v, want %d matched by fulltext and trigram", r, id)
	}

	// An embedder that does not answer within the timeout.
	release := e.fake.Block()
	s := papercuts.NewSearcher(e.engine, redact.New(true), e.fake, papercuts.SearcherOptions{EmbedTimeout: 50 * time.Millisecond})
	out = e.search(t, s, papercuts.SearchInput{Query: "docker"})
	release()
	if !slices.Equal(out.Degraded, []string{"vector"}) {
		t.Errorf("timing out: degraded = %v, want [vector]", out.Degraded)
	}
	if _, ok := find(out.Results, id); !ok {
		t.Errorf("timing out: results %v, want %d", ids(out.Results), id)
	}

	// A working embedder.
	out = e.search(t, e.searcher(e.fake), papercuts.SearchInput{Query: "docker"})
	if out.Degraded != nil {
		t.Errorf("working: degraded = %v, want none", out.Degraded)
	}
	if r, _ := find(out.Results, id); !slices.Contains(r.Match, papercuts.MatchVector) {
		t.Errorf("working: match = %v, want vector among them", r.Match)
	}
}

func TestSearchListErrorFails(t *testing.T) {
	e := newSearchEnv(t)
	e.create(t, "docker build cache is ignored", nil)

	// A cancelled context: the embed fails too, which alone would be
	// degraded, but the lists fail, so the search does.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	out, err := e.searcher(e.fake).Search(cctx, papercuts.SearchInput{Query: "docker"})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: out %+v, err %v; want a context.Canceled error", out, err)
	}

	// One list fails while the others succeed: the query vector's dimension
	// is not the engine's, so the vector list rejects it, and the search
	// fails rather than degrading.
	wrongDims := embed.NewFake(searchModel, 4)
	if out, err := e.searcher(wrongDims).Search(ctx, papercuts.SearchInput{Query: "docker"}); err == nil ||
		!strings.Contains(err.Error(), "vector list") || out.Results != nil {
		t.Errorf("one list failing: out %+v, err %v; want the vector list's error and no results", out, err)
	}

	// A database that cannot be reached.
	pool, err := pgxpool.New(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	s := papercuts.NewSearcher(newEngine(t, pool), redact.New(true), nil, papercuts.SearcherOptions{})
	if out, err := s.Search(ctx, papercuts.SearchInput{Query: "docker"}); err == nil {
		t.Errorf("closed pool: out %+v, want an error", out)
	}
	if out, err := s.Search(ctx, papercuts.SearchInput{}); err == nil {
		t.Errorf("closed pool, browse: out %+v, want an error", out)
	}
}

func TestSearchRedactsQuery(t *testing.T) {
	e := newSearchEnv(t)
	e.create(t, "token not forwarded into devcontainer", nil)
	qe := &queryRecorder{QueryEmbedder: e.fake}
	idx := &recordingIndex{SearchIndex: e.engine}
	s := papercuts.NewSearcher(idx, redact.New(true), qe, papercuts.SearcherOptions{})

	e.search(t, s, papercuts.SearchInput{Query: "token not forwarded GITHUB_TOKEN=" + ghToken})
	if len(qe.texts) != 1 || len(idx.queries) != 1 {
		t.Fatalf("%d embeds, %d index queries; want one each", len(qe.texts), len(idx.queries))
	}
	for what, text := range map[string]string{"embedder": qe.texts[0], "lists": idx.queries[0].Text} {
		if strings.Contains(text, "ghp_") || !strings.Contains(text, "[REDACTED:") {
			t.Errorf("%s saw %q, want the token replaced by a placeholder", what, text)
		}
	}
}

func TestSearchQueryModeSinglePage(t *testing.T) {
	e := newSearchEnv(t)
	fs := make([]fixture, 30)
	for i := range fs {
		fs[i] = fixture{title: fmt.Sprintf("flaky widget test number %d", i)}
	}
	e.seed(t, fs)
	s := e.searcher(nil)
	for _, tc := range []struct {
		limit *int
		want  int
	}{{ip(10), 10}, {nil, 10}, {ip(50), 30}, {ip(1), 1}} {
		out := e.search(t, s, papercuts.SearchInput{Query: "widget", Limit: tc.limit})
		if len(out.Results) != tc.want || out.NextCursor != "" {
			t.Errorf("limit %v: %d results, next_cursor %q; want %d and none", tc.limit, len(out.Results), out.NextCursor, tc.want)
		}
	}
}

func TestSearchDegradedWhenEmbeddingsDisabled(t *testing.T) {
	e := newSearchEnv(t)
	id := e.create(t, "docker build cache is ignored", nil)
	qe := &queryRecorder{QueryEmbedder: embed.New(config.Embedding{Enabled: false})}
	s := e.searcher(qe)
	for _, in := range []papercuts.SearchInput{{Query: "docker"}, {}} {
		out := e.search(t, s, in)
		if !slices.Equal(out.Degraded, []string{"vector"}) {
			t.Errorf("query %q: degraded = %v, want [vector]", in.Query, out.Degraded)
		}
		if _, ok := find(out.Results, id); !ok {
			t.Errorf("query %q: results %v, want %d", in.Query, ids(out.Results), id)
		}
		for _, r := range out.Results {
			if slices.Contains(r.Match, papercuts.MatchVector) {
				t.Errorf("query %q: result %d matched by vector", in.Query, r.ID)
			}
		}
	}
	if len(qe.texts) != 0 {
		t.Errorf("the disabled embedder was called %d times", len(qe.texts))
	}
}

func TestSearchImpliedInactive(t *testing.T) {
	e := newSearchEnv(t)
	active := e.create(t, "active papercut", nil)
	fixed := e.create(t, "fixed papercut", nil)
	wontFix := e.create(t, "wont fix papercut", nil)
	e.resolve(t, fixed, papercuts.ResolutionFixed, "fixed")
	e.resolve(t, wontFix, papercuts.ResolutionWontFix, "accepted")
	s := e.searcher(nil)

	out := e.search(t, s, papercuts.SearchInput{Resolution: sp("fixed")})
	if got := ids(out.Results); !slices.Equal(got, []int64{fixed}) {
		t.Errorf("resolution fixed: %v, want [%d]", got, fixed)
	}
	out = e.search(t, s, papercuts.SearchInput{ResolvedSince: sp("2000-01-01T00:00:00Z")})
	got := ids(out.Results)
	slices.Sort(got)
	if !slices.Equal(got, []int64{fixed, wontFix}) {
		t.Errorf("resolved_since: %v, want the inactive %d and %d (not the active %d)", got, fixed, wontFix, active)
	}
	for _, r := range out.Results {
		if r.Active || r.Resolution == nil || r.ResolvedAt == nil {
			t.Errorf("resolved_since: result %+v is not inactive", r.Summary)
		}
	}
	// The same filters in query mode.
	out = e.search(t, s, papercuts.SearchInput{Query: "papercut", Resolution: sp("fixed")})
	if got := ids(out.Results); !slices.Equal(got, []int64{fixed}) {
		t.Errorf("query, resolution fixed: %v, want [%d]", got, fixed)
	}
}

// sortCompare orders summaries as a browse sort does: every key
// descending, then id descending.
func sortCompare(sort papercuts.SearchSort) func(a, b papercuts.Summary) int {
	return func(a, b papercuts.Summary) int {
		var c int
		switch sort {
		case papercuts.SortLastSeen:
			c = b.LastSeenAt.Compare(a.LastSeenAt)
		case papercuts.SortOccurrences:
			c = cmp.Compare(b.OccurrenceCount, a.OccurrenceCount)
		case papercuts.SortSeverity:
			c = cmp.Or(b.Severity.Compare(a.Severity), cmp.Compare(b.OccurrenceCount, a.OccurrenceCount))
		case papercuts.SortCreated:
			c = b.CreatedAt.Compare(a.CreatedAt)
		case papercuts.SortResolved:
			c = b.ResolvedAt.Compare(*a.ResolvedAt)
		}
		return cmp.Or(c, cmp.Compare(b.ID, a.ID))
	}
}

func summaries(rs []papercuts.SearchResult) []papercuts.Summary {
	out := make([]papercuts.Summary, len(rs))
	for i, r := range rs {
		out[i] = r.Summary
	}
	return out
}

// sortCorpus seeds 10 papercuts with ties in every sort key: 8 in one
// transaction (one created_at) and 2 in a second; last_seen_at, counts,
// and severities with repeats; and 6 of them closed, with repeated
// resolved_at values.
func (e searchEnv) sortCorpus(t *testing.T) []int64 {
	t.Helper()
	sev := []papercuts.Severity{"high", "low", "high", "medium", "medium", "low", "high", "medium", "low", "high"}
	fs := make([]fixture, len(sev))
	for i := range fs {
		fs[i] = fixture{title: fmt.Sprintf("sortable papercut %d", i), severity: sev[i]}
	}
	all := append(e.seed(t, fs[:8]), e.seed(t, fs[8:])...)
	// Sub-second, so a cursor must carry the microseconds exactly.
	base := time.Date(2026, 3, 1, 12, 0, 0, 123456000, time.UTC)
	hours := []int{2, 1, 2, 0, 0, 1, 2, 1, 0, 3}
	counts := []int{3, 1, 3, 2, 2, 1, 3, 2, 1, 3}
	for i, id := range all {
		e.setLastSeen(t, id, base.Add(time.Duration(hours[i])*time.Hour))
		e.setCount(t, id, counts[i])
	}
	for i, id := range all[:6] {
		e.resolve(t, id, papercuts.ResolutionFixed, "fixed")
		e.setResolvedAt(t, id, base.Add(time.Duration(i%3)*time.Hour))
	}
	return all
}

func TestBrowseSorts(t *testing.T) {
	e := newSearchEnv(t)
	all := e.sortCorpus(t)
	s := e.searcher(nil)
	for _, sort := range papercuts.SearchSorts {
		t.Run(string(sort), func(t *testing.T) {
			in := papercuts.SearchInput{Sort: sp(string(sort)), State: sp("any"), Limit: ip(50)}
			want := all
			if sort == papercuts.SortResolved {
				in.State, want = sp("inactive"), all[:6]
			}
			out := e.search(t, s, in)
			got := summaries(out.Results)
			if len(got) != len(want) {
				t.Fatalf("%d results, want %d", len(got), len(want))
			}
			sorted := slices.Clone(got)
			slices.SortStableFunc(sorted, sortCompare(sort))
			if !slices.Equal(ids(out.Results), idsOf(sorted)) {
				t.Errorf("order %v, want %v", ids(out.Results), idsOf(sorted))
			}
			// The corpus has ties in the sort key, broken by id.
			ties := false
			for i := 1; i < len(got); i++ {
				a, b := got[i-1], got[i]
				a.ID, b.ID = 0, 0
				if sortCompare(sort)(a, b) == 0 {
					ties = true
				}
			}
			if !ties {
				t.Error("the corpus has no ties under this sort")
			}
		})
	}
}

func idsOf(ss []papercuts.Summary) []int64 {
	out := make([]int64, len(ss))
	for i, s := range ss {
		out[i] = s.ID
	}
	return out
}

// pages collects every page of in at limit, and fails if it does not end
// within max pages. It returns every id in page order and the page sizes.
func (e searchEnv) pages(t *testing.T, s *papercuts.Searcher, in papercuts.SearchInput, limit int) ([]papercuts.SearchResult, []int) {
	t.Helper()
	var all []papercuts.SearchResult
	var sizes []int
	in.Limit = ip(limit)
	for range 20 {
		out := e.search(t, s, in)
		all = append(all, out.Results...)
		sizes = append(sizes, len(out.Results))
		if out.NextCursor == "" {
			return all, sizes
		}
		in.Cursor = sp(out.NextCursor)
	}
	t.Fatal("pagination did not end")
	return nil, nil
}

// checkPaging pages through in with limit 3 and compares the result with one
// unpaged read: every id exactly once, in the same order, and no next_cursor
// on the last page.
func (e searchEnv) checkPaging(t *testing.T, s *papercuts.Searcher, in papercuts.SearchInput, wantN int) []papercuts.SearchResult {
	t.Helper()
	paged, sizes := e.pages(t, s, in, 3)
	in.Limit = ip(50)
	whole := e.search(t, s, in)
	if whole.NextCursor != "" {
		t.Errorf("unpaged read has a next_cursor")
	}
	if len(whole.Results) != wantN {
		t.Fatalf("unpaged read: %d results, want %d", len(whole.Results), wantN)
	}
	if !slices.Equal(ids(paged), ids(whole.Results)) {
		t.Errorf("paged %v (page sizes %v), want %v", ids(paged), sizes, ids(whole.Results))
	}
	seen := map[int64]bool{}
	for _, id := range ids(paged) {
		if seen[id] {
			t.Errorf("id %d returned twice", id)
		}
		seen[id] = true
	}
	return paged
}

func TestBrowsePaginationTies(t *testing.T) {
	e := newSearchEnv(t)
	fs := make([]fixture, 10)
	for i := range fs {
		fs[i] = fixture{title: fmt.Sprintf("paged papercut %d", i)}
	}
	got := e.seed(t, fs)
	for i, n := range []int{1, 1, 1, 2, 2, 2, 3, 3, 1, 2} {
		e.setCount(t, got[i], n)
	}
	e.checkPaging(t, e.searcher(nil), papercuts.SearchInput{Sort: sp("occurrences")}, 10)
}

func TestBrowsePaginationPreferred(t *testing.T) {
	e := newSearchEnv(t)
	fs := make([]fixture, 10)
	for i := range fs {
		repo := "c/d"
		if i < 3 {
			repo = "a/b"
		}
		fs[i] = fixture{title: fmt.Sprintf("preferred paging %d", i), context: map[string]any{"repo_name": repo}}
	}
	got := e.seed(t, fs)
	// The fourth preferred papercut matches through an occurrence's context.
	if _, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: got[7], Context: map[string]any{"repo_name": "a/b"}}); err != nil {
		t.Fatal(err)
	}
	for i, n := range []int{2, 2, 1, 2, 2, 1, 1, 3, 2, 1} {
		e.setCount(t, got[i], n)
	}
	preferred := map[int64]bool{got[0]: true, got[1]: true, got[2]: true, got[7]: true}

	in := papercuts.SearchInput{Sort: sp("occurrences"), ContextPrefer: map[string]any{"repo_name": "a/b"}}
	paged := e.checkPaging(t, e.searcher(nil), in, 10)
	for i, r := range paged {
		want := i < 4
		if preferred[r.ID] != want {
			t.Errorf("position %d: papercut %d preferred %v, want the 4 preferred first", i, r.ID, preferred[r.ID])
		}
		if has := slices.Contains(r.Match, papercuts.MatchContext); has != preferred[r.ID] {
			t.Errorf("papercut %d: match %v, preferred %v", r.ID, r.Match, preferred[r.ID])
		}
	}
	// Within each block the sort applies.
	for _, block := range [][]papercuts.SearchResult{paged[:4], paged[4:]} {
		ss := summaries(block)
		if !slices.IsSortedFunc(ss, sortCompare(papercuts.SortOccurrences)) {
			t.Errorf("block %v is not in occurrences order", idsOf(ss))
		}
	}
}

func TestBrowsePaginationResolved(t *testing.T) {
	e := newSearchEnv(t)
	fs := make([]fixture, 10)
	for i := range fs {
		fs[i] = fixture{title: fmt.Sprintf("resolved paging %d", i)}
	}
	got := e.seed(t, fs)
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range got {
		e.resolve(t, id, papercuts.ResolutionFixed, "fixed")
		e.setResolvedAt(t, id, base.Add(time.Duration(i%4)*time.Minute))
	}
	e.create(t, "an active papercut", nil)
	paged := e.checkPaging(t, e.searcher(nil), papercuts.SearchInput{Sort: sp("resolved"), State: sp("inactive")}, 10)
	if !slices.IsSortedFunc(summaries(paged), sortCompare(papercuts.SortResolved)) {
		t.Errorf("paged results %v are not in resolved order", ids(paged))
	}
}

// TestBrowsePaginationEverySort pages through the sort corpus, which has
// ties and sub-second timestamps, under every sort, with and without
// context_prefer.
func TestBrowsePaginationEverySort(t *testing.T) {
	e := newSearchEnv(t)
	all := e.sortCorpus(t)
	// Two of the corpus are preferred, through their metadata context.
	for _, id := range []int64{all[1], all[6]} {
		if _, err := e.svc.Update(ctx, papercuts.UpdateRequest{
			ID: id, ContextPatch: papercuts.Some[any](map[string]any{"team": "x"}),
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := e.searcher(nil)
	for _, sort := range papercuts.SearchSorts {
		for _, prefer := range []map[string]any{nil, {"team": "x"}} {
			t.Run(fmt.Sprintf("%s/prefer=%v", sort, prefer != nil), func(t *testing.T) {
				in := papercuts.SearchInput{Sort: sp(string(sort)), State: sp("any"), ContextPrefer: prefer}
				n := len(all)
				if sort == papercuts.SortResolved {
					in.State, n = sp("inactive"), 6
				}
				e.checkPaging(t, s, in, n)
			})
		}
	}
}

// setPRURL sets id's metadata context github.pr_url to v through
// Service.Update, as the fix skill does when the fixing pull request opens.
func (e searchEnv) setPRURL(t *testing.T, id int64, v any) {
	t.Helper()
	e.update(t, papercuts.UpdateRequest{
		ID: id, ContextPatch: papercuts.Some[any](map[string]any{"github": map[string]any{"pr_url": v}}),
	})
}

// TestSearchFixPRURL covers #71 AC1.1: an active papercut whose github.pr_url is
// a GitHub pull request URL carries it as fix_pr_url in browse-mode and
// query-mode results.
func TestSearchFixPRURL(t *testing.T) {
	e := newSearchEnv(t)
	const url = "https://github.com/o/r/pull/8"
	id := e.create(t, "terraform plan hangs on a locked state", nil)
	other := e.create(t, "terraform init downloads providers twice", nil)
	e.setPRURL(t, id, url)
	s := e.searcher(nil)
	for name, in := range map[string]papercuts.SearchInput{
		"browse": {},
		"query":  {Query: "terraform"},
	} {
		out := e.search(t, s, in)
		r, ok := find(out.Results, id)
		if !ok {
			t.Fatalf("%s: %d not in %v", name, id, ids(out.Results))
		}
		if r.FixPRURL == nil || *r.FixPRURL != url {
			t.Errorf("%s: fix_pr_url = %v, want %s", name, r.FixPRURL, url)
		}
		if r, ok := find(out.Results, other); !ok || r.FixPRURL != nil {
			t.Errorf("%s: papercut with no github.pr_url: found %v, fix_pr_url %v; want found, none", name, ok, r.FixPRURL)
		}
	}
}

// TestSearchFixPRURLAbsent covers #71 AC1.2: an inactive papercut with a
// pull request URL, active papercuts whose github.pr_url is not a GitHub
// pull request URL or whose github is not an object, and an active papercut
// with no github.pr_url. None carries fix_pr_url in a state "any" search.
func TestSearchFixPRURLAbsent(t *testing.T) {
	e := newSearchEnv(t)
	s := e.searcher(nil)
	check := func(t *testing.T, id int64) {
		t.Helper()
		for name, in := range map[string]papercuts.SearchInput{
			"browse": {State: sp("any"), Limit: new(papercuts.MaxSearchLimit)},
			"query":  {Query: "papercut", State: sp("any"), Limit: new(papercuts.MaxSearchLimit)},
		} {
			r, ok := find(e.search(t, s, in).Results, id)
			if !ok {
				t.Fatalf("%s: %d not found", name, id)
			}
			if r.FixPRURL != nil {
				t.Errorf("%s: fix_pr_url = %q, want none", name, *r.FixPRURL)
			}
		}
	}

	t.Run("inactive", func(t *testing.T) {
		id := e.create(t, "inactive papercut with a pull request", nil)
		e.setPRURL(t, id, "https://github.com/o/r/pull/8")
		e.resolve(t, id, papercuts.ResolutionFixed, "fixed by pull 8")
		if pr := e.get(t, id).Metadata.Context["github"]; pr == nil {
			t.Fatalf("resolving removed github.pr_url; want it kept")
		}
		check(t, id)
	})

	t.Run("not a pull request URL", func(t *testing.T) {
		for _, v := range []any{
			8,
			map[string]any{"url": "https://github.com/o/r/pull/8"},
			"file:///home/o/r/pull/8",
			"http://github.com/o/r/pull/8",
			"https://gitlab.com/o/r/pull/8",
			"https://github.com.example.com/o/r/pull/8",
			"https://github.com/o/r/issues/8",
			"https://github.com/o/r",
			"https://github.com/o/r/pull/8/files",
			"https://github.com/o/r/pull/8 and more",
			"https://github.com/o/r/pull/8\n",
		} {
			t.Run(fmt.Sprintf("%#v", v), func(t *testing.T) {
				id := e.create(t, fmt.Sprintf("papercut with pr_url %#v", v), nil)
				e.setPRURL(t, id, v)
				check(t, id)
			})
		}
	})

	t.Run("github not an object", func(t *testing.T) {
		for _, v := range []any{
			"https://github.com/o/r/pull/8",
			[]any{"https://github.com/o/r/pull/8"},
		} {
			t.Run(fmt.Sprintf("%#v", v), func(t *testing.T) {
				id := e.create(t, fmt.Sprintf("papercut with github %#v", v), nil)
				e.update(t, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](map[string]any{"github": v})})
				if got := e.get(t, id).Metadata.Context["github"]; fmt.Sprint(got) != fmt.Sprint(v) {
					t.Fatalf("metadata context github = %#v, want %#v", got, v)
				}
				check(t, id)
			})
		}
	})

	t.Run("no github.pr_url", func(t *testing.T) {
		id := e.create(t, "papercut with only an issue link", nil)
		e.update(t, papercuts.UpdateRequest{
			ID: id, ContextPatch: papercuts.Some[any](map[string]any{"github": map[string]any{"issue_url": "https://github.com/o/r/issues/7"}}),
		})
		check(t, id)
	})
}

// TestSearchRelatedThroughNote covers #71 AC2.2: a note on papercut A whose
// context is {"related": [B]} makes A match context_filter
// {"related": [B]}, and B does not match it. The id is a JSON integer: the
// same id as a string does not match.
func TestSearchRelatedThroughNote(t *testing.T) {
	e := newSearchEnv(t)
	a := e.create(t, "pnpm install fails on a stale lockfile", nil)
	b := e.create(t, "renovate lockfile updates break the cache key", nil)
	if _, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{
		ID: a, Kind: papercuts.AddendumNote, Body: "Overlaps the cache key papercut.",
		Context: map[string]any{"related": []any{b}},
	}); err != nil {
		t.Fatal(err)
	}
	s := e.searcher(nil)
	out := e.search(t, s, papercuts.SearchInput{ContextFilter: map[string]any{"related": []any{b}}})
	if got := ids(out.Results); !slices.Equal(got, []int64{a}) {
		t.Errorf("context_filter related [%d]: %v, want [%d] (not %d)", b, got, a, b)
	}
	out = e.search(t, s, papercuts.SearchInput{ContextFilter: map[string]any{"related": []any{fmt.Sprint(b)}}})
	if got := ids(out.Results); len(got) != 0 {
		t.Errorf("context_filter related [%q]: %v, want none", fmt.Sprint(b), got)
	}
}
