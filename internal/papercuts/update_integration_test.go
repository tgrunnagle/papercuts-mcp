//go:build integration

package papercuts_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

func TestUpdateNoOpTouchesNothing(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "resolve twice")
	calls := []papercuts.UpdateRequest{
		resolveReq(id, papercuts.ResolutionFixed, "fixed"),
		{ID: id, Severity: papercuts.Some(papercuts.SeverityHigh)},
		{ID: id, ContextPatch: papercuts.Some[any](map[string]any{"fix": map[string]any{"kind": "guard"}})},
		{ID: id, Type: papercuts.Some(papercuts.TypeBug)},
		{ID: id, Active: papercuts.Some(false)},
	}
	for i, call := range calls {
		first := e.update(t, call)
		if i < 4 && !first.Changed {
			t.Errorf("call %d: first call changed nothing", i)
		}
		before := e.get(t, id)
		again := e.update(t, call)
		after := e.get(t, id)
		if again.Changed || again.StateChange != nil {
			t.Errorf("call %d: repeat changed %v, state change %v", i, again.Changed, again.StateChange)
		}
		if !reflect.DeepEqual(again.Metadata, before.Metadata) {
			t.Errorf("call %d: repeat returned %+v, want the current metadata %+v", i, again.Metadata, before.Metadata)
		}
		if !after.Metadata.UpdatedAt.Equal(before.Metadata.UpdatedAt) {
			t.Errorf("call %d: updated_at %v -> %v", i, before.Metadata.UpdatedAt, after.Metadata.UpdatedAt)
		}
		if len(after.Addendums) != len(before.Addendums) {
			t.Errorf("call %d: addendums %d -> %d", i, len(before.Addendums), len(after.Addendums))
		}
	}
}

func TestUpdateReactivates(t *testing.T) {
	e := newEnv(t)
	target := e.report(t, "root")
	id := e.report(t, "dup")
	e.update(t, duplicateReq(id, target))
	if md := e.get(t, id).Metadata; md.DuplicateOf == nil || md.ResolvedAt == nil {
		t.Fatalf("setup: %+v", md)
	}
	res := e.update(t, reactivateReq(id))
	md := e.get(t, id).Metadata
	if !md.Active || md.Resolution != nil || md.ResolutionNote != nil || md.DuplicateOf != nil || md.ResolvedAt != nil {
		t.Errorf("metadata = %+v, want active with resolution, note, duplicate_of, and resolved_at cleared", md)
	}
	if !reflect.DeepEqual(res.Metadata, md) {
		t.Errorf("result %+v != stored %+v", res.Metadata, md)
	}
}

func TestContextPatchValidatedAfterMerge(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "big context")
	e.update(t, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](map[string]any{"a": strings.Repeat("x", 10000)})})
	before := e.get(t, id).Metadata

	_, err := e.svc.Update(ctx, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](map[string]any{"b": strings.Repeat("y", 10000)})})
	ve := asValidation(t, err)
	if ve.Field != "context_patch" || ve.Rule != papercuts.RuleSize || !strings.Contains(err.Error(), "16384 bytes") {
		t.Errorf("error = %v", err)
	}
	_, err = e.svc.Update(ctx, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any]([]any{"x"})})
	if ve := asValidation(t, err); ve.Rule != papercuts.RuleObject {
		t.Errorf("error = %v", err)
	}
	if after := e.get(t, id).Metadata; !reflect.DeepEqual(after, before) {
		t.Errorf("metadata changed: %+v -> %+v", before, after)
	}
}

// TestTransitionTableAgainstSchema replays every accepted row of the
// transition table against papercut_metadata, so no accepted transition can
// produce a row its CHECK constraints reject.
func TestTransitionTableAgainstSchema(t *testing.T) {
	e := newEnv(t)
	for _, tc := range transitionTable() {
		if tc.wantErr != "" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			ids := map[int64]int64{1: e.report(t, "subject"), 2: e.report(t, "target 2"), 3: e.report(t, "target 3")}
			cur, req := remapMetadata(tc.cur, ids), remapRequest(tc.req, ids)
			err := e.st.WriteTx(ctx, func(tx pgx.Tx) error {
				if _, err := e.st.UpdateMetadata(ctx, tx, cur); err != nil {
					t.Fatalf("store the current row: %v", err)
				}
				locked, err := e.st.LockMetadata(ctx, tx, cur.PapercutID)
				if err != nil {
					return err
				}
				tr, err := papercuts.ApplyUpdate(locked[0], req, tNow)
				if err != nil {
					t.Fatalf("ApplyUpdate: %v", err)
				}
				_, err = e.st.UpdateMetadata(ctx, tx, tr.Metadata)
				return err
			})
			if err != nil {
				t.Errorf("store the transition's row: %v", err)
			}
		})
	}
}

