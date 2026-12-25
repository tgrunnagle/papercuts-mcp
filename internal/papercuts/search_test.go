package papercuts_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// fakeIndex records every call and answers from fixed results.
type fakeIndex struct {
	results []papercuts.SearchResult
	hits    []papercuts.BrowseHit
	queries []papercuts.IndexQuery
	browses []papercuts.IndexBrowse
}

func (f *fakeIndex) Query(_ context.Context, q papercuts.IndexQuery) ([]papercuts.SearchResult, error) {
	f.queries = append(f.queries, q)
	return f.results, nil
}

// Browse returns the hits after b.After (by id, descending) up to b.Limit:
// the fake's hits are in id-descending order.
func (f *fakeIndex) Browse(_ context.Context, b papercuts.IndexBrowse) ([]papercuts.BrowseHit, error) {
	f.browses = append(f.browses, b)
	var out []papercuts.BrowseHit
	for _, h := range f.hits {
		if b.After != nil && h.ID >= b.After.ID {
			continue
		}
		if len(out) == b.Limit {
			break
		}
		out = append(out, h)
	}
	return out, nil
}

func (f *fakeIndex) calls() int { return len(f.queries) + len(f.browses) }

func hits(ids ...int64) []papercuts.BrowseHit {
	out := make([]papercuts.BrowseHit, len(ids))
	t := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range ids {
		out[i] = papercuts.BrowseHit{Summary: papercuts.Summary{
			ID: id, Severity: papercuts.SeverityMedium, OccurrenceCount: int(id), LastSeenAt: t, CreatedAt: t, ResolvedAt: &t,
		}}
	}
	return out
}

func searcher(idx papercuts.SearchIndex, e papercuts.QueryEmbedder, log *slog.Logger) *papercuts.Searcher {
	return papercuts.NewSearcher(idx, redact.New(true), e, papercuts.SearcherOptions{Logger: log})
}

func sp(s string) *string { return &s }
func ip(n int) *int       { return &n }

// rejected runs in with a recording embedder and index, and returns its
// *ValidationError. It fails the test when the search is accepted, or when
// it called the embedder or the index (AC3.7).
func rejected(t *testing.T, in papercuts.SearchInput) *papercuts.ValidationError {
	t.Helper()
	idx := &fakeIndex{}
	e := embed.NewFake("test-model", 4)
	_, err := searcher(idx, e, nil).Search(context.Background(), in)
	var ve *papercuts.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Search(%+v): err = %v, want a *ValidationError", in, err)
	}
	if n := len(e.Calls()); n != 0 {
		t.Errorf("Search(%+v): %d embedder calls, want none", in, n)
	}
	if n := idx.calls(); n != 0 {
		t.Errorf("Search(%+v): %d index calls, want none", in, n)
	}
	return ve
}

// wantMentions fails unless msg contains every part.
func wantMentions(t *testing.T, msg string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(msg, p) {
			t.Errorf("message %q does not mention %q", msg, p)
		}
	}
}

