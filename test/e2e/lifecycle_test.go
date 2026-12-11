//go:build e2e

package e2e

import (
	"slices"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The cross-repo papercut, as agent A reports it in repo A and agent B in
// repo B. The titles differ in one word, a trigram similarity far over
// DEDUP_TRIGRAM_THRESHOLD's 0.6.
var (
	lifecycleOriginal = map[string]any{
		"title":       "Compose port lookup prints nothing for a freshly deployed instance",
		"description": "Right after task deploy, docker compose port papercuts 8080 prints an empty line until the container reports healthy.",
	}
	lifecycleRepoB = map[string]any{
		"title":       "Compose port lookup prints nothing for a newly deployed instance",
		"description": "In the second repository the compose port command printed no address for the server for several seconds after deploy.",
	}
	lifecycleTask        = "deploy the server and connect to it"
	lifecycleOccurrence  = "Hit again while deploying from the second repository."
	lifecycleWorkaroundB = "Wait for /readyz before running docker compose port."
	lifecycleWorkaroundA = "Read the URL task deploy prints instead of running docker compose port."
	// lifecycleRootCause's words other than "the" are in no other text of
	// the papercut, so lifecycleRootCauseQuery finds it only through its root
	// cause.
	lifecycleRootCause      = "Docker publishes the mapping only after the healthcheck succeeds."
	lifecycleRootCauseQuery = "publishes mapping healthcheck succeeds"
)

// TestCrossRepoLifecycle follows one papercut across repos and through its
// lifecycle (docs/design/mvp.md § 4.3, § 4.5, § 7.4). Agent A reports it in
// repo A. Agent B, following papercuts-filing in repo B, is blocked as a
// duplicate across repos, and records an occurrence and a workaround with
// repo B's context instead. Agent C, starting a task in repo B, finds it
// through papercuts-check's repo browse. Agent A records its root cause,
// which a query for the root cause's words finds and shows in the summary.
// Closed as wont_fix it leaves the
// duplicate check's pools, so a report of it is created, and that report is
// resolved as its duplicate; reactivated, it blocks a report again.
func TestCrossRepoLifecycle(t *testing.T) {
	agentA, agentB, agentC := tier.Connect(t), tier.Connect(t), tier.Connect(t)
	repoA, repoB := harness.RepoNameFor(t.Name()+"-a"), harness.RepoNameFor(t.Name()+"-b")
	ctxA := map[string]any{"repo_name": repoA}

	filing := agentB.RenderedCalls(skills.Filing, map[string]string{"repo_name": repoB})
	if len(filing) != 2 {
		t.Fatalf("papercuts-filing rendered %d calls, want 2: the search and the context: %v", len(filing), filing)
	}
	ctxB := harness.Object(t, filing[1], "context")
	check := agentC.RenderedCalls(skills.Check, map[string]string{"repo_name": repoB, "task": lifecycleTask})
	if len(check) != 3 {
		t.Fatalf("papercuts-check rendered %d calls, want 3: the repo browse, the task query, and the context: %v", len(check), check)
	}
	browseB, browseA := check[0], map[string]any{"context_filter": ctxA}

	original := agentA.Seed(harness.With(lifecycleOriginal, "context", ctxA))
	id := original["id"]
	title := lifecycleOriginal["title"].(string)

	// AC2.1: agent B's report is blocked by repo A's papercut.
	out := agentB.Report(harness.With(lifecycleRepoB, "context", ctxB))
	wantCandidate(t, "agent B's report", out, id, "duplicate")

	// AC2.2: agent B's occurrence and workaround put the papercut in repo B's
	// browse, which agent C runs, and it stays in repo A's.
	agentB.Call(mcpserver.RecordOccurrenceToolName, map[string]any{"id": id, "body": lifecycleOccurrence, "context": ctxB})
	agentB.Call(mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "workaround", "body": lifecycleWorkaroundB, "context": ctxB})
	wantBrowse(t, agentC, "the rendered repo B browse", browseB, id, lifecycleWorkaroundB)
	wantBrowse(t, agentA, "the repo A browse", browseA, id, lifecycleWorkaroundB)

	// AC2.3: agent A's newer workaround is the current one in both.
	agentA.Call(mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "workaround", "body": lifecycleWorkaroundA, "context": ctxA})
	wantBrowse(t, agentC, "the rendered repo B browse after the second workaround", browseB, id, lifecycleWorkaroundA)
	wantBrowse(t, agentA, "the repo A browse after the second workaround", browseA, id, lifecycleWorkaroundA)

	// #73 AC1.11: agent A records the root cause, and agent C's query for its
	// words returns the papercut with the root cause in the summary.
	added := agentA.Call(mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "root_cause", "body": lifecycleRootCause, "context": ctxA})
	if got := harness.Object(t, added, "papercut")["root_cause"]; got != lifecycleRootCause {
		t.Errorf("add_addendum root_cause: the summary's root_cause = %v, want %q", got, lifecycleRootCause)
	}
	rcQuery := map[string]any{"query": lifecycleRootCauseQuery, "context_filter": map[string]any{"repo_name": repoA}}
	results := harness.Results(t, agentC.Call(mcpserver.SearchToolName, rcQuery))
	if ids := harness.IDs(results); !slices.Equal(ids, []any{id}) {
		t.Fatalf("query %q = %v, want only papercut %v", lifecycleRootCauseQuery, ids, id)
	}
	if got := results[0]["root_cause"]; got != lifecycleRootCause {
		t.Errorf("query %q: root_cause = %v, want %q", lifecycleRootCauseQuery, got, lifecycleRootCause)
	}
	if match, _ := results[0]["match"].([]any); !slices.Contains(match, any("fulltext")) {
		t.Errorf("query %q: match = %v, want fulltext", lifecycleRootCauseQuery, results[0]["match"])
	}

	// AC2.4: closed as wont_fix, it is in neither pool, so a report with its
	// exact title is created. Any other papercut in the pools, left by a run
	// whose cleanup failed, must stay clear of that title.
	agentA.Call(mcpserver.UpdateToolName, map[string]any{"id": id, "active": false, "resolution": "wont_fix",
		"resolution_note": "Accepted: task deploy prints the URL once the server is ready."})
	checkClear(t, title, pools(t, agentB)...)
	out = agentB.Report(map[string]any{"title": title, "description": lifecycleRepoB["description"], "context": ctxB})
	if out["status"] != "created" {
		t.Fatalf("report after wont_fix: status %v, want created: %v", out["status"], out)
	}
	dup := harness.Object(t, out, "papercut")["id"]

	// AC2.5: a duplicate of an inactive papercut has it as its root.
	agentB.Call(mcpserver.UpdateToolName, map[string]any{"id": dup, "active": false, "resolution": "duplicate",
		"duplicate_of": id, "resolution_note": "Same as the wont_fix papercut from repo A."})
	if root := harness.Object(t, agentB.Get(dup, nil), "metadata")["duplicate_root"]; root != id {
		t.Errorf("papercuts_get of the duplicate: duplicate_root = %v, want %v", root, id)
	}

	// AC2.6: reactivated, it is back in the active pool, so a report with its
	// exact title is blocked and creates nothing.
	agentA.Call(mcpserver.UpdateToolName, map[string]any{"id": id, "active": true})
	everyB := map[string]any{"state": "any", "context_filter": ctxB}
	before := harness.IDs(harness.Results(t, agentB.Call(mcpserver.SearchToolName, everyB)))
	out = agentB.Report(map[string]any{"title": title, "description": lifecycleRepoB["description"], "context": ctxB})
	wantCandidate(t, "report after the reactivation", out, id, "duplicate")
	if after := harness.IDs(harness.Results(t, agentB.Call(mcpserver.SearchToolName, everyB))); !slices.Equal(after, before) {
		t.Errorf("repo B browse of every state: %v after the report, %v before; want no new papercut", after, before)
	}
	changes := addendumsOf(t, agentA.Get(id, map[string]any{"addendum_kinds": []string{"state_change"}}), "state_change")
	if len(changes) != 2 {
		t.Fatalf("papercuts_get: %d state_change addendums, want 2: the wont_fix close and the reactivation", len(changes))
	}
	if to := harness.Object(t, harness.Object(t, changes[0], "context"), "to"); to["active"] != true || to["resolution"] != nil {
		t.Errorf("the reactivation's state_change: to = %v, want active with no resolution", to)
	}
	if to := harness.Object(t, harness.Object(t, changes[1], "context"), "to"); to["active"] != false || to["resolution"] != "wont_fix" {
		t.Errorf("the close's state_change: to = %v, want inactive, wont_fix", to)
	}
}

// wantBrowse fails the test unless browse, run by c, returns only papercut
// id, with workaround as its current_workaround.
func wantBrowse(t *testing.T, c *harness.Client, what string, browse map[string]any, id any, workaround string) {
	t.Helper()
	results := harness.Results(t, c.Call(mcpserver.SearchToolName, browse))
	if ids := harness.IDs(results); !slices.Equal(ids, []any{id}) {
		t.Errorf("%s = %v, want only papercut %v", what, ids, id)
		return
	}
	if got := results[0]["current_workaround"]; got != workaround {
		t.Errorf("%s: current_workaround = %v, want %q", what, got, workaround)
	}
}
