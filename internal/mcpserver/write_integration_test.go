//go:build integration

package mcpserver_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// TestE2EReportCreated covers AC2.1.
func TestE2EReportCreated(t *testing.T) {
	e := newReadEnv(t)
	res := call(t, e.cs, mcpserver.ReportToolName, map[string]any{
		"title": "go test caches results across tag changes", "description": "a tagged run reused a cached result",
	})
	if res.IsError {
		t.Fatalf("isError %q", resultText(res))
	}
	if _, has := res.StructuredContent.(map[string]any)["candidates"]; has {
		t.Errorf("structuredContent %v has candidates; want none", res.StructuredContent)
	}
	var out reportWriteOut
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	p := out.Papercut
	if out.Status != "created" || p == nil {
		t.Fatalf("status %q, papercut %v; want created with a papercut", out.Status, p)
	}
	if p.ID <= 0 || p.Type != "friction" || p.Severity != "medium" || !p.Active || p.OccurrenceCount != 1 {
		t.Errorf("papercut = %+v, want a new id, type friction, severity medium, active, occurrence_count 1", *p)
	}
	if out.Redacted != nil {
		t.Errorf("redacted = %v, want none", out.Redacted)
	}
}

// TestE2EReportType covers #88 AC1.1 and AC1.2: a report's type is in its
// created summary and in papercuts_get's metadata, and defaults to friction.
func TestE2EReportType(t *testing.T) {
	e := newReadEnv(t)
	for _, c := range []struct {
		title string
		typ   any
		want  string
	}{
		{"csv export drops the last row", "bug", "bug"},
		{"integration tests need docker running", "friction", "friction"},
		{"make lint wants an undocumented flag", nil, "friction"},
	} {
		args := map[string]any{"title": c.title, "description": "description of " + c.title}
		if c.typ != nil {
			args["type"] = c.typ
		}
		out := doReport(t, e.cs, args)
		if out.Status != "created" || out.Papercut == nil {
			t.Fatalf("type %v: status %q, papercut %v; want created", c.typ, out.Status, out.Papercut)
		}
		if out.Papercut.Type != c.want {
			t.Errorf("type %v: summary type = %q, want %q", c.typ, out.Papercut.Type, c.want)
		}
		if got := getOne(t, e.cs, out.Papercut.ID).Metadata.Type; got != c.want {
			t.Errorf("type %v: papercuts_get metadata.type = %q, want %q", c.typ, got, c.want)
		}
	}
}

// TestE2EReportCreatedSummaryMatchesSearch checks that the summary a created
// report returns is the one papercuts_search returns for it, repo_name and
// current_workaround included.
func TestE2EReportCreatedSummaryMatchesSearch(t *testing.T) {
	e := newReadEnv(t)
	out := doReport(t, e.cs, map[string]any{
		"title": "terraform plan hangs on a locked state", "description": "plan waited forever on the lock",
		"workaround": "run terraform force-unlock with the lock id", "type": "bug", "severity": "high",
		"context": map[string]any{"repo_name": "org/infra", "tool": "terraform"},
	})
	if out.Status != "created" || out.Papercut == nil {
		t.Fatalf("status %q, papercut %v; want created", out.Status, out.Papercut)
	}
	got := *out.Papercut
	if got.Type != "bug" || deref(got.RepoName) != "org/infra" || deref(got.CurrentWorkaround) != "run terraform force-unlock with the lock id" {
		t.Errorf("created summary = %+v, want type bug, repo_name org/infra, and the workaround", got)
	}
	res := doSearch(t, e.cs, map[string]any{"state": "any"}).Results
	if len(res) != 1 {
		t.Fatalf("search: %d results, want 1", len(res))
	}
	if !reflect.DeepEqual(got, res[0]) {
		t.Errorf("created summary = %+v, search summary = %+v", got, res[0])
	}
}