func remapID(p *int64, ids map[int64]int64) *int64 {
	if p == nil {
		return nil
	}
	return new(ids[*p])
}

func remapMetadata(md papercuts.Metadata, ids map[int64]int64) papercuts.Metadata {
	md.PapercutID = ids[md.PapercutID]
	md.DuplicateOf = remapID(md.DuplicateOf, ids)
	return md
}

func remapRequest(r papercuts.UpdateRequest, ids map[int64]int64) papercuts.UpdateRequest {
	r.ID = ids[r.ID]
	if r.DuplicateOf.HasValue() {
		r.DuplicateOf.Value = ids[r.DuplicateOf.Value]
	}
	return r
}

func TestStateChangeRecorded(t *testing.T) {
	e := newEnv(t)
	b, c := e.report(t, "B"), e.report(t, "C")
	a := e.report(t, "A")
	steps := []struct {
		name string
		req  papercuts.UpdateRequest
	}{
		{"resolve", duplicateReq(a, b)},
		{"change duplicate_of", papercuts.UpdateRequest{ID: a, DuplicateOf: papercuts.Some(c)}},
		{"change resolution", papercuts.UpdateRequest{ID: a, Resolution: papercuts.Some(papercuts.ResolutionWontFix), ResolutionNote: papercuts.Some("not worth it")}},
		{"reactivate", reactivateReq(a)},
	}
	for _, s := range steps {
		before := e.get(t, a)
		res := e.update(t, s.req)
		after := e.get(t, a)
		added := len(after.Addendums) - len(before.Addendums)
		if added != 1 {
			t.Fatalf("%s: %d new addendums, want 1", s.name, added)
		}
		checkStateChange(t, after.Addendums[0], before.Metadata, after.Metadata)
		if res.StateChange == nil || res.StateChange.ID != after.Addendums[0].ID {
			t.Errorf("%s: result state change %+v", s.name, res.StateChange)
		}
	}
	scs := e.addendums(t, a, papercuts.AddendumStateChange)
	if n := len(scs); n != 4 {
		t.Fatalf("%d state_change addendums, want 4", n)
	}

	// checkStateChange builds its expectation with StateChangeContext, so
	// pin the stored shape of the first change with literal values too.
	from, _ := scs[0].Context["from"].(map[string]any)
	to, _ := scs[0].Context["to"].(map[string]any)
	wantFrom := map[string]any{"active": true, "resolution": nil, "duplicate_of": nil, "resolved_at": nil, "resolution_note": nil}
	if !reflect.DeepEqual(from, wantFrom) {
		t.Errorf("first state_change from = %v, want %v", from, wantFrom)
	}
	if to["active"] != false || to["resolution"] != "duplicate" || to["duplicate_of"] != float64(b) {
		t.Errorf("first state_change to = %v, want active false, resolution duplicate, duplicate_of %d", to, b)
	}
	if at, ok := to["resolved_at"].(string); !ok || at == "" {
		t.Errorf("first state_change to.resolved_at = %v, want a timestamp", to["resolved_at"])
	}
}

