//go:build e2e

package e2e

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The root-cause filing scenario's papercuts. The original is titled after
// the one test that first failed; its root cause is the server bug behind
// it. The later report names another test failing on the same bug. Its
// title shares no non-stop word with the original's title and at most one
// with its description, so without the root cause the full-text signal does
// not count; it shares three with the root cause. Its title's trigram
// similarity to the original's is 0.36: over the trigram floor of 0.3, so the
// trigram signal counts, and under DEDUP_TRIGRAM_THRESHOLD's 0.6, so it is no
// outright match. One signal alone creates the report; the root cause adds
// the second.
var (
	rootCauseOriginal = map[string]any{
		"title":       "test_multiple_episodes_with_reset fails",
		"description": "The loop waits for a done flag that never arrives after the third reset.",
	}
	rootCauseBody   = "The server's state endpoint returns NaN rewards, so every test polling it fails."
	rootCauseReport = map[string]any{
		"title":       "tests multiply episode resets: state endpoint NaN",
		"description": "A different suite hangs because every read comes back as NaN.",
	}
)

// TestFilingFlowRootCause covers #73 AC2.1, with embeddings off: a report of
// another symptom of a papercut's root cause is created while the papercut
// has no root cause, and blocked as its duplicate once it has one.
func TestFilingFlowRootCause(t *testing.T) {
	c := tier.Connect(t)
	repoCtx := map[string]any{"repo_name": harness.RepoName(t)}
	original, report := rootCauseOriginal["title"].(string), rootCauseReport["title"].(string)

	// The fixture decides through the full-text signal, as the comment on
	// the variables says.
	if shared := harness.SharedTitleWords(report, original+"\n"+rootCauseOriginal["description"].(string)); len(shared) > 1 {
		t.Fatalf("fixture: the report's title shares %v with the original's text, want at most one word", shared)
	}
	if shared := harness.SharedTitleWords(report, rootCauseBody); len(shared) < 2 {
		t.Fatalf("fixture: the report's title shares %v with the root cause, want at least two words", shared)
	}
	if sim := harness.TitleSimilarity(report, original); sim < harness.TrigramFloor || sim >= 0.6 {
		t.Fatalf("fixture: title trigram similarity %.3f, want from %.1f to under 0.6", sim, harness.TrigramFloor)
	}
	// No other papercut in either pool may come near the report, so the
	// original ranks first on both signals.
	checkClear(t, report, pools(t, c)...)

	id := c.Seed(harness.With(rootCauseOriginal, "context", repoCtx))["id"]

	// Without the root cause, the report is created. It is closed as invalid
	// at once, which takes it out of both pools.
	out := c.Report(harness.With(rootCauseReport, "context", repoCtx))
	if out["status"] != "created" {
		t.Fatalf("report before the root cause: status %v, want created: %v", out["status"], out)
	}
	c.Call(mcpserver.UpdateToolName, map[string]any{"id": harness.Object(t, out, "papercut")["id"], "active": false,
		"resolution": "invalid", "resolution_note": "e2e: created to show the report is not blocked without the root cause"})

	// With the root cause, the same report is blocked as a duplicate, and
	// the candidate shows the root cause.
	c.Call(mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "root_cause", "body": rootCauseBody, "context": repoCtx})
	out = c.Report(harness.With(rootCauseReport, "context", repoCtx))
	wantCandidate(t, "report after the root cause", out, id, "duplicate")
	for _, raw := range out["candidates"].([]any) {
		if cand, _ := raw.(map[string]any); cand["id"] == id && cand["root_cause"] != rootCauseBody {
			t.Errorf("candidate %v: root_cause = %v, want %q", id, cand["root_cause"], rootCauseBody)
		}
	}
}
