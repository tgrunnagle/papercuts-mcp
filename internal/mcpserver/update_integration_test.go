//go:build integration

package mcpserver_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// TestE2EUpdateResolve covers AC7.1.
func TestE2EUpdateResolve(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "playwright flakes on the first run")
	out := doUpdate(t, e.cs, resolveArgs(id))
	md := out.Metadata
	if md.Active || deref(md.Resolution) != "fixed" || deref(md.ResolutionNote) != "fixed by the retry wrapper" || md.ResolvedAt == nil {
		t.Errorf("metadata = %+v, want resolved as fixed with the note and resolved_at", md)
	}
	want := map[string]any{
		"github": map[string]any{"pr_url": "https://github.com/org/repo/pull/7"},
		"fix":    map[string]any{"kind": "test"},
	}
	if !reflect.DeepEqual(md.Context, want) {
		t.Errorf("context = %v, want %v", md.Context, want)
	}
	if s := out.Papercut; s.ID != id || s.Active || deref(s.Resolution) != "fixed" || s.ResolvedAt == nil {
		t.Errorf("summary = %+v, want the resolved papercut", s)
	}
}

// TestE2EUpdateRepeatIsNoOp covers AC7.2.
func TestE2EUpdateRepeatIsNoOp(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "cargo build relinks every time")
	first := doUpdate(t, e.cs, resolveArgs(id))
	second := doUpdate(t, e.cs, resolveArgs(id))
	if !reflect.DeepEqual(first.Metadata, second.Metadata) || !first.Metadata.UpdatedAt.Equal(second.Metadata.UpdatedAt) {
		t.Errorf("repeat metadata = %+v, want %+v unchanged", second.Metadata, first.Metadata)
	}
	if !reflect.DeepEqual(first.Papercut, second.Papercut) || second.Papercut.ID != id {
		t.Errorf("repeat summary = %+v, want %+v unchanged", second.Papercut, first.Papercut)
	}
	if n := getOne(t, e.cs, id).AddendumCounts["state_change"]; n != 1 {
		t.Errorf("%d state_change addendums, want 1", n)
	}
}

// TestE2EUpdateReactivate covers AC7.3.
func TestE2EUpdateReactivate(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "mypy misses a stub after upgrade")
	doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{
		"github": map[string]any{"issue_url": "https://github.com/org/repo/issues/3"},
	}})
	doUpdate(t, e.cs, resolveArgs(id))
	out := doUpdate(t, e.cs, map[string]any{"id": id, "active": true})
	md := out.Metadata
	if !md.Active || md.Resolution != nil || md.ResolutionNote != nil || md.DuplicateOf != nil || md.ResolvedAt != nil {
		t.Errorf("metadata = %+v, want active with no resolution fields", md)
	}
	if want := map[string]any{"github": map[string]any{"issue_url": "https://github.com/org/repo/issues/3"}}; !reflect.DeepEqual(md.Context, want) {
		t.Errorf("context = %v, want %v", md.Context, want)
	}
	sc := newestAddendum(t, getOne(t, e.cs, id), "state_change")
	from := asMap(sc.Context["from"])
	if from["resolution"] != "fixed" || from["resolution_note"] != "fixed by the retry wrapper" {
		t.Errorf("state_change from = %v, want the old resolution and note", from)
	}
	if to := asMap(sc.Context["to"]); to["active"] != true {
		t.Errorf("state_change to = %v, want active", to)
	}
	wantCleared := map[string]any{
		"fix":    map[string]any{"kind": "test"},
		"github": map[string]any{"pr_url": "https://github.com/org/repo/pull/7"},
	}
	if !reflect.DeepEqual(sc.Context["cleared"], wantCleared) {
		t.Errorf("state_change cleared = %v, want %v", sc.Context["cleared"], wantCleared)
	}
}

// TestE2EUpdateSeverityOnly covers AC7.4.
func TestE2EUpdateSeverityOnly(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "dotnet restore is slow on cold cache")
	out := doUpdate(t, e.cs, map[string]any{"id": id, "severity": "high"})
	if out.Metadata.Severity != "high" || out.Papercut.Severity != "high" {
		t.Errorf("severity %q (summary %q), want high", out.Metadata.Severity, out.Papercut.Severity)
	}
	if n := getOne(t, e.cs, id).AddendumCounts["state_change"]; n != 0 {
		t.Errorf("%d state_change addendums, want none", n)
	}
}

