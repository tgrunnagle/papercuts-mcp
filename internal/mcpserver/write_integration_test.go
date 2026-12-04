//go:build integration

package mcpserver_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// The decoded write tool outputs.
type (
	candidateOut struct {
		summaryOut
		MatchKind string `json:"match_kind"`
	}
	reportOut struct {
		Status     string            `json:"status"`
		Papercut   *summaryOut       `json:"papercut"`
		Candidates []candidateOut    `json:"candidates"`
		NextSteps  map[string]string `json:"next_steps"`
		Redacted   []string          `json:"redacted"`
	}
	occurrenceOut struct {
		Papercut summaryOut `json:"papercut"`
		Redacted []string   `json:"redacted"`
	}
	addendumWriteOut struct {
		Addendum addendumOut `json:"addendum"`
		Papercut summaryOut  `json:"papercut"`
		Redacted []string    `json:"redacted"`
	}
)

// maintenanceText is the text every write refused during maintenance holds.
const maintenanceText = "the database is under maintenance (reembed or reindex is running)"

func doReport(t *testing.T, cs *mcp.ClientSession, args map[string]any) reportOut {
	t.Helper()
	var out reportOut
	ok(t, cs, mcpserver.ReportToolName, args, &out)
	return out
}

// created reports a papercut through papercuts_report, fails the test
// unless it is created, and returns its id.
func created(t *testing.T, cs *mcp.ClientSession, title string) int64 {
	t.Helper()
	out := doReport(t, cs, map[string]any{"title": title, "description": "description of " + title})
	if out.Status != "created" || out.Papercut == nil {
		t.Fatalf("report %q: status %q, papercut %v; want created", title, out.Status, out.Papercut)
	}
	return out.Papercut.ID
}

func doOccurrence(t *testing.T, cs *mcp.ClientSession, args map[string]any) occurrenceOut {
	t.Helper()
	var out occurrenceOut
	ok(t, cs, mcpserver.RecordOccurrenceToolName, args, &out)
	return out
}

func doAddendum(t *testing.T, cs *mcp.ClientSession, args map[string]any) addendumWriteOut {
	t.Helper()
	var out addendumWriteOut
	ok(t, cs, mcpserver.AddAddendumToolName, args, &out)
	return out
}

// getOne returns one papercut through papercuts_get, with up to 200
// addendums.
func getOne(t *testing.T, cs *mcp.ClientSession, id int64) papercutOut {
	t.Helper()
	out := doGet(t, cs, map[string]any{"ids": []int64{id}, "addendum_limit": 200})
	if len(out.Papercuts) != 1 {
		t.Fatalf("get %d: %d papercuts", id, len(out.Papercuts))
	}
	return out.Papercuts[0]
}

// stateChanges returns a papercut's state_change addendums in id order.
func stateChanges(p papercutOut) []addendumOut {
	var out []addendumOut
	for _, a := range p.Addendums {
		if a.Kind == "state_change" {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b addendumOut) int { return int(a.ID - b.ID) })
	return out
}

// newest returns a papercut's newest addendum of kind.
func newest(t *testing.T, p papercutOut, kind string) addendumOut {
	t.Helper()
	for _, a := range p.Addendums { // newest first
		if a.Kind == kind {
			return a
		}
	}
	t.Fatalf("papercut %d has no %s addendum", p.ID, kind)
	return addendumOut{}
}

// count returns the number of papercuts in the database, in any state.
func count(t *testing.T, cs *mcp.ClientSession) int {
	t.Helper()
	return len(doSearch(t, cs, map[string]any{"state": "any", "limit": 50}).Results)
}

// holdServeKey takes the serve key exclusively on a connection of its own,
// as reindex and reembed do, and holds it until the test ends.
func holdServeKey(t *testing.T, e *readEnv) {
	t.Helper()
	conn, err := pgx.Connect(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}
}

