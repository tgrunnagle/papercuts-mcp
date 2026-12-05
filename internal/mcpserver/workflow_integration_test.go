//go:build integration

package mcpserver_test

import (
	"testing"
)

// TestE2EFullWorkflow covers AC10.1: the docs/design/mvp.md § 11 workflow
// through MCP calls alone.
func TestE2EFullWorkflow(t *testing.T) {
	e := newReadEnv(t)
	args := map[string]any{"title": "pnpm install corrupts the store on network drop", "description": "the store is left half written"}

	id := reportCreated(t, e.cs, args["title"].(string))

	dup := doReport(t, e.cs, args)
	if dup.Status != "possible_duplicates" || len(dup.Candidates) == 0 || dup.Candidates[0].ID != id ||
		dup.Candidates[0].MatchKind != "duplicate" {
		t.Fatalf("repeat report: %+v, want a duplicate candidate %d", dup, id)
	}

	if occ := doOccurrence(t, e.cs, map[string]any{"id": id, "body": "hit it again"}); occ.Papercut.OccurrenceCount != 2 {
		t.Fatalf("occurrence_count %d, want 2", occ.Papercut.OccurrenceCount)
	}

	w := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "workaround", "body": "pnpm store prune, then retry"})
	if deref(w.Papercut.CurrentWorkaround) != "pnpm store prune, then retry" {
		t.Fatalf("current_workaround %q, want the new workaround", deref(w.Papercut.CurrentWorkaround))
	}

	if res := doUpdate(t, e.cs, resolveArgs(id)); res.Metadata.Active {
		t.Fatalf("metadata %+v, want resolved", res.Metadata)
	}

	reg := doReport(t, e.cs, args)
	if reg.Status != "possible_duplicates" || len(reg.Candidates) == 0 || reg.Candidates[0].ID != id ||
		reg.Candidates[0].MatchKind != "regression" {
		t.Fatalf("report after the fix: %+v, want a regression candidate %d", reg, id)
	}

	reopened := doOccurrence(t, e.cs, map[string]any{"id": id, "reopen": true, "body": "back after the fix"})
	if !reopened.Papercut.Active {
		t.Fatalf("summary %+v, want active", reopened.Papercut)
	}

	p := getOne(t, e.cs, id)
	if p.OccurrenceCount != 3 || !p.Metadata.Active {
		t.Errorf("occurrence_count %d, active %v; want 3, true", p.OccurrenceCount, p.Metadata.Active)
	}
	scs := stateChanges(p)
	if len(scs) != 2 {
		t.Fatalf("%d state_change addendums, want 2", len(scs))
	}
	if to := asMap(scs[0].Context["to"]); to["active"] != false {
		t.Errorf("first state_change to = %v, want the close", to)
	}
	if to := asMap(scs[1].Context["to"]); to["active"] != true {
		t.Errorf("second state_change to = %v, want the reopen", to)
	}
	if occ := newestAddendum(t, p, "occurrence"); occ.ID <= scs[1].ID {
		t.Errorf("reopen occurrence %d is not after its state_change %d", occ.ID, scs[1].ID)
	}
}