// TestE2EUpdateTypeOnly covers #88 AC1.4 on the wire: a call with only type
// changes it in the metadata and the summary, with no state_change.
func TestE2EUpdateTypeOnly(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "csv export drops the last row")
	out := doUpdate(t, e.cs, map[string]any{"id": id, "type": "bug"})
	if out.Metadata.Type != "bug" || out.Papercut.Type != "bug" || out.Metadata.Severity != "medium" {
		t.Errorf("type %q (summary %q), severity %q; want bug, bug, medium", out.Metadata.Type, out.Papercut.Type, out.Metadata.Severity)
	}
	if n := getOne(t, e.cs, id).AddendumCounts["state_change"]; n != 0 {
		t.Errorf("%d state_change addendums, want none", n)
	}
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "type": "chore", "severity": "high"}, "/properties/type", "friction", "bug")
	if md := getOne(t, e.cs, id).Metadata; md.Type != "bug" || md.Severity != "medium" {
		t.Errorf("after a rejected type: type %q, severity %q; want bug, medium", md.Type, md.Severity)
	}
}

// TestE2EUpdateDuplicateOfFixed covers AC7.5.
func TestE2EUpdateDuplicateOfFixed(t *testing.T) {
	e := newReadEnv(t)
	target := e.titled(t, "node-gyp needs python2")
	e.resolve(t, target, papercuts.ResolutionFixed)
	id := e.titled(t, "native addon build fails")
	out := doUpdate(t, e.cs, map[string]any{
		"id": id, "active": false, "resolution": "duplicate", "resolution_note": "same root cause", "duplicate_of": target,
	})
	if deref(out.Metadata.Resolution) != "duplicate" || out.Metadata.DuplicateOf == nil || *out.Metadata.DuplicateOf != target {
		t.Errorf("metadata = %+v, want a duplicate of %d", out.Metadata, target)
	}
}

// TestE2EUpdateDuplicateRoot checks that papercuts_update returns the
// duplicate_root papercuts_get does: the duplicate_of target right after a
// resolve as duplicate, the end of the chain once the target is itself marked
// a duplicate, and nothing on a papercut that is not a duplicate.
func TestE2EUpdateDuplicateRoot(t *testing.T) {
	e := newReadEnv(t)
	a := e.titled(t, "duplicate of a duplicate")
	b := e.titled(t, "middle")
	c := e.titled(t, "root")
	out := doUpdate(t, e.cs, map[string]any{
		"id": a, "active": false, "resolution": "duplicate", "resolution_note": "same friction", "duplicate_of": b,
	})
	if r := out.Metadata.DuplicateRoot; r == nil || *r != b {
		t.Errorf("after resolve: duplicate_root %v, want %d", r, b)
	}
	doUpdate(t, e.cs, map[string]any{
		"id": b, "active": false, "resolution": "duplicate", "resolution_note": "same friction", "duplicate_of": c,
	})

	out = doUpdate(t, e.cs, map[string]any{"id": a, "severity": "high"})
	if r := out.Metadata.DuplicateRoot; r == nil || *r != c {
		t.Errorf("after the chain grew: duplicate_root %v, want %d", r, c)
	}
	if want := getOne(t, e.cs, a).Metadata; !reflect.DeepEqual(out.Metadata, want) {
		t.Errorf("update metadata = %+v, want get's %+v", out.Metadata, want)
	}
	if r := doUpdate(t, e.cs, map[string]any{"id": c, "severity": "low"}).Metadata.DuplicateRoot; r != nil {
		t.Errorf("not a duplicate: duplicate_root %d, want absent", *r)
	}
}

// TestE2EUpdateContextMergePatch covers AC8.1.
func TestE2EUpdateContextMergePatch(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "bazel remote cache misses")
	doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{
		"github": map[string]any{"issue_url": "A", "pr_url": "B"}, "tools": []any{"x"},
	}})
	out := doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{
		"github": map[string]any{"pr_url": nil}, "tools": []any{"y"},
	}})
	if want := map[string]any{"github": map[string]any{"issue_url": "A"}, "tools": []any{"y"}}; !reflect.DeepEqual(out.Metadata.Context, want) {
		t.Errorf("context = %v, want %v", out.Metadata.Context, want)
	}
}