func TestNonStateEditsKeepNoHistory(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "edits")
	e.resolve(t, id, papercuts.ResolutionFixed, "first note")
	for _, r := range []papercuts.UpdateRequest{
		{ID: id, Type: papercuts.Some(papercuts.TypeBug)},
		{ID: id, Severity: papercuts.Some(papercuts.SeverityLow)},
		{ID: id, ResolutionNote: papercuts.Some("second note")},
		{ID: id, ContextPatch: papercuts.Some[any](map[string]any{"github": map[string]any{"pr_url": "https://github.com/o/r/pull/3"}})},
	} {
		before := e.get(t, id)
		res := e.update(t, r)
		after := e.get(t, id)
		if !res.Changed || res.StateChange != nil {
			t.Errorf("%+v: changed %v state change %+v", r, res.Changed, res.StateChange)
		}
		if len(after.Addendums) != len(before.Addendums) {
			t.Errorf("%+v: addendums %d -> %d", r, len(before.Addendums), len(after.Addendums))
		}
		if !after.Metadata.UpdatedAt.After(before.Metadata.UpdatedAt) {
			t.Errorf("%+v: updated_at %v -> %v, want later", r, before.Metadata.UpdatedAt, after.Metadata.UpdatedAt)
		}
		if !after.Metadata.ResolvedAt.Equal(*before.Metadata.ResolvedAt) {
			t.Errorf("%+v: resolved_at changed", r)
		}
	}
	if md := e.get(t, id).Metadata; md.Type != papercuts.TypeBug {
		t.Errorf("type = %q after the edits, want bug", md.Type)
	}

	// A type edit on an active papercut keeps no history either (#88 AC1.4).
	active := e.report(t, "still open")
	before := e.get(t, active)
	res := e.update(t, papercuts.UpdateRequest{ID: active, Type: papercuts.Some(papercuts.TypeBug)})
	after := e.get(t, active)
	if !res.Changed || res.StateChange != nil || len(after.Addendums) != 0 {
		t.Errorf("type edit: changed %v, state change %+v, %d addendums; want true, none, 0", res.Changed, res.StateChange, len(after.Addendums))
	}
	if after.Metadata.Type != papercuts.TypeBug || !after.Metadata.UpdatedAt.After(before.Metadata.UpdatedAt) {
		t.Errorf("type edit: type %q, updated_at %v -> %v; want bug and later", after.Metadata.Type,
			before.Metadata.UpdatedAt, after.Metadata.UpdatedAt)
	}
}

// TestTypeSurvivesOtherWrites covers #88 AC1.5: an occurrence, an addendum,
// a resolve, and a reactivation leave a papercut's type unchanged.
func TestTypeSurvivesOtherWrites(t *testing.T) {
	e := newEnv(t)
	created, err := e.svc.Create(ctx, papercuts.Report{Title: "csv export drops a row", Description: "d", Type: papercuts.TypeBug}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := created.Record.Papercut.ID
	occurrence := func(reopen bool) func() error {
		return func() error {
			_, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: reopen})
			return err
		}
	}
	update := func(r papercuts.UpdateRequest) func() error {
		return func() error { _, err := e.svc.Update(ctx, r); return err }
	}
	addendum := func(k papercuts.AddendumKind) func() error {
		return func() error {
			_, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: k, Body: "more"})
			return err
		}
	}
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"create", func() error { return nil }},
		{"occurrence", occurrence(false)},
		{"note", addendum(papercuts.AddendumNote)},
		{"workaround", addendum(papercuts.AddendumWorkaround)},
		{"root_cause", addendum(papercuts.AddendumRootCause)},
		{"resolve", update(resolveReq(id, papercuts.ResolutionFixed, "patched"))},
		{"reactivate", update(reactivateReq(id))},
		{"resolve again", update(resolveReq(id, papercuts.ResolutionFixed, "patched"))},
		{"reopen", occurrence(true)},
	} {
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if typ := e.get(t, id).Metadata.Type; typ != papercuts.TypeBug {
			t.Errorf("type after %s = %q, want bug", step.name, typ)
		}
	}
}

