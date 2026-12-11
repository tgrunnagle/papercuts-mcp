//go:build integration

package search

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// described is a report with the given title and description.
func described(title, description string) store.NewPapercut {
	np := report(title)
	np.Description = description
	return np
}

// AC2.1: a word only in a note is found, and a title match (weight A) ranks
// above a note match (weight D).
func TestFullTextWeights(t *testing.T) {
	e := newEnv(t)
	// The title match gets the lower id, so id DESC alone would put it
	// second: only the weights can put it first.
	inTitle := e.create(t, described("flaky widget", "it fails sometimes"))
	inNote := e.create(t, described("flaky thing", "it fails sometimes"))
	e.addendum(t, inNote, papercuts.AddendumNote, "the widget broke again")
	e.create(t, described("unrelated", "nothing to see"))

	assertOrder(t, "widget", e.fullText(t, "widget", anyState), inTitle, inNote)
	assertOrder(t, "broke (note only)", e.fullText(t, "broke", anyState), inNote)
}

// #73 AC1.5: words found only in a papercut's root cause match it in full
// text, and the query-mode result says so with match fulltext and carries
// the root cause; because the root cause has the title's weight A, the
// root-cause papercut ranks above one whose note holds the same words
// (weight D).
func TestFullTextRootCause(t *testing.T) {
	e := newEnv(t)
	// The root-cause papercut gets the lower id, so id DESC alone would put
	// it second: only the weights can put it first.
	inRootCause := e.create(t, described("test_multiple_episodes_with_reset fails", "the episode loop asserts"))
	inNote := e.create(t, described("test_rollout_buffer fails", "the buffer check asserts"))
	e.create(t, described("unrelated", "nothing to see"))
	words := "NaN state endpoint"
	e.addendum(t, inRootCause, papercuts.AddendumRootCause, "the server returns NaN from the state endpoint")
	assertSet(t, words+" (root cause only)", e.fullText(t, words, anyState), inRootCause)

	e.addendum(t, inNote, papercuts.AddendumNote, "the server returns NaN from the state endpoint")
	assertOrder(t, words, e.fullText(t, words, anyState), inRootCause, inNote)

	res, err := NewEngine(e.lists, testDims).Query(ctx, papercuts.IndexQuery{
		Text: words, Filter: papercuts.SearchFilter{State: papercuts.SearchStateAny}, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) < 2 || res[0].ID != inRootCause || res[1].ID != inNote {
		t.Fatalf("query %q returned %+v, want %d then %d", words, res, inRootCause, inNote)
	}
	if !slices.Contains(res[0].Match, papercuts.MatchFullText) {
		t.Errorf("match = %v, want it to include fulltext", res[0].Match)
	}
	if rc := res[0].RootCause; rc == nil || *rc != "the server returns NaN from the state endpoint" {
		t.Errorf("root cause = %v, want the root_cause addendum's body", rc)
	}
	if res[1].RootCause != nil {
		t.Errorf("the note papercut has root cause %q, want none", *res[1].RootCause)
	}
}

// AC2.2: the simple configuration does not stem (D11).
func TestFullTextSimpleConfig(t *testing.T) {
	e := newEnv(t)
	id := e.create(t, described("tests", "how to run the tests"))

	assertSet(t, "running", e.fullText(t, "running", anyState))
	assertSet(t, "run", e.fullText(t, "run", anyState), id)
}

// AC2.3: a leading dash is not read as NOT.
func TestFullTextDashFlags(t *testing.T) {
	e := newEnv(t)
	ids := e.seed(t, []store.NewPapercut{
		described("first", "go test -race hangs forever"),
		described("second", "git commit --no-verify skips the hooks"),
		described("third", "a race in the scheduler"),
		described("fourth", "nothing related at all"),
	})
	raceFlag, noVerify, race := ids[0], ids[1], ids[2]

	assertSet(t, "go test -race hangs", e.fullText(t, "go test -race hangs", anyState), raceFlag)
	assertSet(t, "--no-verify", e.fullText(t, "--no-verify", anyState), noVerify)
	assertSet(t, "-race", e.fullText(t, "-race", anyState), raceFlag, race)
	assertSet(t, "--race", e.fullText(t, "--race", anyState), raceFlag, race)
}

// AC2.4: phrases and OR keep their meaning.
func TestFullTextPhraseAndOr(t *testing.T) {
	e := newEnv(t)
	ids := e.seed(t, []store.NewPapercut{
		described("first", "we use docker compose daily"),
		described("second", "we switched to podman"),
		described("third", "compose docker in the other order"),
	})

	assertSet(t, `"docker compose" OR podman`, e.fullText(t, `"docker compose" OR podman`, anyState), ids[0], ids[1])
}

// AC2.5: at most ListLimit ids, in descending rank order.
func TestFullTextCap(t *testing.T) {
	e := newEnv(t)
	var nps []store.NewPapercut
	for i := range 60 {
		// Ranks differ by how often the word appears; ten share each rank,
		// so the id tie-break is exercised too.
		nps = append(nps, described(fmt.Sprintf("report %d", i), strings.Repeat("widget ", 1+i%6)+"and more"))
	}
	e.seed(t, nps)

	got := e.fullText(t, "widget", anyState)
	rows, err := e.pool.Query(ctx, `
		SELECT papercut_id FROM papercut_search
		ORDER BY ts_rank_cd(search_tsv, websearch_to_tsquery('simple', 'widget')) DESC, papercut_id DESC`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := collectIDs(rows, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 60 {
		t.Fatalf("fixture: %d rows, want 60", len(all))
	}
	assertOrder(t, "widget", got, all[:ListLimit]...)
}

// AC2.6: a query without lexemes matches nothing and is not an error.
func TestFullTextEmptyTsquery(t *testing.T) {
	e := newEnv(t)
	e.create(t, report("widget"))
	for _, q := range []string{"!!!", `"!!!"`, "", "-", "--", "   "} {
		ids, err := e.lists.FullText(ctx, q, anyState)
		if err != nil || len(ids) != 0 {
			t.Errorf("FullText(%q) = %v, %v; want no ids and no error", q, ids, err)
		}
	}
}

// AC2.7: a selective filter still returns every match.
func TestFullTextSelectiveFilter(t *testing.T) {
	e := newEnv(t)
	var nps []store.NewPapercut
	var want []int
	for i := range 500 {
		// The matches rank lowest: the word is only in their description.
		np := described(fmt.Sprintf("widget report %d", i), "a description")
		np.Context = repo("c/d")
		if i%100 == 7 {
			np = described(fmt.Sprintf("report %d", i), "a widget description")
			np.Context = repo("a/b")
			want = append(want, i)
		}
		nps = append(nps, np)
	}
	ids := e.seed(t, nps)
	var wantIDs []int64
	for _, i := range want {
		wantIDs = append(wantIDs, ids[i])
	}

	got := e.fullText(t, "widget", Filter{State: StateAny, ContextFilter: repo("a/b")})
	assertSet(t, "widget in a/b", got, wantIDs...)
	if !slices.Equal(got, e.fullText(t, "widget", Filter{State: StateActive, ContextFilter: repo("a/b")})) {
		t.Error("state active changed the result over an all-active corpus")
	}
}