func TestSearchParamRules(t *testing.T) {
	cases := []struct {
		name  string
		in    papercuts.SearchInput
		field string
		parts []string
	}{
		{"resolution with state active",
			papercuts.SearchInput{Resolution: sp("fixed"), State: sp("active")}, "resolution",
			[]string{"resolution", "state: active"}},
		{"resolved_since with state active",
			papercuts.SearchInput{ResolvedSince: sp("2026-01-01T00:00:00Z"), State: sp("active")}, "resolved_since",
			[]string{"resolved_since", "state: active"}},
		{"sort resolved with default state",
			papercuts.SearchInput{Sort: sp("resolved")}, "sort", []string{"sort: resolved", "state: inactive", "got state: active"}},
		{"sort resolved with state any",
			papercuts.SearchInput{Sort: sp("resolved"), State: sp("any")}, "sort", []string{"sort: resolved", "got state: any"}},
		{"sort resolved with state active",
			papercuts.SearchInput{Sort: sp("resolved"), State: sp("active")}, "sort", []string{"sort: resolved"}},
		{"query with sort",
			papercuts.SearchInput{Query: "docker", Sort: sp("last_seen")}, "sort", []string{"sort"}},
		{"query with cursor",
			papercuts.SearchInput{Query: "docker", Cursor: sp("abc")}, "cursor", []string{"cursor"}},
		{"limit 0", papercuts.SearchInput{Limit: ip(0)}, "limit", []string{"limit", "1 to 50"}},
		{"limit 51", papercuts.SearchInput{Limit: ip(51)}, "limit", []string{"limit", "1 to 50"}},
		{"context_filter not an object",
			papercuts.SearchInput{ContextFilter: []any{"x"}}, "context_filter", []string{"context_filter", "JSON object"}},
		{"context_filter a string",
			papercuts.SearchInput{ContextFilter: "repo"}, "context_filter", []string{"context_filter", "JSON object"}},
		{"context_prefer not an object",
			papercuts.SearchInput{Query: "x", ContextPrefer: 3.0}, "context_prefer", []string{"context_prefer", "JSON object"}},
		{"context_prefer with a bad key",
			papercuts.SearchInput{ContextPrefer: map[string]any{"a.b": "x"}}, "context_prefer", []string{"context_prefer"}},
		{"query with NUL", papercuts.SearchInput{Query: "a\x00b"}, "query", []string{"query"}},
		{"query too long", papercuts.SearchInput{Query: strings.Repeat("é", papercuts.MaxSearchQueryLen+1)}, "query",
			[]string{"query", "at most 1000 characters", "got 1001"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ve := rejected(t, tc.in)
			if ve.Field != tc.field {
				t.Errorf("field = %q, want %q (%v)", ve.Field, tc.field, ve)
			}
			wantMentions(t, ve.Error(), tc.parts...)
		})
	}
}

func TestSearchParamDefaults(t *testing.T) {
	idx := &fakeIndex{}
	s := searcher(idx, nil, nil)
	if _, err := s.Search(context.Background(), papercuts.SearchInput{Query: "  \t "}); err != nil {
		t.Fatal(err)
	}
	if len(idx.browses) != 1 || len(idx.queries) != 0 {
		t.Fatalf("whitespace-only query: %d browses, %d queries; want browse mode", len(idx.browses), len(idx.queries))
	}
	b := idx.browses[0]
	if b.Filter.State != papercuts.SearchStateActive || b.Sort != papercuts.SortLastSeen || b.Limit != papercuts.DefaultSearchLimit+1 {
		t.Errorf("defaults: state %q, sort %q, limit %d; want active, last_seen, %d (the limit plus one)",
			b.Filter.State, b.Sort, b.Limit, papercuts.DefaultSearchLimit+1)
	}

	if _, err := s.Search(context.Background(), papercuts.SearchInput{Query: "docker"}); err != nil {
		t.Fatal(err)
	}
	if q := idx.queries[0]; q.Limit != papercuts.DefaultSearchLimit || q.Filter.State != papercuts.SearchStateActive {
		t.Errorf("query defaults: limit %d, state %q; want %d, active", q.Limit, q.Filter.State, papercuts.DefaultSearchLimit)
	}

	for _, in := range []papercuts.SearchInput{
		{Resolution: sp("fixed")},
		{ResolvedSince: sp("2026-01-01T00:00:00Z")},
		{Resolution: sp("fixed"), Sort: sp("resolved")},
	} {
		idx := &fakeIndex{}
		if _, err := searcher(idx, nil, nil).Search(context.Background(), in); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if got := idx.browses[0].Filter.State; got != papercuts.SearchStateInactive {
			t.Errorf("%+v: state = %q, want implied inactive", in, got)
		}
	}
}