// TestE2EUpdateContextPatchValidation covers AC8.2.
func TestE2EUpdateContextPatchValidation(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "sbt resolves the wrong scala version")
	stored := map[string]any{"keep": "me"}
	doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": stored})
	deep := map[string]any{"x": "leaf"}
	for range 5 {
		deep = map[string]any{"n": deep}
	}
	for _, c := range []struct {
		name  string
		patch map[string]any
		want  []string
	}{
		{"size", map[string]any{"big": strings.Repeat("x", 17000)}, []string{"context_patch", "too large"}},
		{"depth", deep, []string{"context_patch", "too deeply"}},
		{"dotted key", map[string]any{"a.b": "x"}, []string{"context_patch", "key must match"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "context_patch": c.patch}, c.want...)
			if got := getOne(t, e.cs, id).Metadata.Context; !reflect.DeepEqual(got, stored) {
				t.Errorf("stored context = %v, want %v unchanged", got, stored)
			}
		})
	}
}

// TestE2EUpdateContextPatchMustBeObject covers AC8.3.
func TestE2EUpdateContextPatchMustBeObject(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "helm diff shows secrets")
	for _, patch := range []any{"a string", []any{"an", "array"}} {
		toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "context_patch": patch}, "context_patch")
	}
}

// TestE2EUpdateContextPatchRedaction covers AC8.4.
func TestE2EUpdateContextPatchRedaction(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "vault agent token expires early")
	doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{"old": "x"}})
	out := doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{"api_token": "abc123", "old": nil}})
	if len(out.Redacted) == 0 {
		t.Errorf("redacted = %v, want the kind", out.Redacted)
	}
	ctx := getOne(t, e.cs, id).Metadata.Context
	if v, _ := ctx["api_token"].(string); !strings.HasPrefix(v, "[REDACTED:") {
		t.Errorf("stored api_token = %v, want a marker", ctx["api_token"])
	}
	if _, has := ctx["old"]; has {
		t.Errorf("stored context %v still has old", ctx)
	}
}

// TestE2EUpdateNoFields covers AC9.1.
func TestE2EUpdateNoFields(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "nothing to change")
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id}, "sets no field")
}

// TestE2EUpdateNullRejected covers AC9.2.
func TestE2EUpdateNullRejected(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "null is not omitted")
	for _, field := range []string{"type", "severity", "active", "resolution", "resolution_note", "duplicate_of", "context_patch"} {
		t.Run(field, func(t *testing.T) {
			args := map[string]any{"id": id, field: nil}
			if field == "severity" {
				args["context_patch"] = map[string]any{"k": "v"}
			} else {
				args["severity"] = "high"
			}
			// The path, not the bare name: "type" is in other schema errors.
			toolErr(t, e.cs, mcpserver.UpdateToolName, args, "/properties/"+field)
			md := getOne(t, e.cs, id).Metadata
			if md.Type != "friction" || md.Severity != "medium" || len(md.Context) != 0 || !md.Active {
				t.Errorf("metadata = %+v, want nothing written", md)
			}
		})
	}
}

// TestE2EUpdateSchemaNonNull covers AC9.3.
func TestE2EUpdateSchemaNonNull(t *testing.T) {
	e := newReadEnv(t)
	tool, found := listTools(t, e.cs)[mcpserver.UpdateToolName]
	if !found {
		t.Fatalf("tools/list has no %s", mcpserver.UpdateToolName)
	}
	props := asMap(asMap(tool.InputSchema)["properties"])
	for _, field := range []string{"type", "severity", "active", "resolution", "resolution_note", "duplicate_of", "context_patch"} {
		p := asMap(props[field])
		typ, isString := p["type"].(string)
		if !isString || typ == "null" || p["types"] != nil || p["anyOf"] != nil || p["oneOf"] != nil {
			t.Errorf("%s schema = %v, want one non-null type", field, p)
		}
	}
	id := e.titled(t, "nested null deletes")
	doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{"a": map[string]any{"b": "x", "c": "y"}}})
	out := doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{"a": map[string]any{"b": nil}}})
	if want := map[string]any{"a": map[string]any{"c": "y"}}; !reflect.DeepEqual(out.Metadata.Context, want) {
		t.Errorf("context = %v, want %v", out.Metadata.Context, want)
	}
}