// TestE2EReportPossibleDuplicates covers AC2.2.
func TestE2EReportPossibleDuplicates(t *testing.T) {
	e := newReadEnv(t)
	id := reportCreated(t, e.cs, "npm ci fails behind the corporate proxy")
	long := strings.Repeat("w", 400)
	e.addendum(t, id, papercuts.AddendumWorkaround, long)

	out := doReport(t, e.cs, map[string]any{"title": "npm ci fails behind the corporate proxy", "description": "again"})
	if out.Status != "possible_duplicates" || out.Papercut != nil {
		t.Fatalf("status %q, papercut %v; want possible_duplicates and no papercut", out.Status, out.Papercut)
	}
	if n := len(out.Candidates); n < 1 || n > 5 {
		t.Fatalf("%d candidates, want 1 to 5", n)
	}
	c := out.Candidates[0]
	if c.ID != id || c.MatchKind != "duplicate" {
		t.Errorf("candidate %d with match_kind %q, want %d, duplicate", c.ID, c.MatchKind, id)
	}
	if c.CurrentWorkaround == nil || len([]rune(*c.CurrentWorkaround)) != mcpserver.MaxSummaryWorkaround || !c.WorkaroundTruncated {
		t.Errorf("candidate current_workaround %q (truncated %v), want the workaround cut to %d characters",
			deref(c.CurrentWorkaround), c.WorkaroundTruncated, mcpserver.MaxSummaryWorkaround)
	}
	if n := papercutCount(t, e.cs); n != 1 {
		t.Errorf("%d papercuts after the blocked report, want 1", n)
	}
}

// TestE2EReportNextSteps covers AC2.3.
func TestE2EReportNextSteps(t *testing.T) {
	e := newReadEnv(t)
	args := map[string]any{"title": "kubectl port-forward drops after idle", "description": "it drops"}
	reportCreated(t, e.cs, args["title"].(string))
	res := call(t, e.cs, mcpserver.ReportToolName, args)
	if res.IsError {
		t.Fatalf("isError %q", resultText(res))
	}
	var out reportWriteOut
	b, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(b, &out)
	if out.Status != "possible_duplicates" {
		t.Fatalf("status %q, want possible_duplicates", out.Status)
	}
	for key, want := range map[string][]string{
		"duplicate":  {"papercuts_record_occurrence", "papercuts_add_addendum", "workaround", "note"},
		"regression": {"papercuts_record_occurrence", "reopen: true"},
		"no_match":   {"papercuts_report", "confirm_new: true"},
	} {
		got := out.NextSteps[key]
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("next_steps.%s = %q, does not name %q", key, got, w)
			}
		}
	}
	// The text block is the structured result as JSON, guidance included.
	var fromText reportWriteOut
	if err := json.Unmarshal([]byte(resultText(res)), &fromText); err != nil {
		t.Fatalf("text block is not JSON: %v", err)
	}
	if !reflect.DeepEqual(fromText.NextSteps, out.NextSteps) {
		t.Errorf("text block next_steps %v, want %v", fromText.NextSteps, out.NextSteps)
	}
}

// TestE2EReportPossibleDuplicatesRedacted covers AC2.4.
func TestE2EReportPossibleDuplicatesRedacted(t *testing.T) {
	e := newReadEnv(t)
	reportCreated(t, e.cs, "terraform plan hangs on the state lock")
	out := doReport(t, e.cs, map[string]any{
		"title": "terraform plan hangs on the state lock", "description": "with GITHUB_TOKEN=" + ghToken + " set",
	})
	if out.Status != "possible_duplicates" {
		t.Fatalf("status %q, want possible_duplicates", out.Status)
	}
	if len(out.Redacted) != 1 || out.Redacted[0] == "" {
		t.Errorf("redacted = %v, want the kind", out.Redacted)
	}
}

// TestE2EReportConfirmNew covers AC2.5.
func TestE2EReportConfirmNew(t *testing.T) {
	e := newReadEnv(t)
	args := map[string]any{"title": "pip install times out on the mirror", "description": "it times out"}
	first := reportCreated(t, e.cs, args["title"].(string))
	if out := doReport(t, e.cs, args); out.Status != "possible_duplicates" {
		t.Fatalf("status %q, want possible_duplicates", out.Status)
	}
	args["confirm_new"] = true
	out := doReport(t, e.cs, args)
	if out.Status != "created" || out.Papercut == nil || out.Papercut.ID == first {
		t.Fatalf("status %q, papercut %v; want a new papercut created", out.Status, out.Papercut)
	}
	if n := papercutCount(t, e.cs); n != 2 {
		t.Errorf("%d papercuts, want 2", n)
	}
}