func TestSearchParamFormats(t *testing.T) {
	cases := []struct {
		name  string
		in    papercuts.SearchInput
		field string
		parts []string
	}{
		{"seen_since not RFC 3339", papercuts.SearchInput{SeenSince: sp("2026-01-01")}, "seen_since",
			[]string{"seen_since", "RFC 3339", `"2026-01-01"`}},
		{"resolved_since not RFC 3339", papercuts.SearchInput{ResolvedSince: sp("yesterday")}, "resolved_since",
			[]string{"resolved_since", "RFC 3339"}},
		{"unknown state", papercuts.SearchInput{State: sp("open")}, "state",
			[]string{"state", "active, inactive, any"}},
		{"empty state", papercuts.SearchInput{State: sp("")}, "state", []string{"state", "active, inactive, any"}},
		{"unknown resolution", papercuts.SearchInput{Resolution: sp("done")}, "resolution",
			[]string{"resolution", "fixed, obsolete, duplicate, wont_fix, invalid"}},
		{"unknown type", papercuts.SearchInput{Type: sp("chore")}, "type", []string{"type", "friction, bug"}},
		{"empty type", papercuts.SearchInput{Type: sp("")}, "type", []string{"type", "friction, bug"}},
		{"unknown severity_min", papercuts.SearchInput{SeverityMin: sp("critical")}, "severity_min",
			[]string{"severity_min", "low, medium, high"}},
		{"unknown sort", papercuts.SearchInput{Sort: sp("newest")}, "sort",
			[]string{"sort", "last_seen, occurrences, severity, created, resolved"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ve := rejected(t, tc.in)
			if ve.Field != tc.field {
				t.Errorf("field = %q, want %q (%v)", ve.Field, tc.field, ve)
			}
			wantMentions(t, ve.Error(), tc.parts...)
		})
	}

	// Accepted forms, including a fractional second and an offset.
	idx := &fakeIndex{}
	_, err := searcher(idx, nil, nil).Search(context.Background(), papercuts.SearchInput{
		SeenSince: sp("2026-01-02T15:04:05.123+02:00"), State: sp("any"), Type: sp("bug"), SeverityMin: sp("high"),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := idx.browses[0].Filter
	if f.SeenSince == nil || !f.SeenSince.Equal(time.Date(2026, 1, 2, 13, 4, 5, 123e6, time.UTC)) {
		t.Errorf("seen_since = %v", f.SeenSince)
	}
	if f.SeverityMin == nil || *f.SeverityMin != papercuts.SeverityHigh || f.State != papercuts.SearchStateAny ||
		f.Type == nil || *f.Type != papercuts.TypeBug {
		t.Errorf("filter = %+v", f)
	}
}

// TestSearchValidatesBeforeEmbedding runs rejected searches that would be
// query mode, so they would embed if validation came later.
func TestSearchValidatesBeforeEmbedding(t *testing.T) {
	for _, in := range []papercuts.SearchInput{
		{Query: "docker", Limit: ip(0)},
		{Query: "docker", State: sp("open")},
		{Query: "docker", SeenSince: sp("today")},
		{Query: "docker", Resolution: sp("fixed"), State: sp("active")},
		{Query: "docker", Sort: sp("severity")},
		{Query: "docker", Cursor: sp("x")},
		{Query: "docker", ContextFilter: "x"},
		{Cursor: sp("!!!")},
	} {
		_ = rejected(t, in)
	}
}

func TestCursorMalformed(t *testing.T) {
	// A real cursor, to derive near misses from.
	idx := &fakeIndex{hits: hits(9, 8, 7)}
	out, err := searcher(idx, nil, nil).Search(context.Background(), papercuts.SearchInput{Limit: ip(1)})
	if err != nil || out.NextCursor == "" {
		t.Fatalf("first page: %v, next_cursor %q", err, out.NextCursor)
	}
	for _, c := range []string{
		"!!!",
		"bm90IGpzb24",        // "not json"
		"e30",                // {}
		"eyJ2IjoyfQ",         // {"v":2}
		out.NextCursor + "x", // trailing garbage
		out.NextCursor[:10],  // truncated
		strings.Repeat("A", 4096),
	} {
		ve := rejected(t, papercuts.SearchInput{Cursor: sp(c), Limit: ip(1)})
		if ve.Field != "cursor" {
			t.Errorf("cursor %.20q: field = %q, want cursor (%v)", c, ve.Field, ve)
		}
		wantMentions(t, ve.Error(), "cursor")
	}
}

func TestCursorBinding(t *testing.T) {
	ctx := context.Background()
	base := papercuts.SearchInput{
		ContextFilter: map[string]any{"repo_name": "a/b"}, ContextPrefer: map[string]any{"os": "linux"},
		Sort: sp("occurrences"), Limit: ip(2),
	}
	idx := &fakeIndex{hits: hits(9, 8, 7, 6, 5)}
	s := searcher(idx, nil, nil)
	out, err := s.Search(ctx, base)
	if err != nil || out.NextCursor == "" {
		t.Fatalf("first page: %v, next_cursor %q", err, out.NextCursor)
	}
	cursor := out.NextCursor
	if strings.ContainsAny(cursor, "+/=") {
		t.Errorf("cursor %q is not URL-safe", cursor)
	}

	// The same search with the cursor, and a different limit, continues.
	next := base
	next.Cursor, next.Limit = sp(cursor), ip(3)
	out, err = s.Search(ctx, next)
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if after := idx.browses[len(idx.browses)-1].After; after == nil || after.ID != 8 || after.Count != 8 {
		t.Errorf("second page after = %+v, want the keyset of id 8", after)
	}
	if len(out.Results) != 3 || out.Results[0].ID != 7 {
		t.Errorf("second page = %v", out.Results)
	}

	changed := map[string]func(*papercuts.SearchInput){
		"context_filter":    func(in *papercuts.SearchInput) { in.ContextFilter = map[string]any{"repo_name": "a/c"} },
		"no context_filter": func(in *papercuts.SearchInput) { in.ContextFilter = nil },
		"context_prefer":    func(in *papercuts.SearchInput) { in.ContextPrefer = map[string]any{"os": "darwin"} },
		"no context_prefer": func(in *papercuts.SearchInput) { in.ContextPrefer = nil },
		"sort":              func(in *papercuts.SearchInput) { in.Sort = sp("severity") },
		"default sort":      func(in *papercuts.SearchInput) { in.Sort = nil },
		"state":             func(in *papercuts.SearchInput) { in.State = sp("any") },
		"type":              func(in *papercuts.SearchInput) { in.Type = sp("bug") },
		"severity_min":      func(in *papercuts.SearchInput) { in.SeverityMin = sp("high") },
		"resolution":        func(in *papercuts.SearchInput) { in.Resolution = sp("fixed") },
		"seen_since":        func(in *papercuts.SearchInput) { in.SeenSince = sp("2026-01-01T00:00:00Z") },
	}
	for name, change := range changed {
		in := base
		in.Cursor = sp(cursor)
		change(&in)
		ve := rejected(t, in)
		if ve.Field != "cursor" || ve.Error() != "cursor was issued for a different search; repeat the search without cursor" {
			t.Errorf("%s changed: error = %q (field %q)", name, ve.Error(), ve.Field)
		}
	}

	// A cursor issued with type: bug is refused with another type and with
	// none, and accepted with the same one (#88 AC2.4).
	bugs := papercuts.SearchInput{Type: sp("bug"), Limit: ip(1)}
	out, err = searcher(&fakeIndex{hits: hits(9, 8)}, nil, nil).Search(ctx, bugs)
	if err != nil || out.NextCursor == "" {
		t.Fatalf("first page of bugs: %v, %q", err, out.NextCursor)
	}
	for name, typ := range map[string]*string{"friction": sp("friction"), "none": nil} {
		ve := rejected(t, papercuts.SearchInput{Type: typ, Cursor: sp(out.NextCursor)})
		if ve.Field != "cursor" || ve.Error() != papercuts.ErrCursorMismatch {
			t.Errorf("cursor for type bug with type %s: error = %q (field %q)", name, ve.Error(), ve.Field)
		}
	}
	bugs.Cursor = sp(out.NextCursor)
	if _, err := searcher(&fakeIndex{hits: hits(9, 8)}, nil, nil).Search(ctx, bugs); err != nil {
		t.Errorf("cursor for type bug with type bug: %v", err)
	}

	// An equal search written differently still accepts the cursor: an
	// explicit default state, and a seen_since at another offset.
	a := papercuts.SearchInput{SeenSince: sp("2026-01-01T02:00:00+02:00"), Limit: ip(1)}
	idx = &fakeIndex{hits: hits(9, 8)}
	out, err = searcher(idx, nil, nil).Search(ctx, a)
	if err != nil || out.NextCursor == "" {
		t.Fatalf("first page: %v, %q", err, out.NextCursor)
	}
	b := papercuts.SearchInput{SeenSince: sp("2026-01-01T00:00:00Z"), State: sp("active"), Sort: sp("last_seen"), Cursor: sp(out.NextCursor)}
	if _, err := searcher(idx, nil, nil).Search(ctx, b); err != nil {
		t.Errorf("equal search: %v", err)
	}
}

func TestBrowseNextCursorOnlyWhenMore(t *testing.T) {
	idx := &fakeIndex{hits: hits(9, 8, 7)}
	s := searcher(idx, nil, nil)
	out, err := s.Search(context.Background(), papercuts.SearchInput{Limit: ip(3)})
	if err != nil || out.NextCursor != "" || len(out.Results) != 3 {
		t.Errorf("exact page: %v, cursor %q, %d results; want no cursor", err, out.NextCursor, len(out.Results))
	}
	out, err = s.Search(context.Background(), papercuts.SearchInput{Limit: ip(2)})
	if err != nil || out.NextCursor == "" || len(out.Results) != 2 {
		t.Errorf("short page: %v, cursor %q, %d results; want a cursor", err, out.NextCursor, len(out.Results))
	}
}

// capture is a slog handler that records every record.
type capture struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (c *capture) Enabled(context.Context, slog.Level) bool { return true }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r.Clone())
	return nil
}
func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

