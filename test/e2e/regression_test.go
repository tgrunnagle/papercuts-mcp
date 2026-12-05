//go:build e2e

package e2e

import (
	"slices"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// TestRegression is the regression scenario (docs/design/mvp.md § 11, § 7.4):
// a report of a papercut fixed within DEDUP_REGRESSION_WINDOW_DAYS is blocked
// as a likely regression, and the agent reopens the papercut with
// papercuts_record_occurrence and reopen: true.
func TestRegression(t *testing.T) {
	c := tier.Connect(t)
	reportCtx := map[string]any{"repo_name": harness.RepoName(t)}
	const (
		title = "Database migrations deadlock when two servers start together"
		note  = "Fixed by taking an advisory lock around the migration runner."
	)
	fixed := c.Seed(map[string]any{
		"title":       title,
		"description": "Two server replicas started at once both run the migrations and one waits on the other's lock forever.",
		"context":     reportCtx,
	})
	id := fixed["id"]
	c.Call(mcpserver.UpdateToolName, map[string]any{"id": id, "active": false, "resolution": "fixed", "resolution_note": note})

	// AC4.1: the same title, a trigram similarity of 1, blocks the report as
	// a regression of the fixed papercut.
	out := c.Report(map[string]any{
		"title":       title,
		"description": "After a rolling deploy the new replica hangs at startup in the migration step.",
		"context":     reportCtx,
	})
	if out["status"] != "possible_duplicates" {
		t.Fatalf("report: status %v, want possible_duplicates: %v", out["status"], out)
	}
	cands, _ := out["candidates"].([]any)
	if !slices.ContainsFunc(cands, func(raw any) bool {
		cand, _ := raw.(map[string]any)
		return cand["id"] == id && cand["match_kind"] == "regression"
	}) {
		t.Errorf("report: candidates = %v, want papercut %v as a regression", cands, id)
	}

	// AC4.2: an occurrence on the fixed papercut needs reopen: true.
	occurrence := map[string]any{"id": id, "body": "Seen again after a rolling deploy.", "context": reportCtx}
	if msg := c.CallError(mcpserver.RecordOccurrenceToolName, occurrence); !strings.Contains(msg, "reopen: true") {
		t.Errorf("record_occurrence without reopen: %q, want a message naming reopen: true", msg)
	}

	// AC4.3: reopen reactivates it, records the occurrence, and keeps the fix
	// in a state_change addendum.
	p := harness.Object(t, c.Call(mcpserver.RecordOccurrenceToolName, harness.With(occurrence, "reopen", true)), "papercut")
	if p["active"] != true || p["resolution"] != nil || p["occurrence_count"] != harness.Num(2) {
		t.Errorf("record_occurrence with reopen: active %v, resolution %v, occurrence_count %v; want true, none, 2",
			p["active"], p["resolution"], p["occurrence_count"])
	}
	changes := addendumsOf(t, c.Get(id, map[string]any{"addendum_kinds": []string{"state_change"}}), "state_change")
	if len(changes) != 2 {
		t.Fatalf("papercuts_get: %d state_change addendums, want 2: the fix and the reopen", len(changes))
	}
	from := harness.Object(t, harness.Object(t, changes[0], "context"), "from")
	if from["active"] != false || from["resolution"] != "fixed" || from["resolution_note"] != note {
		t.Errorf("the reopen's state_change: from = %v, want the fix: inactive, fixed, with its note", from)
	}
	if to := harness.Object(t, harness.Object(t, changes[0], "context"), "to"); to["active"] != true || to["resolution"] != nil {
		t.Errorf("the reopen's state_change: to = %v, want active with no resolution", to)
	}
}