func TestReactivationMovesFixLinks(t *testing.T) {
	links := map[string]any{
		"fix":    map[string]any{"kind": "test"},
		"github": map[string]any{"pr_url": "https://github.com/o/r/pull/2", "issue_url": "https://github.com/o/r/issues/1"},
	}
	wantCtx := map[string]any{"github": map[string]any{"issue_url": "https://github.com/o/r/issues/1"}}
	wantCleared := map[string]any{"fix": map[string]any{"kind": "test"}, "github": map[string]any{"pr_url": "https://github.com/o/r/pull/2"}}

	for _, path := range []string{"Update", "reopen"} {
		t.Run(path, func(t *testing.T) {
			e := newEnv(t)
			id := e.report(t, "fixed then regressed")
			r := resolveReq(id, papercuts.ResolutionFixed, "fixed in #2")
			r.ContextPatch = papercuts.Some[any](links)
			e.update(t, r)

			if path == "Update" {
				e.update(t, reactivateReq(id))
			} else if _, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: true}); err != nil {
				t.Fatal(err)
			}
			if got := e.get(t, id).Metadata.Context; !reflect.DeepEqual(got, wantCtx) {
				t.Errorf("metadata context = %v, want %v", got, wantCtx)
			}
			scs := e.addendums(t, id, papercuts.AddendumStateChange)
			if len(scs) != 2 {
				t.Fatalf("%d state_change addendums, want 2", len(scs))
			}
			sc := scs[1].Context
			if !reflect.DeepEqual(sc["cleared"], wantCleared) {
				t.Errorf("cleared = %v, want %v", sc["cleared"], wantCleared)
			}
			if from, _ := sc["from"].(map[string]any); from["resolution_note"] != "fixed in #2" {
				t.Errorf("from.resolution_note = %v", from["resolution_note"])
			}
			if to, _ := sc["to"].(map[string]any); contains(keys(to), "resolution_note") {
				t.Errorf("to holds the note: %v", to)
			}
		})
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestReactivateWithPatchKeepsNewLink(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "relinked")
	r := resolveReq(id, papercuts.ResolutionFixed, "fixed")
	r.ContextPatch = papercuts.Some[any](map[string]any{"github": map[string]any{"pr_url": "https://github.com/o/r/pull/1"}})
	e.update(t, r)

	call := reactivateReq(id)
	call.ContextPatch = papercuts.Some[any](map[string]any{"github": map[string]any{"pr_url": "https://github.com/o/r/pull/9"}})
	e.update(t, call)
	rec := e.get(t, id)
	if gh, _ := rec.Metadata.Context["github"].(map[string]any); gh["pr_url"] != "https://github.com/o/r/pull/9" {
		t.Errorf("metadata context = %v, want the new pr_url kept", rec.Metadata.Context)
	}
	if cl := rec.Addendums[0].Context["cleared"]; !reflect.DeepEqual(cl, map[string]any{"github": map[string]any{"pr_url": "https://github.com/o/r/pull/1"}}) {
		t.Errorf("cleared = %v", cl)
	}
	again := e.update(t, call)
	if again.Changed {
		t.Error("repeat changed the papercut")
	}
	if after := e.get(t, id); len(after.Addendums) != len(rec.Addendums) || !after.Metadata.UpdatedAt.Equal(rec.Metadata.UpdatedAt) {
		t.Errorf("repeat wrote: addendums %d -> %d", len(rec.Addendums), len(after.Addendums))
	}
}

func TestStateChangeExemptFromContextLimits(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "near the limit")
	r := resolveReq(id, papercuts.ResolutionFixed, strings.Repeat("n", papercuts.MaxResolutionNoteLen))
	r.ContextPatch = papercuts.Some[any](map[string]any{"fix": map[string]any{"kind": "code", "detail": strings.Repeat("d", 15000)}})
	e.update(t, r)

	res, err := e.svc.Update(ctx, reactivateReq(id))
	if err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	b, _ := json.Marshal(res.StateChange.Context)
	if len(b) <= papercuts.MaxContextBytes {
		t.Fatalf("setup: state_change context is %d bytes, want over %d", len(b), papercuts.MaxContextBytes)
	}
	var stored int
	if err := e.pool.QueryRow(ctx, "SELECT length(context::text) FROM addendums WHERE id = $1", res.StateChange.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored <= papercuts.MaxContextBytes {
		t.Errorf("stored context is %d bytes", stored)
	}
}

func TestResolutionNoteRedactedInHistory(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "secret note")
	e.resolve(t, id, papercuts.ResolutionFixed, "rotated "+ghToken)
	note := e.get(t, id).Metadata.ResolutionNote
	if note == nil || strings.Contains(*note, ghToken) || !strings.Contains(*note, "[REDACTED:github_token]") {
		t.Fatalf("stored note = %v", note)
	}
	e.update(t, reactivateReq(id))
	sc := e.get(t, id).Addendums[0]
	from, _ := sc.Context["from"].(map[string]any)
	if from["resolution_note"] != *note {
		t.Errorf("from.resolution_note = %v, want %q", from["resolution_note"], *note)
	}
	var raw string
	if err := e.pool.QueryRow(ctx, "SELECT string_agg(context::text, '') FROM addendums").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, ghToken) {
		t.Error("the token reached an addendum")
	}
}

