//go:build e2e

package e2e

import (
	"fmt"
	"slices"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The friction every concurrent agent reports, word for word.
var concurrentFriction = map[string]any{
	"title":       "Shared Go build cache lock stalls parallel agent test runs",
	"description": "Several agents running go test in sibling worktrees wait on the build cache's file lock, and each run takes minutes longer than alone.",
}

// The number of agents reporting the friction at once, and of occurrences
// recorded on it at once afterwards.
const (
	concurrentReports     = 5
	concurrentOccurrences = 20
)

// TestConcurrentAgents is the concurrent-agents scenario (docs/design/mvp.md
// § 7.4, "Concurrency"): several agents hit the same friction at the same
// moment, each in its own session. Their reports, released together, create
// one papercut, and every other report names it as a duplicate. The
// occurrences they then record on it at once lose no count.
func TestConcurrentAgents(t *testing.T) {
	c := tier.Connect(t)
	repo := harness.RepoName(t)
	reportCtx := map[string]any{"repo_name": repo}

	// One report is expected to be created, so the friction must stay clear
	// of every papercut already in either pool.
	checkClear(t, concurrentFriction["title"].(string), pools(t, c)...)

	// AC1.1: five reports at once, without confirm_new.
	reports := make([]harness.Call, concurrentReports)
	for i := range reports {
		reports[i] = harness.Call{Tool: mcpserver.ReportToolName, Args: harness.With(concurrentFriction, "context", reportCtx)}
	}
	outcomes := tier.Concurrently(t, reports)
	var created []map[string]any
	for _, o := range outcomes {
		if out := o.Output(); out["status"] == "created" {
			p := harness.Object(t, out, "papercut")
			c.Track(p["id"])
			created = append(created, p)
		}
	}
	if msg := harness.ConcurrentFailureMessage(outcomes); msg != "" {
		t.Fatal(msg)
	}
	if len(created) != 1 {
		t.Fatalf("%d of %d concurrent reports were created, want exactly 1: %v", len(created), concurrentReports, statuses(outcomes))
	}
	id := created[0]["id"]
	for _, o := range outcomes {
		if out := o.Output(); out["status"] != "created" {
			wantCandidate(t, fmt.Sprintf("report %d", o.Index), out, id, "duplicate")
		}
	}

	// AC1.2: the repo holds that one papercut.
	browse := map[string]any{"context_filter": reportCtx}
	if ids := harness.IDs(harness.Results(t, c.Call(mcpserver.SearchToolName, browse))); !slices.Equal(ids, []any{id}) {
		t.Errorf("repo browse after the reports = %v, want only papercut %v", ids, id)
	}

	// AC1.3: twenty occurrences at once, then every one is counted.
	occurrences := make([]harness.Call, concurrentOccurrences)
	for i := range occurrences {
		occurrences[i] = harness.Call{Tool: mcpserver.RecordOccurrenceToolName, Args: map[string]any{
			"id": id, "body": fmt.Sprintf("Agent %d hit the build cache lock again.", i), "context": reportCtx,
		}}
	}
	if msg := harness.ConcurrentFailureMessage(tier.Concurrently(t, occurrences)); msg != "" {
		t.Fatal(msg)
	}
	p := c.Get(id, map[string]any{"addendum_kinds": []string{"occurrence"}, "addendum_limit": 50})
	if n := p["occurrence_count"]; n != harness.Num(concurrentOccurrences+1) {
		t.Errorf("papercuts_get: occurrence_count = %v, want %d: the report and %d occurrences", n, concurrentOccurrences+1, concurrentOccurrences)
	}
	if got := addendumsOf(t, p, "occurrence"); len(got) != concurrentOccurrences {
		t.Errorf("papercuts_get: %d occurrence addendums, want %d", len(got), concurrentOccurrences)
	}
}

// wantCandidate fails the test unless a report's output is
// possible_duplicates naming papercut id with match_kind kind.
func wantCandidate(t *testing.T, what string, out map[string]any, id any, kind string) {
	t.Helper()
	if out["status"] != "possible_duplicates" {
		t.Fatalf("%s: status %v, want possible_duplicates: %v", what, out["status"], out)
	}
	cands, _ := out["candidates"].([]any)
	if !slices.ContainsFunc(cands, func(raw any) bool {
		cand, _ := raw.(map[string]any)
		return cand["id"] == id && cand["match_kind"] == kind
	}) {
		t.Errorf("%s: candidates = %v, want papercut %v as a %s", what, cands, id, kind)
	}
}

// statuses returns each outcome's status, for a failure message.
func statuses(outcomes []harness.CallOutcome) []any {
	out := make([]any, len(outcomes))
	for i, o := range outcomes {
		out[i] = o.Output()["status"]
	}
	return out
}