// TestE2EReportRegressionCandidate covers AC2.6.
func TestE2EReportRegressionCandidate(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "gradle daemon leaks file handles")
	e.resolve(t, id, papercuts.ResolutionFixed)
	out := doReport(t, e.cs, map[string]any{"title": "gradle daemon leaks file handles", "description": "it is back"})
	if out.Status != "possible_duplicates" || len(out.Candidates) == 0 {
		t.Fatalf("status %q with %d candidates, want possible_duplicates", out.Status, len(out.Candidates))
	}
	if c := out.Candidates[0]; c.ID != id || c.MatchKind != "regression" {
		t.Errorf("candidate %d with match_kind %q, want %d, regression", c.ID, c.MatchKind, id)
	}
}

// TestE2EReportRedacted covers AC2.7.
func TestE2EReportRedacted(t *testing.T) {
	e := newReadEnv(t)
	out := doReport(t, e.cs, map[string]any{
		"title": "gh cli asks for auth in CI", "description": "export GITHUB_TOKEN=" + ghToken + " did not help",
	})
	if out.Status != "created" || out.Papercut == nil {
		t.Fatalf("status %q, want created", out.Status)
	}
	checkRedacted(t, out.Redacted, getOne(t, e.cs, out.Papercut.ID).Report.Description)
	clean := doReport(t, e.cs, map[string]any{"title": "make clean deletes the vendor dir", "description": "nothing secret"})
	if clean.Redacted != nil {
		t.Errorf("redacted = %v on a report with nothing to redact, want none", clean.Redacted)
	}
}

// TestE2EReportEmbedderDown covers AC2.8.
func TestE2EReportEmbedderDown(t *testing.T) {
	e := newReadEnv(t)
	e.emb.RejectAll()
	out := doReport(t, e.cs, map[string]any{"title": "embedder is down", "description": "the report still lands"})
	if out.Status != "created" || out.Papercut == nil {
		t.Fatalf("status %q, papercut %v; want created", out.Status, out.Papercut)
	}
}

// TestE2EReportValidationErrors covers AC2.9.
func TestE2EReportValidationErrors(t *testing.T) {
	e := newReadEnv(t)
	for _, c := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"empty title", map[string]any{"title": "", "description": "d"}, []string{"title", "required"}},
		{"long title", map[string]any{"title": strings.Repeat("t", 201), "description": "d"}, []string{"title", "too long", "200"}},
		{"long description", map[string]any{"title": "t", "description": strings.Repeat("d", 8001)}, []string{"description", "too long", "8000"}},
		{"severity", map[string]any{"title": "t", "description": "d", "severity": "critical"}, []string{"severity", "enum"}},
		{"type", map[string]any{"title": "t", "description": "d", "type": "chore"}, []string{"/properties/type", "friction", "bug"}},
		{"dotted context key", map[string]any{"title": "t", "description": "d", "context": map[string]any{"a.b": "x"}}, []string{"context", "a.b", "key must match"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			toolErr(t, e.cs, mcpserver.ReportToolName, c.args, c.want...)
		})
	}
	if n := papercutCount(t, e.cs); n != 0 {
		t.Errorf("%d papercuts after invalid reports, want none", n)
	}
}

// TestE2ERecordOccurrence covers AC3.1.
func TestE2ERecordOccurrence(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "docker compose ignores the env file")
	before := getOne(t, e.cs, id)
	first := doOccurrence(t, e.cs, map[string]any{"id": id, "body": "again today", "context": map[string]any{"repo_name": "org/repo"}})
	if first.Papercut.ID != id || first.Papercut.OccurrenceCount != 2 || first.Papercut.LastSeenAt.Before(before.LastSeenAt) {
		t.Errorf("after one occurrence: %+v, want occurrence_count 2 and last_seen_at not before %v", first.Papercut, before.LastSeenAt)
	}
	second := doOccurrence(t, e.cs, map[string]any{"id": id})
	if second.Papercut.OccurrenceCount != 3 || second.Papercut.LastSeenAt.Before(first.Papercut.LastSeenAt) {
		t.Errorf("after two occurrences: %+v, want occurrence_count 3 and last_seen_at not before %v", second.Papercut, first.Papercut.LastSeenAt)
	}
}