// TestE2EUpdateStateRuleErrors covers AC9.4.
func TestE2EUpdateStateRuleErrors(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "state rules")
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "active": false, "resolution": "fixed"}, "resolution_note")
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "active": false, "resolution_note": "n"}, "resolution")
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "resolution": "fixed"}, "active: false")
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "active": true, "resolution": "fixed"}, "active: true")
	if md := getOne(t, e.cs, id).Metadata; !md.Active || md.Resolution != nil {
		t.Errorf("metadata = %+v, want unchanged", md)
	}
}

// TestE2EUpdateDuplicateOfErrors covers AC9.5.
func TestE2EUpdateDuplicateOfErrors(t *testing.T) {
	e := newReadEnv(t)
	root := e.titled(t, "the root")
	dup := e.titled(t, "a duplicate of the root")
	e.update(t, papercuts.UpdateRequest{
		ID: dup, Active: papercuts.Some(false), Resolution: papercuts.Some(papercuts.ResolutionDuplicate),
		ResolutionNote: papercuts.Some("same"), DuplicateOf: papercuts.Some(root),
	})
	id := e.titled(t, "the subject")
	resolveAsDup := func(target int64, resolution string) map[string]any {
		return map[string]any{"id": id, "active": false, "resolution": resolution, "resolution_note": "n", "duplicate_of": target}
	}
	toolErr(t, e.cs, mcpserver.UpdateToolName, resolveAsDup(dup, "duplicate"), "papercut "+strconv.FormatInt(root, 10))
	toolErr(t, e.cs, mcpserver.UpdateToolName, resolveAsDup(id, "duplicate"), "itself")
	toolErr(t, e.cs, mcpserver.UpdateToolName, resolveAsDup(root, "fixed"), "duplicate_of requires resolution: duplicate")
}

// TestE2EUpdateUnknownID covers AC9.6.
func TestE2EUpdateUnknownID(t *testing.T) {
	e := newReadEnv(t)
	toolErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": 424242, "severity": "high"}, "papercut 424242 not found")
}

// TestE2EUpdateRefusedDuringMaintenance covers AC9.7.
func TestE2EUpdateRefusedDuringMaintenance(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "update during maintenance")
	holdServeKey(t, e)
	maintenanceErr(t, e.cs, mcpserver.UpdateToolName, map[string]any{"id": id, "severity": "high"})
	if md := getOne(t, e.cs, id).Metadata; md.Severity != "medium" {
		t.Errorf("severity %q, want medium unchanged", md.Severity)
	}
}

// TestE2EUpdateFixPRURL covers #71 AC1.5 for papercuts_update and #71 AC1.3
// for its reactivation path: linking a pull request on an active papercut puts it in
// the response summary as fix_pr_url, resolving drops fix_pr_url (the
// papercut is no longer active), and reactivating with active: true leaves
// none, since the § 4.5 state rule removes github.pr_url.
func TestE2EUpdateFixPRURL(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "helm upgrade times out on a slow cluster")
	out := doUpdate(t, e.cs, map[string]any{"id": id, "context_patch": map[string]any{
		"github": map[string]any{"pr_url": fixPR},
	}})
	checkFixPRURL(t, "update linking the pull request", out.Papercut, fixPR)
	checkFixPRURL(t, "search after linking", doSearch(t, e.cs, map[string]any{}).Results[0], fixPR)

	out = doUpdate(t, e.cs, resolveArgs(id))
	checkFixPRURL(t, "update resolving", out.Papercut, "")

	out = doUpdate(t, e.cs, map[string]any{"id": id, "active": true})
	checkFixPRURL(t, "update reactivating", out.Papercut, "")
	if _, has := out.Metadata.Context["github"]; has {
		t.Errorf("metadata context after reactivating = %v, want no github.pr_url", out.Metadata.Context)
	}
	res := doSearch(t, e.cs, map[string]any{}).Results
	if len(res) != 1 || res[0].ID != id {
		t.Fatalf("search after reactivating: %v, want [%d]", ids(res), id)
	}
	checkFixPRURL(t, "search after reactivating", res[0], "")
}
