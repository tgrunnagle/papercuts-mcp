//go:build e2e_vector

package vector

import (
	"slices"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The semantic workaround-mode papercuts: a target, two papercuts on other
// subjects in the same repo, and a task that paraphrases the target and
// shares no word with its title, description, or workaround, so the
// full-text list cannot find it.
var (
	semanticTarget = map[string]any{
		"title":       "Jest snapshot tests fail after upgrading Node",
		"description": "Snapshots recorded under Node 18 differ under Node 20 because the default locale formatting of dates changed.",
		"workaround":  "Set TZ=UTC and LANG=en_US.UTF-8 in the test script so dates render identically.",
	}
	semanticOthers = []map[string]any{
		{
			"title":       "Postgres container port collides with a local install",
			"description": "docker compose up fails with address already in use when a Postgres service on the host holds port 5432.",
			"workaround":  "Stop the host's Postgres service, or publish the container on another port.",
		},
		{
			"title":       "Dark editor theme makes diff colors unreadable",
			"description": "Red and green diff lines look the same in the dark theme, so removed and added code are hard to tell apart.",
			"workaround":  "Switch to the high contrast theme while reviewing diffs.",
		},
	}
	semanticTask = "javascript unit checks break following a runtime version bump"
)

// TestWorkaroundModeSemantic is the workaround-mode scenario with the real
// embedder: the papercuts-check prompt's rendered task query, sharing no word
// with the target, finds it first among this run's repo's papercuts.
func TestWorkaroundModeSemantic(t *testing.T) {
	c := connect(t)
	repo := harness.RepoName(t)
	for _, field := range []string{"title", "description", "workaround"} {
		text := harness.Words(semanticTarget[field].(string))
		for _, w := range harness.Words(semanticTask) {
			if slices.Contains(text, w) {
				t.Fatalf("the task shares %q with the target's %s; it must share no word", w, field)
			}
		}
	}

	calls := c.RenderedCalls(skills.Check, map[string]string{"repo_name": repo, "task": semanticTask})
	if len(calls) != 3 {
		t.Fatalf("papercuts-check rendered %d calls, want 3: %v", len(calls), calls)
	}
	reportCtx := harness.Object(t, calls[2], "context")
	target := c.Seed(harness.With(semanticTarget, "context", reportCtx))
	for _, o := range semanticOthers {
		c.Seed(harness.With(o, "context", reportCtx))
	}

	results := harness.InRepo(harness.Results(t, search(t, c, "the rendered task query", calls[1])), repo)
	if len(results) == 0 {
		t.Fatalf("the rendered task query returned none of this run's repo's papercuts, want papercut %v first. %s", target["id"], unembeddedSeed)
	}
	if results[0]["id"] != target["id"] {
		t.Errorf("the rendered task query: first of this run's repo's papercuts is %v (%v), want %v (%v). %s",
			results[0]["id"], results[0]["title"], target["id"], target["title"], unembeddedSeed)
	}
}
