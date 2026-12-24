//go:build integration

package search

import (
	"errors"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// AC1.1: state selects active, inactive, or both.
func TestFilterState(t *testing.T) {
	e := newEnv(t)
	active := e.create(t, report("widget that stays open"))
	inactive := e.create(t, report("widget that was fixed"))
	e.close(t, inactive, papercuts.ResolutionFixed, nil)

	assertSet(t, "active", e.fullText(t, "widget", Filter{State: StateActive}), active)
	assertSet(t, "inactive", e.fullText(t, "widget", Filter{State: StateInactive}), inactive)
	assertSet(t, "any", e.fullText(t, "widget", anyState), active, inactive)
}

// AC1.2: resolution and severity_min, through the full-text and trigram
// lists. Every other filter field is run too.
func TestFilterResolutionAndSeverity(t *testing.T) {
	e := newEnv(t)
	c := e.seedFilterCorpus(t)
	for _, tc := range filterCases {
		t.Run(tc.name, func(t *testing.T) {
			assertSet(t, "full-text", e.fullText(t, "gadget", tc.f), tc.want(c)...)
			assertSet(t, "trigram", e.trigram(t, "gadget", tc.f), tc.want(c)...)
		})
	}
}

// AC1.3: seen_since and resolved_since, with rows before, at, and after each
// bound.
func TestFilterTimeBounds(t *testing.T) {
	e := newEnv(t)
	bound := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	ids := e.seed(t, []store.NewPapercut{report("widget before"), report("widget at"), report("widget after")})
	before, at, after := ids[0], ids[1], ids[2]
	times := map[int64]time.Time{before: bound.Add(-time.Second), at: bound, after: bound.Add(time.Second)}
	for id, ts := range times {
		e.close(t, id, papercuts.ResolutionFixed, nil)
		e.exec(t, "UPDATE papercut_search SET last_seen_at = $2 WHERE papercut_id = $1", id, ts)
		e.exec(t, "UPDATE papercut_metadata SET resolved_at = $2 WHERE papercut_id = $1", id, ts)
	}

	assertSet(t, "seen_since", e.fullText(t, "widget", Filter{State: StateAny, SeenSince: &bound}), at, after)
	assertSet(t, "resolved_since", e.fullText(t, "widget", Filter{State: StateInactive, ResolvedSince: &bound}), at, after)
	assertSet(t, "no bound", e.fullText(t, "widget", anyState), before, at, after)
}

// AC1.4: a context filter matches the report, an occurrence addendum, or the
// metadata context.
func TestContextFilterThreeSources(t *testing.T) {
	e := newEnv(t)
	inReport := report("widget in report")
	inReport.Context = repo("a/b")
	other := func(title string) store.NewPapercut {
		np := report(title)
		np.Context = repo("c/d")
		return np
	}
	ids := e.seed(t, []store.NewPapercut{inReport, other("widget in occurrence"), other("widget in metadata"), other("widget elsewhere")})
	fromReport, fromOccurrence, fromMetadata, unrelated := ids[0], ids[1], ids[2], ids[3]
	e.occurrence(t, fromOccurrence, repo("a/b"))
	e.occurrence(t, unrelated, repo("e/f"))
	e.patchContext(t, fromMetadata, repo("a/b"))

	f := Filter{State: StateAny, ContextFilter: repo("a/b")}
	assertSet(t, "context a/b", e.fullText(t, "widget", f), fromReport, fromOccurrence, fromMetadata)
}

// AC1.5: an array in the filter is contained in a longer array.
func TestContextFilterArrayContainment(t *testing.T) {
	e := newEnv(t)
	xy := report("widget with skills x and y")
	xy.Context = map[string]any{"skills": []any{"x", "y"}}
	y := report("widget with skill y")
	y.Context = map[string]any{"skills": []any{"y"}}
	ids := e.seed(t, []store.NewPapercut{xy, y})

	f := Filter{State: StateAny, ContextFilter: map[string]any{"skills": []any{"x"}}}
	assertSet(t, "skills [x]", e.fullText(t, "widget", f), ids[0])
}

// AC1.6: the context of a state_change addendum never matches.
func TestContextFilterIgnoresStateChange(t *testing.T) {
	e := newEnv(t)
	id := e.create(t, report("widget closed and reopened"))
	e.close(t, id, papercuts.ResolutionFixed, map[string]any{"github": map[string]any{"pr_url": "u"}})
	e.reopen(t, id)

	for _, cf := range []map[string]any{
		{"from": map[string]any{"active": true}},
		{"to": map[string]any{"active": false}},
		{"cleared": map[string]any{"github": map[string]any{"pr_url": "u"}}},
	} {
		// The state_change addendums do contain the filter, so a match would
		// have to come through them.
		if n := e.count(t, `SELECT count(*) FROM addendums
			WHERE papercut_id = $1 AND kind = 'state_change' AND context @> $2`, id, cf); n == 0 {
			t.Fatalf("fixture: no state_change addendum contains %v", cf)
		}
		assertSet(t, "filter "+mustJSON(t, cf), e.fullText(t, "widget", Filter{State: StateAny, ContextFilter: cf}))
	}
	assertSet(t, "empty context filter", e.fullText(t, "widget", Filter{State: StateAny, ContextFilter: map[string]any{}}), id)
}

// AC1.7: hostile values are bound, never interpolated, in every field that
// takes free input, and in the query text of each list.
func TestFilterValuesAreBound(t *testing.T) {
	e := newEnv(t)
	np := withVec(report("widget a/b"), vecAt(0.1, -1))
	np.Context = repo("a/b")
	id := e.create(t, np)
	tables := e.count(t, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'")

	for _, cf := range []map[string]any{
		repo(hostile),
		{hostile: "a/b"},
		{"repo_name": []any{hostile}},
		{"nested": map[string]any{hostile: hostile}},
	} {
		f := Filter{State: StateAny, ContextFilter: cf}
		assertSet(t, "full-text with "+mustJSON(t, cf), e.fullText(t, "widget", f))
		assertSet(t, "trigram with "+mustJSON(t, cf), e.trigram(t, "widget", f))
		assertSet(t, "vector with "+mustJSON(t, cf), hitIDs(e.vector(t, queryVec, f)))
	}
	for _, q := range []string{hostile, `"` + hostile, `'); DROP TABLE papercuts; --`} {
		assertSet(t, "full-text query "+q, e.fullText(t, q, anyState))
		assertSet(t, "trigram query "+q, e.trigram(t, q, anyState))
	}
	badType, badRes, badSev := papercuts.Type(hostile), papercuts.Resolution(hostile), papercuts.Severity(hostile)
	for name, f := range map[string]Filter{
		"state":        {State: State(hostile)},
		"type":         {State: StateAny, Type: &badType},
		"resolution":   {State: StateAny, Resolution: &badRes},
		"severity_min": {State: StateAny, SeverityMin: &badSev},
	} {
		_, ftErr := e.lists.FullText(ctx, "widget", f)
		_, trErr := e.lists.Trigram(ctx, "widget", f)
		_, vecErr := e.lists.Vector(ctx, queryVec, testModel, testDims, f)
		for list, err := range map[string]error{"full-text": ftErr, "trigram": trErr, "vector": vecErr} {
			var ve *papercuts.ValidationError
			if !errors.As(err, &ve) || ve.Field != name {
				t.Errorf("hostile %s through %s: err = %v, want a %s *papercuts.ValidationError", name, list, err, name)
			}
		}
	}

	if got := e.count(t, "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'"); got != tables {
		t.Errorf("public tables = %d after the hostile queries, want %d", got, tables)
	}
	if n := e.count(t, "SELECT count(*) FROM papercuts"); n != 1 {
		t.Errorf("papercuts rows = %d, want 1", n)
	}
	assertSet(t, "vector with a/b afterwards", hitIDs(e.vector(t, queryVec, Filter{State: StateAny, ContextFilter: repo("a/b")})), id)
}