// text renders a record's message and attributes.
func text(r slog.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteString(" " + a.String())
		return true
	})
	return b.String()
}

func TestSearchDegradedLogsOnce(t *testing.T) {
	const query = "docker compose hangs on sync"
	many := make([]papercuts.SearchResult, 20)
	for i := range many {
		many[i].ID = int64(i + 1)
	}

	// A failing embedder: one debug line for the search, none per result.
	h := &capture{}
	e := embed.NewFake("test-model", 4)
	e.RejectAll()
	s := searcher(&fakeIndex{results: many}, e, slog.New(h))
	out, err := s.Search(context.Background(), papercuts.SearchInput{Query: query, Limit: ip(20)})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Degraded) != 1 || out.Degraded[0] != "vector" {
		t.Errorf("degraded = %v, want [vector]", out.Degraded)
	}
	if len(h.recs) != 1 {
		t.Fatalf("%d log lines, want 1: %v", len(h.recs), h.recs)
	}
	if h.recs[0].Level != slog.LevelDebug {
		t.Errorf("level = %v, want debug", h.recs[0].Level)
	}
	for _, word := range strings.Fields(query) {
		if strings.Contains(text(h.recs[0]), word) {
			t.Errorf("log line %q contains query word %q", text(h.recs[0]), word)
		}
	}

	// Disabled embeddings: degraded, and no log line.
	h = &capture{}
	out, err = searcher(&fakeIndex{results: many}, embed.New(config.Embedding{Enabled: false}), slog.New(h)).
		Search(context.Background(), papercuts.SearchInput{Query: query})
	if err != nil || len(out.Degraded) != 1 {
		t.Fatalf("disabled: %v, degraded %v", err, out.Degraded)
	}
	if len(h.recs) != 0 {
		t.Errorf("disabled: %d log lines, want none: %v", len(h.recs), h.recs)
	}

	// A working embedder: not degraded, no log line.
	h = &capture{}
	out, err = searcher(&fakeIndex{results: many}, embed.NewFake("test-model", 4), slog.New(h)).
		Search(context.Background(), papercuts.SearchInput{Query: query})
	if err != nil || out.Degraded != nil || len(h.recs) != 0 {
		t.Errorf("working: %v, degraded %v, %d log lines; want no degradation and no log line", err, out.Degraded, len(h.recs))
	}
	if len(out.Results) != papercuts.DefaultSearchLimit {
		t.Errorf("working: %d results, want the default limit %d", len(out.Results), papercuts.DefaultSearchLimit)
	}
}

