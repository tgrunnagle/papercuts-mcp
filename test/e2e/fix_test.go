//go:build e2e

package e2e

import (
	"slices"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The fix-mode papercuts, with their severities and how many times each is
// hit again after its report.
var fixSeeds = []struct {
	title, severity string
	repeats         int
}{
	{"Flaky retry test fails under the race detector", "high", 0},
	{"Release notes script drops merged pull requests", "medium", 1},
	{"Lint warns about an unused parameter in generated code", "low", 2},
	{"Coverage report omits the cmd packages", "medium", 0},
}

// TestFixMode is the fix-mode scenario (docs/design/mvp.md § 11): an agent
// follows papercuts-fix. It runs the prompt's three rendered browses, links
// an issue and a pull request to the papercut it works on, sees the fix in
// flight in papercuts-check's repo browse, resolves it as fixed, and
// resolves another as its duplicate.
func TestFixMode(t *testing.T) {
	c := tier.Connect(t)
	repo := harness.RepoName(t)
	reportCtx := map[string]any{"repo_name": repo}

	var p []map[string]any
	for _, s := range fixSeeds {
		p = append(p, c.Seed(map[string]any{
			"title":       s.title,
			"description": "Seeded by the fix-mode e2e scenario: " + s.title + ".",
			"severity":    s.severity,
			"context":     reportCtx,
		}))
		for range s.repeats {
			c.Call(mcpserver.RecordOccurrenceToolName, map[string]any{"id": p[len(p)-1]["id"], "context": reportCtx})
		}
	}
	high, medium2, low3, medium1 := p[0]["id"], p[1]["id"], p[2]["id"], p[3]["id"]

	calls := c.RenderedCalls(skills.Fix, map[string]string{"repo_name": repo})
	if len(calls) != 3 {
		t.Fatalf("papercuts-fix rendered %d calls, want 3: by occurrences, by severity, and recently fixed: %v", len(calls), calls)
	}
	byOccurrences, bySeverity, recentlyFixed := calls[0], calls[1], calls[2]

	// AC3.1: occurrences 3, 2, then the two hit once, newest id first; and
	// severity high, then the two mediums by occurrence_count, then low.
	if ids, want := harness.IDs(harness.Results(t, c.Call(mcpserver.SearchToolName, byOccurrences))), []any{low3, medium2, medium1, high}; !slices.Equal(ids, want) {
		t.Errorf("occurrences browse ids = %v, want %v", ids, want)
	}
	if ids, want := harness.IDs(harness.Results(t, c.Call(mcpserver.SearchToolName, bySeverity))), []any{high, medium2, medium1, low3}; !slices.Equal(ids, want) {
		t.Errorf("severity browse ids = %v, want %v", ids, want)
	}
	if ids := harness.IDs(harness.Results(t, c.Call(mcpserver.SearchToolName, recentlyFixed))); len(ids) != 0 {
		t.Errorf("recently-fixed browse before any fix = %v, want none", ids)
	}

	// AC3.2: two context patches merge into the metadata context.
	const issueURL, prURL = "https://github.com/example/repo/issues/7", "https://github.com/example/repo/pull/8"
	c.Call(mcpserver.UpdateToolName, map[string]any{"id": high, "context_patch": map[string]any{"github": map[string]any{"issue_url": issueURL}}})
	c.Call(mcpserver.UpdateToolName, map[string]any{"id": high, "context_patch": map[string]any{"github": map[string]any{"pr_url": prURL}}})
	md := harness.Object(t, c.Get(high, nil), "metadata")
	gh := harness.Object(t, harness.Object(t, md, "context"), "github")
	if gh["issue_url"] != issueURL || gh["pr_url"] != prURL {
		t.Errorf("papercuts_get: metadata context github = %v, want issue_url %s and pr_url %s", gh, issueURL, prURL)
	}

	// #71 AC1.6: with the pull request linked and the papercut still active,
	// papercuts-check's rendered repo browse shows the fix in flight.
	check := c.RenderedCalls(skills.Check, map[string]string{"repo_name": repo})
	if len(check) == 0 {
		t.Fatalf("papercuts-check rendered no calls; want the repo browse first")
	}
	repoBrowse := harness.Results(t, c.Call(mcpserver.SearchToolName, check[0]))
	if r := resultByID(t, "papercuts-check repo browse", repoBrowse, high); r["fix_pr_url"] != prURL {
		t.Errorf("papercuts-check repo browse: fix_pr_url = %v, want %s", r["fix_pr_url"], prURL)
	}
	for _, r := range repoBrowse {
		if r["id"] != high {
			if v, has := r["fix_pr_url"]; has {
				t.Errorf("papercuts-check repo browse: %v has fix_pr_url %v, want none", r["id"], v)
			}
		}
	}

	// AC3.3: resolved as fixed, it leaves the default browse for the
	// recently-fixed one, with a state_change addendum.
	const note = "Fixed by serializing the retry test's shared state."
	c.Call(mcpserver.UpdateToolName, map[string]any{"id": high, "active": false, "resolution": "fixed", "resolution_note": note})
	if ids := harness.IDs(harness.Results(t, c.Call(mcpserver.SearchToolName, map[string]any{"context_filter": reportCtx}))); slices.Contains(ids, high) || len(ids) != 3 {
		t.Errorf("default browse after the fix = %v, want the other three papercuts, without %v", ids, high)
	}
	fixed := harness.Results(t, c.Call(mcpserver.SearchToolName, recentlyFixed))
	if ids := harness.IDs(fixed); !slices.Equal(ids, []any{high}) {
		t.Errorf("recently-fixed browse = %v, want only %v", ids, high)
	} else if fixed[0]["resolution"] != "fixed" {
		t.Errorf("recently-fixed browse: resolution = %v, want fixed", fixed[0]["resolution"])
	}
	// #71 AC1.6: resolved, it no longer shows a fix in flight.
	anyState := harness.Results(t, c.Call(mcpserver.SearchToolName, map[string]any{"context_filter": reportCtx, "state": "any"}))
	if v, has := resultByID(t, "state any browse after the fix", anyState, high)["fix_pr_url"]; has {
		t.Errorf("state any browse after the fix: fix_pr_url = %v, want none", v)
	}
	got := c.Get(high, nil)
	if md := harness.Object(t, got, "metadata"); md["active"] != false || md["resolution"] != "fixed" || md["resolution_note"] != note {
		t.Errorf("papercuts_get after the fix: metadata = %v, want inactive, fixed, with the note", md)
	}
	changes := addendumsOf(t, got, "state_change")
	if len(changes) != 1 {
		t.Fatalf("papercuts_get after the fix: %d state_change addendums, want 1: %v", len(changes), got["addendums"])
	}
	if to := harness.Object(t, harness.Object(t, changes[0], "context"), "to"); to["active"] != false || to["resolution"] != "fixed" {
		t.Errorf("the fix's state_change: to = %v, want active false and resolution fixed", to)
	}

	// AC3.4: a duplicate of the fixed papercut has it as its duplicate root.
	c.Call(mcpserver.UpdateToolName, map[string]any{"id": medium1, "active": false, "resolution": "duplicate",
		"duplicate_of": high, "resolution_note": "Same flaky test."})
	if root := harness.Object(t, c.Get(medium1, nil), "metadata")["duplicate_root"]; root != high {
		t.Errorf("papercuts_get of the duplicate: duplicate_root = %v, want %v", root, high)
	}
}

// resultByID returns the search result with the given id, failing the test
// when there is none.
func resultByID(t *testing.T, what string, results []map[string]any, id any) map[string]any {
	t.Helper()
	for _, r := range results {
		if r["id"] == id {
			return r
		}
	}
	t.Fatalf("%s: no result %v in %v", what, id, harness.IDs(results))
	return nil
}

// addendumsOf returns a papercuts_get papercut's addendums of the given
// kind, or all of them when kind is empty, newest first.
func addendumsOf(t *testing.T, p map[string]any, kind string) []map[string]any {
	t.Helper()
	raw, _ := p["addendums"].([]any)
	var out []map[string]any
	for _, a := range raw {
		m, ok := a.(map[string]any)
		if !ok {
			t.Fatalf("addendum = %v, want an object", a)
		}
		if kind == "" || m["kind"] == kind {
			out = append(out, m)
		}
	}
	return out
}