// TestE2ERecordOccurrenceInactiveRejected covers AC3.2.
func TestE2ERecordOccurrenceInactiveRejected(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "jest watch mode misses new files")
	e.resolve(t, id, papercuts.ResolutionFixed)
	toolErr(t, e.cs, mcpserver.RecordOccurrenceToolName, map[string]any{"id": id},
		"papercut "+strconv.FormatInt(id, 10)+" is resolved (fixed); pass reopen: true to record a regression")
	if n := getOne(t, e.cs, id).OccurrenceCount; n != 1 {
		t.Errorf("occurrence_count %d, want 1", n)
	}
}

// TestE2ERecordOccurrenceReopen covers AC3.3.
func TestE2ERecordOccurrenceReopen(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "vite hmr stops after a rename")
	e.resolve(t, id, papercuts.ResolutionFixed)
	before := getOne(t, e.cs, id)
	out := doOccurrence(t, e.cs, map[string]any{"id": id, "reopen": true, "body": "it is back"})
	if !out.Papercut.Active || out.Papercut.Resolution != nil || out.Papercut.OccurrenceCount != 2 {
		t.Errorf("summary %+v, want active, no resolution, occurrence_count 2", out.Papercut)
	}
	after := getOne(t, e.cs, id)
	if got := after.AddendumCounts["state_change"] - before.AddendumCounts["state_change"]; got != 1 {
		t.Fatalf("%d new state_change addendums, want 1", got)
	}
	if got := after.AddendumCounts["occurrence"] - before.AddendumCounts["occurrence"]; got != 1 {
		t.Fatalf("%d new occurrence addendums, want 1", got)
	}
	sc, occ := newestAddendum(t, after, "state_change"), newestAddendum(t, after, "occurrence")
	from := asMap(sc.Context["from"])
	if from["resolution"] != "fixed" || from["resolution_note"] != "closed in a test" {
		t.Errorf("state_change from = %v, want the old resolution and note", from)
	}
	if occ.ID <= sc.ID {
		t.Errorf("occurrence addendum %d is not after state_change %d", occ.ID, sc.ID)
	}
}

// TestE2ERecordOccurrenceUnknownID covers AC3.4.
func TestE2ERecordOccurrenceUnknownID(t *testing.T) {
	e := newReadEnv(t)
	toolErr(t, e.cs, mcpserver.RecordOccurrenceToolName, map[string]any{"id": 424242}, "papercut 424242 not found")
}

// TestE2ERecordOccurrenceReopenOnActive covers AC3.5.
func TestE2ERecordOccurrenceReopenOnActive(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "rustc ices on a const generic")
	out := doOccurrence(t, e.cs, map[string]any{"id": id, "reopen": true})
	if !out.Papercut.Active || out.Papercut.OccurrenceCount != 2 {
		t.Errorf("summary %+v, want active with occurrence_count 2", out.Papercut)
	}
	if n := getOne(t, e.cs, id).AddendumCounts["state_change"]; n != 0 {
		t.Errorf("%d state_change addendums, want none", n)
	}
}

// TestE2EAddWorkaround covers AC4.1.
func TestE2EAddWorkaround(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "go mod tidy drops a tool dependency")
	body := "pin it in tools.go"
	out := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "workaround", "body": body, "context": map[string]any{"go": "1.27"}})
	a := out.Addendum
	if a.ID <= 0 || a.Kind != "workaround" || deref(a.Body) != body || a.Context["go"] != "1.27" || a.CreatedAt.IsZero() {
		t.Errorf("addendum = %+v, want the new workaround with its context and created_at", a)
	}
	if out.Papercut.ID != id || deref(out.Papercut.CurrentWorkaround) != body {
		t.Errorf("summary current_workaround %q, want %q", deref(out.Papercut.CurrentWorkaround), body)
	}
}

// TestE2EAddAddendumInactive covers AC4.2.
func TestE2EAddAddendumInactive(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "eslint flat config ignores overrides")
	e.resolve(t, id, papercuts.ResolutionFixed)
	if out := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "note", "body": "fixed in 9.2"}); out.Addendum.Kind != "note" {
		t.Errorf("addendum = %+v, want a note", out.Addendum)
	}
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "workaround", "body": "w"},
		"reactivate it with papercuts_update")
}