func TestDuplicateOfActiveAndFixedTargets(t *testing.T) {
	e := newEnv(t)
	active, fixed := e.report(t, "active target"), e.report(t, "fixed target")
	e.resolve(t, fixed, papercuts.ResolutionFixed, "fixed")
	a, d := e.report(t, "dup of active"), e.report(t, "dup of fixed")
	e.update(t, duplicateReq(a, active))
	e.update(t, duplicateReq(d, fixed))
	if md := e.get(t, a).Metadata; md.DuplicateOf == nil || *md.DuplicateOf != active {
		t.Errorf("a: %+v", md)
	}
	if md := e.get(t, d).Metadata; md.DuplicateOf == nil || *md.DuplicateOf != fixed {
		t.Errorf("d: %+v", md)
	}
}

func TestDuplicateOfInvalidTargets(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "subject")
	_, err := e.svc.Update(ctx, duplicateReq(id, id))
	if se := asState(t, err); !strings.Contains(se.Error(), "cannot be a duplicate of itself") {
		t.Errorf("self: %v", err)
	}
	_, err = e.svc.Update(ctx, duplicateReq(id, 999999))
	if nf := asNotFound(t, err); nf.Field != "duplicate_of" || nf.ID != 999999 || !strings.Contains(err.Error(), "duplicate_of: papercut 999999 not found") {
		t.Errorf("missing: %v", err)
	}
	if rec := e.get(t, id); !rec.Metadata.Active || len(rec.Addendums) != 0 {
		t.Errorf("papercut changed: %+v", rec.Metadata)
	}
}

func TestDuplicateOfDuplicateNamesRoot(t *testing.T) {
	e := newEnv(t)
	c := e.report(t, "C")
	b := e.report(t, "B")
	a := e.report(t, "A")
	e.update(t, duplicateReq(b, c))
	_, err := e.svc.Update(ctx, duplicateReq(a, b))
	requireState(t, err)
	if !strings.Contains(err.Error(), "retry with duplicate_of: "+strconv.FormatInt(c, 10)) {
		t.Errorf("message %q does not name root %d", err, c)
	}
	if !e.get(t, a).Metadata.Active {
		t.Error("A changed")
	}
}

// TestDuplicateOfOwnDuplicateRejected: with A a duplicate of B, making B a
// duplicate of A would form a cycle, so the error names B as A's root.
func TestDuplicateOfOwnDuplicateRejected(t *testing.T) {
	e := newEnv(t)
	a, b := e.report(t, "A"), e.report(t, "B")
	e.update(t, duplicateReq(a, b))
	_, err := e.svc.Update(ctx, duplicateReq(b, a))
	se := asState(t, err)
	want := "papercut " + strconv.FormatInt(a, 10) + " is itself a duplicate, and its duplicate root is papercut " +
		strconv.FormatInt(b, 10) + " (this papercut)"
	if se.ID != b || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q (id %d), want it to contain %q (id %d)", err, se.ID, want, b)
	}
	if rec := e.get(t, b); !rec.Metadata.Active || len(rec.Addendums) != 0 {
		t.Errorf("B changed: %+v, %d addendums", rec.Metadata, len(rec.Addendums))
	}
}

func TestDuplicateRootFollowsChain(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.report(t, "A"), e.report(t, "B"), e.report(t, "C")
	e.update(t, duplicateReq(a, b))
	e.update(t, duplicateReq(b, c))

	root, err := e.svc.DuplicateRoot(ctx, a)
	if err != nil || root != c {
		t.Errorf("DuplicateRoot(A) = %d, %v, want C (%d)", root, err, c)
	}
	if root, err := e.svc.DuplicateRoot(ctx, c); err != nil || root != c {
		t.Errorf("DuplicateRoot(C) = %d, %v, want C itself", root, err)
	}
	res, err := e.svc.Get(ctx, papercuts.GetInput{IDs: []int64{a, b, c}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Records {
		switch r.Papercut.ID {
		case a, b:
			if r.DuplicateRoot == nil || *r.DuplicateRoot != c {
				t.Errorf("papercut %d: duplicate_root = %v, want %d", r.Papercut.ID, r.DuplicateRoot, c)
			}
		case c:
			if r.DuplicateRoot != nil {
				t.Errorf("C: duplicate_root = %d, want none", *r.DuplicateRoot)
			}
		}
	}
}