// maintenanceErr calls a tool and fails the test unless the result is the
// maintenance error: isError, structuredContent {"code": "maintenance"},
// and the maintenance text.
func maintenanceErr(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) {
	t.Helper()
	res := call(t, cs, tool, args)
	if !res.IsError {
		t.Errorf("%s: not isError; want the maintenance error", tool)
	}
	if want := map[string]any{"code": "maintenance"}; !reflect.DeepEqual(res.StructuredContent, want) {
		t.Errorf("%s: structuredContent %v, want %v", tool, res.StructuredContent, want)
	}
	if msg := resultText(res); !strings.Contains(msg, maintenanceText) {
		t.Errorf("%s: message %q does not contain %q", tool, msg, maintenanceText)
	}
}

// checkRedacted fails the test unless redacted lists one kind, stored holds
// that kind's marker, and stored does not hold the token.
func checkRedacted(t *testing.T, redacted []string, stored string) {
	t.Helper()
	if len(redacted) != 1 {
		t.Fatalf("redacted = %v, want one kind", redacted)
	}
	if marker := "[REDACTED:" + redacted[0] + "]"; strings.Contains(stored, ghToken) || !strings.Contains(stored, marker) {
		t.Errorf("stored %q, want %s and not the token", stored, marker)
	}
}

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
	var out reportOut
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	p := out.Papercut
	if out.Status != "created" || p == nil {
		t.Fatalf("status %q, papercut %v; want created with a papercut", out.Status, p)
	}
	if p.ID <= 0 || p.Severity != "medium" || !p.Active || p.OccurrenceCount != 1 {
		t.Errorf("papercut = %+v, want a new id, severity medium, active, occurrence_count 1", *p)
	}
	if out.Redacted != nil {
		t.Errorf("redacted = %v, want none", out.Redacted)
	}
}

// TestE2EReportPossibleDuplicates covers AC2.2.
func TestE2EReportPossibleDuplicates(t *testing.T) {
	e := newReadEnv(t)
	id := created(t, e.cs, "npm ci fails behind the corporate proxy")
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
	if n := count(t, e.cs); n != 1 {
		t.Errorf("%d papercuts after the blocked report, want 1", n)
	}
}

// TestE2EReportNextSteps covers AC2.3.
func TestE2EReportNextSteps(t *testing.T) {
	e := newReadEnv(t)
	args := map[string]any{"title": "kubectl port-forward drops after idle", "description": "it drops"}
	created(t, e.cs, args["title"].(string))
	res := call(t, e.cs, mcpserver.ReportToolName, args)
	if res.IsError {
		t.Fatalf("isError %q", resultText(res))
	}
	var out reportOut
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
	var fromText reportOut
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
	created(t, e.cs, "terraform plan hangs on the state lock")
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
	first := created(t, e.cs, args["title"].(string))
	if out := doReport(t, e.cs, args); out.Status != "possible_duplicates" {
		t.Fatalf("status %q, want possible_duplicates", out.Status)
	}
	args["confirm_new"] = true
	out := doReport(t, e.cs, args)
	if out.Status != "created" || out.Papercut == nil || out.Papercut.ID == first {
		t.Fatalf("status %q, papercut %v; want a new papercut created", out.Status, out.Papercut)
	}
	if n := count(t, e.cs); n != 2 {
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
		{"dotted context key", map[string]any{"title": "t", "description": "d", "context": map[string]any{"a.b": "x"}}, []string{"context", "a.b", "key must match"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			toolErr(t, e.cs, mcpserver.ReportToolName, c.args, c.want...)
		})
	}
	if n := count(t, e.cs); n != 0 {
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
	sc, occ := newest(t, after, "state_change"), newest(t, after, "occurrence")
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
	checkRedacted(t, out.Redacted, deref(newest(t, getOne(t, e.cs, id), "note").Body))
}

// TestE2EWritesRefusedDuringMaintenance covers AC5.1.
func TestE2EWritesRefusedDuringMaintenance(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "before maintenance")
	holdServeKey(t, e)
	maintenanceErr(t, e.cs, mcpserver.ReportToolName, map[string]any{"title": "during maintenance", "description": "d"})
	maintenanceErr(t, e.cs, mcpserver.RecordOccurrenceToolName, map[string]any{"id": id})
	maintenanceErr(t, e.cs, mcpserver.AddAddendumToolName, map[string]any{"id": id, "kind": "note", "body": "b"})
	if n := count(t, e.cs); n != 1 {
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