// TestE2EAddAddendumKindRejected covers AC4.3.
func TestE2EAddAddendumKindRejected(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "black and isort disagree")
	for _, kind := range []string{"occurrence", "state_change"} {
		toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": kind, "body": "b"}, "kind")
	}
	for kind, n := range getOne(t, e.cs, id).AddendumCounts {
		if n != 0 {
			t.Errorf("%d %s addendums, want none", n, kind)
		}
	}
}

// TestE2EAddAddendumBodyRules covers AC4.4.
func TestE2EAddAddendumBodyRules(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "aws sso login loops in WSL")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "note", "body": ""}, "body", "required")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "note", "body": strings.Repeat("b", 8001)},
		"body", "too long")
	out := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "note", "body": "used GITHUB_TOKEN=" + ghToken})
	checkRedacted(t, out.Redacted, deref(newestAddendum(t, getOne(t, e.cs, id), "note").Body))
}

// TestE2EWritesRefusedDuringMaintenance covers AC5.1.
func TestE2EWritesRefusedDuringMaintenance(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "before maintenance")
	holdServeKey(t, e)
	maintenanceErr(t, e.cs, mcpserver.ReportToolName, map[string]any{"title": "during maintenance", "description": "d"})
	maintenanceErr(t, e.cs, mcpserver.RecordOccurrenceToolName, map[string]any{"id": id})
	maintenanceErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "note", "body": "b"})
	if n := papercutCount(t, e.cs); n != 1 {
		t.Errorf("%d papercuts, want 1", n)
	}
	for kind, n := range getOne(t, e.cs, id).AddendumCounts {
		if n != 0 {
			t.Errorf("%d %s addendums written during maintenance, want none", n, kind)
		}
	}
}

// TestE2EValidationErrorsHaveNoCode covers AC5.2: toolErr fails on any
// structuredContent, so a code too.
func TestE2EValidationErrorsHaveNoCode(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "has no code")
	toolErr(t, e.cs, mcpserver.ReportToolName, map[string]any{"title": "", "description": "d"}, "title")
	toolErr(t, e.cs, mcpserver.RecordOccurrenceToolName, map[string]any{"id": id, "body": strings.Repeat("b", 8001)}, "body")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "note", "body": ""}, "body")
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id}, "sets no field")
}

// TestE2EReportPossibleDuplicatesFixPRURL covers #71 AC1.4: a candidate with a
// fix in flight carries fix_pr_url on the wire.
func TestE2EReportPossibleDuplicatesFixPRURL(t *testing.T) {
	e := newReadEnv(t)
	id := reportCreated(t, e.cs, "pnpm install fails on a stale lockfile")
	e.linkPR(t, id)
	out := doReport(t, e.cs, map[string]any{"title": "pnpm install fails on a stale lockfile", "description": "again"})
	if out.Status != "possible_duplicates" || len(out.Candidates) == 0 || out.Candidates[0].ID != id {
		t.Fatalf("status %q, candidates %+v; want possible_duplicates with %d first", out.Status, out.Candidates, id)
	}
	checkFixPRURL(t, "candidate", out.Candidates[0].summaryOut, fixPR)
}

// TestE2EWriteSummariesFixPRURL covers #71 AC1.5 for
// papercuts_record_occurrence and papercuts_add_addendum, and #71 AC1.3 for
// the reopen path: both responses
// carry fix_pr_url while the papercut is active with a linked pull request,
// and after it is resolved and reopened with reopen: true there is none.
func TestE2EWriteSummariesFixPRURL(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "kubectl port-forward drops after idle")
	e.linkPR(t, id)
	occ := doOccurrence(t, e.cs, map[string]any{"id": id})
	checkFixPRURL(t, "record_occurrence", occ.Papercut, fixPR)
	add := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "note", "body": "the fix is under review"})
	checkFixPRURL(t, "add_addendum", add.Papercut, fixPR)

	e.resolve(t, id, papercuts.ResolutionFixed)
	occ = doOccurrence(t, e.cs, map[string]any{"id": id, "reopen": true})
	if !occ.Papercut.Active {
		t.Fatalf("summary after reopen = %+v, want active", occ.Papercut)
	}
	checkFixPRURL(t, "record_occurrence reopening", occ.Papercut, "")
	if gh, has := getOne(t, e.cs, id).Metadata.Context["github"]; has {
		t.Errorf("metadata context github after reopen = %v, want removed", gh)
	}
	checkFixPRURL(t, "search after reopening", doSearch(t, e.cs, map[string]any{}).Results[0], "")
}