func TestSearchEmbedTimeout(t *testing.T) {
	e := embed.NewFake("test-model", 4)
	release := e.Block()
	defer release()
	idx := &fakeIndex{}
	s := papercuts.NewSearcher(idx, redact.New(true), e, papercuts.SearcherOptions{EmbedTimeout: 20 * time.Millisecond})
	out, err := s.Search(context.Background(), papercuts.SearchInput{Query: "docker"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Degraded) != 1 || idx.queries[0].Vector != nil {
		t.Errorf("timed-out embed: degraded %v, vector %v; want degraded and no vector", out.Degraded, idx.queries[0].Vector)
	}
}

// forge decodes cursor, applies edit to its JSON fields, and re-encodes it,
// keeping its binding hash.
func forge(t *testing.T, cursor string, edit func(map[string]any)) string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// TestCursorForged edits real cursors, keeping their binding hash, so each
// edit reaches the id, preferred, and keyset-shape checks of the cursor.
func TestCursorForged(t *testing.T) {
	set := func(k string, v any) func(map[string]any) { return func(m map[string]any) { m[k] = v } }
	del := func(k string) func(map[string]any) { return func(m map[string]any) { delete(m, k) } }
	togglePref := func(m map[string]any) {
		if _, ok := m["p"]; ok {
			delete(m, "p")
		} else {
			m["p"] = true
		}
	}
	const tooBig = float64(1 << 31)
	edits := map[string]map[string]func(map[string]any){
		"occurrences": {
			"no n": del("n"), "n 0": set("n", 0), "n past int32": set("n", tooBig),
			"with t": set("t", "2026-01-01T00:00:00Z"), "with s": set("s", "high"),
		},
		"severity": {
			"no s": del("s"), "no n": del("n"), "unknown s": set("s", "critical"),
			"n past int32": set("n", tooBig), "with t": set("t", "2026-01-01T00:00:00Z"),
		},
		"last_seen": {
			"no t": del("t"), "with n": set("n", 3), "with s": set("s", "high"),
		},
	}
	for sort, byName := range edits {
		for _, prefer := range []any{nil, map[string]any{"os": "linux"}} {
			base := papercuts.SearchInput{Sort: sp(sort), ContextPrefer: prefer, Limit: ip(1)}
			out, err := searcher(&fakeIndex{hits: hits(9, 8, 7)}, nil, nil).Search(context.Background(), base)
			if err != nil || out.NextCursor == "" {
				t.Fatalf("%s: first page: %v, next_cursor %q", sort, err, out.NextCursor)
			}
			// The unedited round trip is accepted, so the edits below are
			// what each rejection is about.
			ok := base
			ok.Cursor = sp(forge(t, out.NextCursor, func(map[string]any) {}))
			if _, err := searcher(&fakeIndex{}, nil, nil).Search(context.Background(), ok); err != nil {
				t.Fatalf("%s, prefer %v: re-encoded cursor rejected: %v", sort, prefer, err)
			}
			cases := map[string]func(map[string]any){"id 0": set("id", 0), "preferred toggled": togglePref}
			for name, edit := range byName {
				cases[name] = edit
			}
			for name, edit := range cases {
				in := base
				in.Cursor = sp(forge(t, out.NextCursor, edit))
				ve := rejected(t, in)
				if ve.Field != "cursor" || ve.Rule != papercuts.RuleCursor {
					t.Errorf("%s, prefer %v, %s: field %q rule %q, want cursor %q (%v)",
						sort, prefer, name, ve.Field, ve.Rule, papercuts.RuleCursor, ve)
				}
			}
		}
	}
}

// TestEmptyCursorIsOmitted: an empty cursor is no cursor, in either mode.
func TestEmptyCursorIsOmitted(t *testing.T) {
	idx := &fakeIndex{}
	s := searcher(idx, nil, nil)
	if _, err := s.Search(context.Background(), papercuts.SearchInput{Query: "docker", Cursor: sp("")}); err != nil {
		t.Fatalf("query mode: %v", err)
	}
	if len(idx.queries) != 1 {
		t.Errorf("query mode: %d index queries, want 1", len(idx.queries))
	}
	if _, err := s.Search(context.Background(), papercuts.SearchInput{Cursor: sp("")}); err != nil {
		t.Fatalf("browse mode: %v", err)
	}
	if len(idx.browses) != 1 || idx.browses[0].After != nil {
		t.Errorf("browse mode: browses %+v, want one first page (After nil)", idx.browses)
	}
}

func TestSearchQueryLengthLimit(t *testing.T) {
	idx := &fakeIndex{}
	q := strings.Repeat("é", papercuts.MaxSearchQueryLen)
	if _, err := searcher(idx, nil, nil).Search(context.Background(), papercuts.SearchInput{Query: q}); err != nil {
		t.Fatalf("a %d-character query: %v", papercuts.MaxSearchQueryLen, err)
	}
	ve := rejected(t, papercuts.SearchInput{Query: q + "x"})
	if ve.Rule != papercuts.RuleLength {
		t.Errorf("rule = %q, want %q", ve.Rule, papercuts.RuleLength)
	}
}

// zeroEmbedder returns an all-zero vector.
type zeroEmbedder struct{}

func (zeroEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return make([]float32, 4), nil
}
func (zeroEmbedder) Model() string { return "test-model" }

func TestSearchZeroVectorDegrades(t *testing.T) {
	idx := &fakeIndex{}
	out, err := searcher(idx, zeroEmbedder{}, nil).Search(context.Background(), papercuts.SearchInput{Query: "docker"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Degraded) != 1 || out.Degraded[0] != papercuts.DegradedVector {
		t.Errorf("degraded = %v, want [vector]", out.Degraded)
	}
	if len(idx.queries) != 1 || idx.queries[0].Vector != nil {
		t.Errorf("index queries %+v, want one without a vector", idx.queries)
	}
}

func TestSearchRedactsContexts(t *testing.T) {
	const token = "ghp_1234567890abcdefghijklmnopqrstuvwxyzAB"
	idx := &fakeIndex{}
	_, err := searcher(idx, nil, nil).Search(context.Background(), papercuts.SearchInput{
		Query:         "docker",
		ContextFilter: map[string]any{"GITHUB_TOKEN": "abc", "note": "uses " + token},
		ContextPrefer: map[string]any{"env": map[string]any{"API_KEY": "xyz"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	q := idx.queries[0]
	f, p := q.Filter.ContextFilter, q.Prefer
	if f["GITHUB_TOKEN"] != "[REDACTED:secret]" {
		t.Errorf("context_filter GITHUB_TOKEN = %v, want the secret placeholder", f["GITHUB_TOKEN"])
	}
	if n, _ := f["note"].(string); strings.Contains(n, "ghp_") || !strings.Contains(n, "[REDACTED:github_token]") {
		t.Errorf("context_filter note = %q, want the token replaced", n)
	}
	if env, _ := p["env"].(map[string]any); env["API_KEY"] != "[REDACTED:secret]" {
		t.Errorf("context_prefer = %v, want API_KEY redacted", p)
	}
}
