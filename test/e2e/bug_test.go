//go:build e2e

package e2e

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// TestBugTracking is the bug-tracking scenario (docs/design/mvp.md § 11): an
// agent reports a bug it found in passing beside a friction papercut of the
// same repository, and each type is browsed, and searched, alone. A papercut
// filed under the wrong type then moves with papercuts_update.
func TestBugTracking(t *testing.T) {
	c := tier.Connect(t)
	repo := harness.RepoName(t)
	seed := func(args map[string]any) map[string]any {
		return c.Seed(harness.With(args, "context", map[string]any{"repo_name": repo}))
	}
	bug := seed(map[string]any{
		"title":       "Ledger export drops the final row",
		"description": "The ledger exporter omits the final row when the input has no trailing newline.",
		"type":        "bug",
	})
	friction := seed(map[string]any{
		"title":       "Ledger fixtures need a seeded cache",
		"description": "The ledger tests fail on a fresh checkout until the cache is seeded by hand.",
	})
	if bug["type"] != "bug" || friction["type"] != "friction" {
		t.Errorf("created summaries: types %v and %v, want bug and friction", bug["type"], friction["type"])
	}

	// check runs args as a browse of the repo, and as a query scoped to it,
	// with typ as the type filter, and wants exactly the papercuts in want.
	check := func(what string, typ any, want ...map[string]any) {
		t.Helper()
		for mode, args := range map[string]map[string]any{"browse": {}, "query": {"query": "ledger"}} {
			args = harness.With(args, "context_filter", map[string]any{"repo_name": repo})
			if typ != nil {
				args = harness.With(args, "type", typ)
			}
			got := map[any]any{}
			for _, r := range harness.Results(t, c.Call(mcpserver.SearchToolName, args)) {
				got[r["id"]] = r["type"]
			}
			if len(got) != len(want) {
				t.Errorf("%s, %s: papercuts %v, want %d", what, mode, got, len(want))
			}
			for _, w := range want {
				if got[w["id"]] != w["type"] {
					t.Errorf("%s, %s: papercut %v has type %v, want %v", what, mode, w["id"], got[w["id"]], w["type"])
				}
			}
		}
	}
	check("no type", nil, bug, friction)
	check("type bug", "bug", bug)
	check("type friction", "friction", friction)

	out := c.Call(mcpserver.UpdateToolName, map[string]any{"id": friction["id"], "type": "bug"})
	if typ := harness.Object(t, out, "metadata")["type"]; typ != "bug" {
		t.Errorf("papercuts_update: metadata.type = %v, want bug", typ)
	}
	corrected := harness.Object(t, out, "papercut")
	check("type bug after the correction", "bug", bug, corrected)
	check("type friction after the correction", "friction")
}