// TestE2EAddRootCause covers #73 AC1.1: papercuts_add_addendum with kind
// root_cause returns the addendum, and from then on the papercut's summary
// carries root_cause in search, in every write response (add_addendum,
// record_occurrence, update, and a blocked report's candidates), and get
// returns it as current_root_cause.
func TestE2EAddRootCause(t *testing.T) {
	e := newReadEnv(t)
	id := reportCreated(t, e.cs, "test_multiple_episodes_with_reset fails")
	if s := doSearch(t, e.cs, map[string]any{}).Results[0]; s.RootCause != nil {
		t.Fatalf("search summary before any root cause: root_cause %q, want absent", *s.RootCause)
	}
	body := "the state endpoint returns NaN after a reset"
	out := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "root_cause", "body": body, "context": map[string]any{"repo_name": "org/env"}})
	a := out.Addendum
	if a.ID <= 0 || a.Kind != "root_cause" || deref(a.Body) != body || a.Context["repo_name"] != "org/env" || a.CreatedAt.IsZero() {
		t.Errorf("addendum = %+v, want the new root cause with its context and created_at", a)
	}
	checkRootCause(t, "add_addendum", out.Papercut, body)
	checkRootCause(t, "search", doSearch(t, e.cs, map[string]any{}).Results[0], body)
	checkRootCause(t, "add_addendum note", doAddendum(t, e.cs, map[string]any{"id": id, "kind": "note", "body": "seen in CI"}).Papercut, body)
	checkRootCause(t, "record_occurrence", doOccurrence(t, e.cs, map[string]any{"id": id}).Papercut, body)
	checkRootCause(t, "update", doUpdate(t, e.cs, map[string]any{"id": id, "severity": "high"}).Papercut, body)
	rep := doReport(t, e.cs, map[string]any{"title": "test_multiple_episodes_with_reset fails", "description": "again"})
	if rep.Status != "possible_duplicates" || len(rep.Candidates) == 0 || rep.Candidates[0].ID != id {
		t.Fatalf("status %q, candidates %+v; want possible_duplicates with %d first", rep.Status, rep.Candidates, id)
	}
	checkRootCause(t, "report candidate", rep.Candidates[0].summaryOut, body)
	if p := getOne(t, e.cs, id); deref(p.CurrentRootCause) != body || p.AddendumCounts["root_cause"] != 1 {
		t.Errorf("get current_root_cause %q, addendum_counts.root_cause %d; want %q and 1",
			deref(p.CurrentRootCause), p.AddendumCounts["root_cause"], body)
	}
}

// TestE2EAddRootCauseRules covers #73 AC1.3 and AC1.4 on the wire: a body
// that is empty, over 300 characters, or missing is an isError naming body
// (and, from the service, the limit) that writes nothing, and a root cause is
// accepted on an inactive papercut, which stays inactive.
func TestE2EAddRootCauseRules(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "pytest-xdist hangs on teardown")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "root_cause", "body": " "}, "body", "1 to 300 characters")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "root_cause", "body": strings.Repeat("r", 301)},
		"body", "1 to 300 characters")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "root_cause"}, "body")
	if p := getOne(t, e.cs, id); p.AddendumCounts["root_cause"] != 0 || p.CurrentRootCause != nil {
		t.Fatalf("after refused root causes: %d root_cause addendums, current_root_cause %v; want none",
			p.AddendumCounts["root_cause"], p.CurrentRootCause)
	}

	e.resolve(t, id, papercuts.ResolutionFixed)
	out := doAddendum(t, e.cs, map[string]any{"id": id, "kind": "root_cause", "body": "a leaked worker process"})
	if out.Papercut.Active {
		t.Errorf("summary after a root cause on a resolved papercut: active, want inactive")
	}
	checkRootCause(t, "add_addendum on a resolved papercut", out.Papercut, "a leaked worker process")
	toolErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "workaround", "body": "w"},
		"reactivate it with papercuts_update")
}

// checkRootCause fails the test unless s carries want as root_cause.
func checkRootCause(t *testing.T, where string, s summaryOut, want string) {
	t.Helper()
	if deref(s.RootCause) != want {
		t.Errorf("%s: root_cause = %q (present %v), want %q", where, deref(s.RootCause), s.RootCause != nil, want)
	}
}
