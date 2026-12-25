package papercuts_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// The transition table uses papercut 1 as the papercut being updated and 2
// and 3 as duplicate_of targets; TestTransitionTableAgainstSchema maps them
// to real ids.
var (
	tNow  = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	tThen = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
)

func fixContext() map[string]any {
	return map[string]any{
		"repo_name": "tgrunnagle/papercuts-mcp",
		"fix":       map[string]any{"kind": "test"},
		"github":    map[string]any{"issue_url": "https://github.com/o/r/issues/1", "pr_url": "https://github.com/o/r/pull/2"},
	}
}

func activeRow() papercuts.Metadata {
	return papercuts.Metadata{PapercutID: 1, Type: papercuts.TypeFriction, Severity: papercuts.SeverityMedium, Active: true, Context: fixContext()}
}

func resolvedRow(r papercuts.Resolution, dup *int64) papercuts.Metadata {
	return papercuts.Metadata{
		PapercutID: 1, Type: papercuts.TypeFriction, Severity: papercuts.SeverityMedium, Active: false,
		Resolution: &r, ResolutionNote: new("closed in #2"), DuplicateOf: dup, ResolvedAt: &tThen,
		Context: fixContext(),
	}
}

func req(f func(*papercuts.UpdateRequest)) papercuts.UpdateRequest {
	r := papercuts.UpdateRequest{ID: 1}
	f(&r)
	return r
}

// resolvedAt says what an accepted transition does to resolved_at.
type resolvedAt int

const (
	atKeep resolvedAt = iota // unchanged from the current row
	atNow                    // set to now
	atNil                    // cleared
)

// transitionCase is one row of the transition table. An accepted row has
// an empty wantErr; a rejected row names the error type and a substring of
// its message.
type transitionCase struct {
	name string
	cur  papercuts.Metadata
	req  papercuts.UpdateRequest

	// Rejected rows.
	wantErr     string
	wantErrType string // "validation" or "state"

	// Accepted rows.
	wantChanged     bool
	wantStateChange bool
	wantActive      bool
	wantResolution  papercuts.Resolution // "" for nil
	wantNote        string               // "" for nil
	wantDuplicateOf int64                // 0 for nil
	wantType        papercuts.Type       // "" for unchanged
	wantSeverity    papercuts.Severity   // "" for unchanged
	wantResolvedAt  resolvedAt
	wantContext     map[string]any // nil for unchanged
	wantCleared     map[string]any
}

func transitionTable() []transitionCase {
	two, three := int64(2), int64(3)
	tooLong := strings.Repeat("n", papercuts.MaxResolutionNoteLen+1)
	return []transitionCase{
		// Accepted.
		{
			name: "type only, omitted fields unchanged",
			cur:  activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Type = papercuts.Some(papercuts.TypeBug) }),
			wantChanged: true, wantActive: true, wantType: papercuts.TypeBug, wantResolvedAt: atNil,
		},
		{
			name: "same type is a no-op",
			cur:  activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Type = papercuts.Some(papercuts.TypeFriction) }),
			wantActive: true, wantResolvedAt: atNil,
		},
		{
			name: "type on an inactive papercut",
			cur:  resolvedRow(papercuts.ResolutionFixed, nil), req: req(func(r *papercuts.UpdateRequest) { r.Type = papercuts.Some(papercuts.TypeBug) }),
			wantChanged: true, wantType: papercuts.TypeBug, wantResolution: papercuts.ResolutionFixed, wantNote: "closed in #2",
		},
		{
			name: "severity only, omitted fields unchanged",
			cur:  activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Severity = papercuts.Some(papercuts.SeverityHigh) }),
			wantChanged: true, wantActive: true, wantSeverity: papercuts.SeverityHigh, wantResolvedAt: atNil,
		},
		{
			name: "same severity is a no-op",
			cur:  activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Severity = papercuts.Some(papercuts.SeverityMedium) }),
			wantActive: true, wantResolvedAt: atNil,
		},
		{
			name: "active: true on an active papercut is a no-op",
			cur:  activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Active = papercuts.Some(true) }),
			wantActive: true, wantResolvedAt: atNil,
		},
		{
			name: "resolve as fixed",
			cur:  activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
				r.ResolutionNote = papercuts.Some("fixed by adding a guard")
			}),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionFixed,
			wantNote: "fixed by adding a guard", wantResolvedAt: atNow,
		},
		{
			name: "resolve as duplicate",
			cur:  activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionDuplicate)
				r.ResolutionNote = papercuts.Some("same as 2")
				r.DuplicateOf = papercuts.Some(two)
			}),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionDuplicate,
			wantNote: "same as 2", wantDuplicateOf: 2, wantResolvedAt: atNow,
		},
		{
			name: "resolve with a context patch",
			cur:  activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionWontFix)
				r.ResolutionNote = papercuts.Some("accepted")
				r.ContextPatch = papercuts.Some[any](map[string]any{"fix": nil})
			}),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionWontFix,
			wantNote: "accepted", wantResolvedAt: atNow,
			wantContext: map[string]any{
				"repo_name": "tgrunnagle/papercuts-mcp",
				"github":    map[string]any{"issue_url": "https://github.com/o/r/issues/1", "pr_url": "https://github.com/o/r/pull/2"},
			},
		},
		{
			name:           "active: false alone on an inactive papercut is a no-op",
			cur:            resolvedRow(papercuts.ResolutionFixed, nil),
			req:            req(func(r *papercuts.UpdateRequest) { r.Active = papercuts.Some(false) }),
			wantResolution: papercuts.ResolutionFixed, wantNote: "closed in #2", wantResolvedAt: atKeep,
		},
		{
			name:        "change resolution on an inactive papercut resets resolved_at",
			cur:         resolvedRow(papercuts.ResolutionWontFix, nil),
			req:         req(func(r *papercuts.UpdateRequest) { r.Resolution = papercuts.Some(papercuts.ResolutionFixed) }),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionFixed,
			wantNote: "closed in #2", wantResolvedAt: atNow,
		},
		{
			name: "same resolution on an inactive papercut is a no-op",
			cur:  resolvedRow(papercuts.ResolutionFixed, nil),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
			}),
			wantResolution: papercuts.ResolutionFixed, wantNote: "closed in #2", wantResolvedAt: atKeep,
		},
		{
			name:        "note only on an inactive papercut keeps resolved_at",
			cur:         resolvedRow(papercuts.ResolutionFixed, nil),
			req:         req(func(r *papercuts.UpdateRequest) { r.ResolutionNote = papercuts.Some("better note") }),
			wantChanged: true, wantResolution: papercuts.ResolutionFixed, wantNote: "better note", wantResolvedAt: atKeep,
		},
		{
			name:        "duplicate_of only on a duplicate keeps resolved_at",
			cur:         resolvedRow(papercuts.ResolutionDuplicate, &two),
			req:         req(func(r *papercuts.UpdateRequest) { r.DuplicateOf = papercuts.Some(three) }),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionDuplicate,
			wantNote: "closed in #2", wantDuplicateOf: 3, wantResolvedAt: atKeep,
		},
		{
			name:        "duplicate to wont_fix clears duplicate_of",
			cur:         resolvedRow(papercuts.ResolutionDuplicate, &two),
			req:         req(func(r *papercuts.UpdateRequest) { r.Resolution = papercuts.Some(papercuts.ResolutionWontFix) }),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionWontFix,
			wantNote: "closed in #2", wantResolvedAt: atNow,
		},
		{
			name: "fixed to duplicate with duplicate_of",
			cur:  resolvedRow(papercuts.ResolutionFixed, nil),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Resolution = papercuts.Some(papercuts.ResolutionDuplicate)
				r.DuplicateOf = papercuts.Some(two)
			}),
			wantChanged: true, wantStateChange: true, wantResolution: papercuts.ResolutionDuplicate,
			wantNote: "closed in #2", wantDuplicateOf: 2, wantResolvedAt: atNow,
		},
		{
			name:        "reactivate clears the resolution and moves fix links to cleared",
			cur:         resolvedRow(papercuts.ResolutionDuplicate, &two),
			req:         req(func(r *papercuts.UpdateRequest) { r.Active = papercuts.Some(true) }),
			wantChanged: true, wantStateChange: true, wantActive: true, wantResolvedAt: atNil,
			wantContext: map[string]any{
				"repo_name": "tgrunnagle/papercuts-mcp",
				"github":    map[string]any{"issue_url": "https://github.com/o/r/issues/1"},
			},
			wantCleared: map[string]any{
				"fix":    map[string]any{"kind": "test"},
				"github": map[string]any{"pr_url": "https://github.com/o/r/pull/2"},
			},
		},
		{
			name: "active: true with a context_patch keeps the new pr_url",
			cur:  resolvedRow(papercuts.ResolutionFixed, nil),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(true)
				r.ContextPatch = papercuts.Some[any](map[string]any{"github": map[string]any{"pr_url": "https://github.com/o/r/pull/9"}})
			}),
			wantChanged: true, wantStateChange: true, wantActive: true, wantResolvedAt: atNil,
			wantContext: map[string]any{
				"repo_name": "tgrunnagle/papercuts-mcp",
				"github":    map[string]any{"issue_url": "https://github.com/o/r/issues/1", "pr_url": "https://github.com/o/r/pull/9"},
			},
			wantCleared: map[string]any{
				"fix":    map[string]any{"kind": "test"},
				"github": map[string]any{"pr_url": "https://github.com/o/r/pull/2"},
			},
		},
		{
			name: "context_patch on an active papercut",
			cur:  activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.ContextPatch = papercuts.Some[any](map[string]any{"fix": nil, "github": map[string]any{"pr_url": nil}, "paths": []any{"a"}})
			}),
			wantChanged: true, wantActive: true, wantResolvedAt: atNil,
			wantContext: map[string]any{
				"repo_name": "tgrunnagle/papercuts-mcp",
				"github":    map[string]any{"issue_url": "https://github.com/o/r/issues/1"},
				"paths":     []any{"a"},
			},
		},
		{
			name:       "empty context_patch is a no-op",
			cur:        activeRow(),
			req:        req(func(r *papercuts.UpdateRequest) { r.ContextPatch = papercuts.Some[any](map[string]any{}) }),
			wantActive: true, wantResolvedAt: atNil,
		},

		// Rejected: nulls and empty calls (AC2.1).
		{name: "no field", cur: activeRow(), req: req(func(*papercuts.UpdateRequest) {}), wantErrType: "validation", wantErr: "sets no field"},
		{name: "null type", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Type = papercuts.Null[papercuts.Type]() }), wantErrType: "validation", wantErr: "type: must not be null"},
		{name: "null severity", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Severity = papercuts.Null[papercuts.Severity]() }), wantErrType: "validation", wantErr: "severity: must not be null"},
		{name: "null active", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Active = papercuts.Null[bool]() }), wantErrType: "validation", wantErr: "active: must not be null"},
		{name: "null resolution", cur: resolvedRow(papercuts.ResolutionFixed, nil), req: req(func(r *papercuts.UpdateRequest) { r.Resolution = papercuts.Null[papercuts.Resolution]() }), wantErrType: "validation", wantErr: "resolution: must not be null"},
		{name: "null resolution_note", cur: resolvedRow(papercuts.ResolutionFixed, nil), req: req(func(r *papercuts.UpdateRequest) { r.ResolutionNote = papercuts.Null[string]() }), wantErrType: "validation", wantErr: "resolution_note: must not be null"},
		{name: "null duplicate_of", cur: resolvedRow(papercuts.ResolutionDuplicate, &two), req: req(func(r *papercuts.UpdateRequest) { r.DuplicateOf = papercuts.Null[int64]() }), wantErrType: "validation", wantErr: "duplicate_of: must not be null"},
		{name: "null context_patch", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.ContextPatch = papercuts.Null[any]() }), wantErrType: "validation", wantErr: "context_patch: must not be null"},

		// Rejected: values.
		{name: "unknown type", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Type = papercuts.Some(papercuts.Type("chore")) }), wantErrType: "validation", wantErr: "type: is not an allowed value; allowed values: friction, bug"},
		{name: "empty type", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Type = papercuts.Some(papercuts.Type("")) }), wantErrType: "validation", wantErr: "type: is not an allowed value"},
		{name: "unknown severity", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Severity = papercuts.Some(papercuts.Severity("urgent")) }), wantErrType: "validation", wantErr: "allowed values: low, medium, high"},
		{name: "empty severity", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Severity = papercuts.Some(papercuts.Severity("")) }), wantErrType: "validation", wantErr: "severity: is not an allowed value"},
		{name: "unknown resolution", cur: resolvedRow(papercuts.ResolutionFixed, nil), req: req(func(r *papercuts.UpdateRequest) { r.Resolution = papercuts.Some(papercuts.Resolution("done")) }), wantErrType: "validation", wantErr: "resolution: is not an allowed value"},
		{name: "note too long", cur: resolvedRow(papercuts.ResolutionFixed, nil), req: req(func(r *papercuts.UpdateRequest) { r.ResolutionNote = papercuts.Some(tooLong) }), wantErrType: "validation", wantErr: "resolution_note: is too long"},
		{name: "blank note on an inactive papercut", cur: resolvedRow(papercuts.ResolutionFixed, nil), req: req(func(r *papercuts.UpdateRequest) { r.ResolutionNote = papercuts.Some("   ") }), wantErrType: "validation", wantErr: "resolution_note: is required"},
		{
			name: "empty note when resolving", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
				r.ResolutionNote = papercuts.Some("")
			}),
			wantErrType: "validation", wantErr: "resolution_note: is required",
		},
		{
			name: "whitespace note when resolving", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
				r.ResolutionNote = papercuts.Some(" \n\t ")
			}),
			wantErrType: "validation", wantErr: "resolution_note: is required",
		},
		{name: "context_patch not an object", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.ContextPatch = papercuts.Some[any]([]any{"a"}) }), wantErrType: "validation", wantErr: "context_patch: must be a JSON object"},
		{name: "context_patch a string", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.ContextPatch = papercuts.Some[any]("x") }), wantErrType: "validation", wantErr: "context_patch: must be a JSON object"},
		{name: "merged context breaks the key rule", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.ContextPatch = papercuts.Some[any](map[string]any{"a.b": "x"}) }), wantErrType: "validation", wantErr: "key must match"},
		{
			name: "merged context too deep", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.ContextPatch = papercuts.Some[any](map[string]any{"fix": map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": map[string]any{"e": "x"}}}}}})
			}),
			wantErrType: "validation", wantErr: "nests objects too deeply",
		},

		// Rejected: state rules.
		{
			name: "resolve without a note (AC2.2)", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
			}),
			wantErrType: "state", wantErr: "needs both resolution and resolution_note",
		},
		{
			name: "resolve without a resolution (AC2.2)", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.ResolutionNote = papercuts.Some("n")
			}),
			wantErrType: "state", wantErr: "needs both resolution and resolution_note",
		},
		{
			name: "active: false alone on an active papercut (AC2.2)", cur: activeRow(),
			req:         req(func(r *papercuts.UpdateRequest) { r.Active = papercuts.Some(false) }),
			wantErrType: "state", wantErr: "needs both resolution and resolution_note",
		},
		{name: "resolution on an active papercut (AC2.3)", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.Resolution = papercuts.Some(papercuts.ResolutionFixed) }), wantErrType: "state", wantErr: "pass active: false"},
		{name: "resolution_note on an active papercut (AC2.3)", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.ResolutionNote = papercuts.Some("n") }), wantErrType: "state", wantErr: "pass active: false"},
		{name: "duplicate_of on an active papercut (AC2.3)", cur: activeRow(), req: req(func(r *papercuts.UpdateRequest) { r.DuplicateOf = papercuts.Some(two) }), wantErrType: "state", wantErr: "pass active: false"},
		{
			name: "active: true with resolution (AC2.3)", cur: resolvedRow(papercuts.ResolutionFixed, nil),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(true)
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
			}),
			wantErrType: "state", wantErr: "active: true cannot be combined",
		},
		{
			name: "active: true with resolution_note on an active papercut (AC2.3)", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(true)
				r.ResolutionNote = papercuts.Some("n")
			}),
			wantErrType: "state", wantErr: "active: true cannot be combined",
		},
		{
			name: "duplicate_of alone on a fixed papercut (AC2.6)", cur: resolvedRow(papercuts.ResolutionFixed, nil),
			req:         req(func(r *papercuts.UpdateRequest) { r.DuplicateOf = papercuts.Some(two) }),
			wantErrType: "state", wantErr: "duplicate_of requires resolution: duplicate",
		},
		{
			name: "duplicate_of with a non-duplicate resolution (AC2.6)", cur: resolvedRow(papercuts.ResolutionDuplicate, &two),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Resolution = papercuts.Some(papercuts.ResolutionFixed)
				r.DuplicateOf = papercuts.Some(three)
			}),
			wantErrType: "state", wantErr: "duplicate_of requires resolution: duplicate",
		},
		{
			name: "resolve as duplicate without duplicate_of (AC2.6)", cur: activeRow(),
			req: req(func(r *papercuts.UpdateRequest) {
				r.Active = papercuts.Some(false)
				r.Resolution = papercuts.Some(papercuts.ResolutionDuplicate)
				r.ResolutionNote = papercuts.Some("n")
			}),
			wantErrType: "state", wantErr: "resolution: duplicate requires duplicate_of",
		},
		{
			name: "fixed to duplicate without duplicate_of (AC2.6)", cur: resolvedRow(papercuts.ResolutionFixed, nil),
			req:         req(func(r *papercuts.UpdateRequest) { r.Resolution = papercuts.Some(papercuts.ResolutionDuplicate) }),
			wantErrType: "state", wantErr: "resolution: duplicate requires duplicate_of",
		},
		{
			name: "duplicate of itself", cur: resolvedRow(papercuts.ResolutionDuplicate, &two),
			req:         req(func(r *papercuts.UpdateRequest) { r.DuplicateOf = papercuts.Some(int64(1)) }),
			wantErrType: "state", wantErr: "cannot be a duplicate of itself",
		},
	}
}

// TestUpdateTransitions covers AC2.1 to AC2.6 and the reactivation removal.
// Every accepted row is also repeated on its own result, which must be a
// no-op (AC2.7).
func TestUpdateTransitions(t *testing.T) {
	for _, tc := range transitionTable() {
		t.Run(tc.name, func(t *testing.T) {
			curBefore, _ := json.Marshal(tc.cur)
			got, err := papercuts.ApplyUpdate(tc.cur, tc.req, tNow)
			if after, _ := json.Marshal(tc.cur); string(after) != string(curBefore) {
				t.Errorf("ApplyUpdate modified the current row: %s -> %s", curBefore, after)
			}
			if tc.wantErr != "" {
				checkErr(t, err, tc.wantErrType, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("ApplyUpdate: %v", err)
			}
			checkTransition(t, tc, got)

			again, err := papercuts.ApplyUpdate(got.Metadata, tc.req, tNow.Add(time.Hour))
			if err != nil {
				t.Fatalf("repeat: %v", err)
			}
			if again.Changed || again.StateChange || !reflect.DeepEqual(again.Metadata, got.Metadata) {
				t.Errorf("repeat is not a no-op: %+v", again)
			}
		})
	}
}

func checkErr(t *testing.T, err error, typ, msg string) {
	t.Helper()
	var ve *papercuts.ValidationError
	var se *papercuts.StateError
	switch typ {
	case "validation":
		if !errors.As(err, &ve) {
			t.Fatalf("error = %v (%T), want a *ValidationError", err, err)
		}
	case "state":
		if !errors.As(err, &se) {
			t.Fatalf("error = %v (%T), want a *StateError", err, err)
		}
	default:
		t.Fatalf("bad wantErrType %q", typ)
	}
	if !strings.Contains(err.Error(), msg) {
		t.Errorf("error = %q, want it to contain %q", err, msg)
	}
}

func checkTransition(t *testing.T, tc transitionCase, got papercuts.Transition) {
	t.Helper()
	md := got.Metadata
	if got.Changed != tc.wantChanged || got.StateChange != tc.wantStateChange {
		t.Errorf("changed %v state change %v, want %v %v", got.Changed, got.StateChange, tc.wantChanged, tc.wantStateChange)
	}
	if !tc.wantChanged && !reflect.DeepEqual(md, tc.cur) {
		t.Errorf("no-op returned %+v, want the current row %+v", md, tc.cur)
	}
	if md.Active != tc.wantActive {
		t.Errorf("active = %v, want %v", md.Active, tc.wantActive)
	}
	if res := deref(md.Resolution); res != tc.wantResolution {
		t.Errorf("resolution = %q, want %q", res, tc.wantResolution)
	}
	if note := deref(md.ResolutionNote); note != tc.wantNote {
		t.Errorf("resolution_note = %q, want %q", note, tc.wantNote)
	}
	if dup := deref(md.DuplicateOf); dup != tc.wantDuplicateOf {
		t.Errorf("duplicate_of = %d, want %d", dup, tc.wantDuplicateOf)
	}
	wantType := tc.cur.Type
	if tc.wantType != "" {
		wantType = tc.wantType
	}
	if md.Type != wantType {
		t.Errorf("type = %q, want %q", md.Type, wantType)
	}
	wantSev := tc.cur.Severity
	if tc.wantSeverity != "" {
		wantSev = tc.wantSeverity
	}
	if md.Severity != wantSev {
		t.Errorf("severity = %q, want %q", md.Severity, wantSev)
	}
	switch tc.wantResolvedAt {
	case atKeep:
		if md.ResolvedAt == nil || tc.cur.ResolvedAt == nil || !md.ResolvedAt.Equal(*tc.cur.ResolvedAt) {
			t.Errorf("resolved_at = %v, want kept at %v", md.ResolvedAt, tc.cur.ResolvedAt)
		}
	case atNow:
		if md.ResolvedAt == nil || !md.ResolvedAt.Equal(tNow) {
			t.Errorf("resolved_at = %v, want now", md.ResolvedAt)
		}
	case atNil:
		if md.ResolvedAt != nil {
			t.Errorf("resolved_at = %v, want nil", md.ResolvedAt)
		}
	}
	wantCtx := tc.cur.Context
	if tc.wantContext != nil {
		wantCtx = tc.wantContext
	}
	if !reflect.DeepEqual(md.Context, wantCtx) {
		t.Errorf("context = %v, want %v", md.Context, wantCtx)
	}
	if !reflect.DeepEqual(got.Cleared, tc.wantCleared) {
		t.Errorf("cleared = %v, want %v", got.Cleared, tc.wantCleared)
	}
	if !reflect.DeepEqual(md.UpdatedAt, tc.cur.UpdatedAt) {
		t.Errorf("updated_at changed: %v", md.UpdatedAt)
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func TestContextMergePatch(t *testing.T) {
	target := map[string]any{
		"keep":   "k",
		"drop":   "d",
		"obj":    map[string]any{"a": 1.0, "b": 2.0},
		"arr":    []any{"x", "y"},
		"scalar": "s",
		"to_obj": "was a string",
	}
	patch := map[string]any{
		"drop":    nil,
		"obj":     map[string]any{"b": nil, "c": 3.0},
		"arr":     []any{"z"},
		"scalar":  map[string]any{"now": "an object"},
		"to_obj":  map[string]any{"x": nil, "y": true},
		"new":     false,
		"missing": nil,
	}
	want := map[string]any{
		"keep":   "k",
		"obj":    map[string]any{"a": 1.0, "c": 3.0},
		"arr":    []any{"z"},
		"scalar": map[string]any{"now": "an object"},
		"to_obj": map[string]any{"y": true},
		"new":    false,
	}
	targetJSON, _ := json.Marshal(target)
	patchJSON, _ := json.Marshal(patch)
	got := papercuts.MergePatch(target, patch)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MergePatch = %v, want %v", got, want)
	}
	if after, _ := json.Marshal(target); string(after) != string(targetJSON) {
		t.Errorf("target modified: %s", after)
	}
	if after, _ := json.Marshal(patch); string(after) != string(patchJSON) {
		t.Errorf("patch modified: %s", after)
	}
	if got := papercuts.MergePatch(nil, map[string]any{"a": map[string]any{"b": nil, "c": "x"}}); !reflect.DeepEqual(got, map[string]any{"a": map[string]any{"c": "x"}}) {
		t.Errorf("MergePatch onto nil = %v", got)
	}
}

func TestRemoveFixLinks(t *testing.T) {
	rest, cleared := papercuts.RemoveFixLinks(map[string]any{"fix": "x", "github": map[string]any{"pr_url": "p"}})
	if !reflect.DeepEqual(rest, map[string]any{}) {
		t.Errorf("rest = %v, want the emptied github object dropped", rest)
	}
	if !reflect.DeepEqual(cleared, map[string]any{"fix": "x", "github": map[string]any{"pr_url": "p"}}) {
		t.Errorf("cleared = %v", cleared)
	}
	in := map[string]any{"github": map[string]any{"issue_url": "i"}, "github_pr_url": "kept"}
	rest, cleared = papercuts.RemoveFixLinks(in)
	if !reflect.DeepEqual(rest, in) || cleared != nil {
		t.Errorf("nothing to remove: rest %v cleared %v", rest, cleared)
	}
}

func TestStateChangeContext(t *testing.T) {
	from := resolvedRow(papercuts.ResolutionDuplicate, new(int64(2)))
	to := activeRow()
	got := papercuts.StateChangeContext(from, to, map[string]any{"fix": "x"})
	want := map[string]any{
		"from": map[string]any{
			"active": false, "resolution": "duplicate", "duplicate_of": int64(2),
			"resolved_at": "2026-11-01T09:00:00Z", "resolution_note": "closed in #2",
		},
		"to":      map[string]any{"active": true, "resolution": nil, "duplicate_of": nil, "resolved_at": nil},
		"cleared": map[string]any{"fix": "x"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("StateChangeContext = %#v, want %#v", got, want)
	}
	if _, ok := papercuts.StateChangeContext(to, from, nil)["cleared"]; ok {
		t.Error("cleared present with nothing cleared")
	}
}

func TestFieldDecodesOmittedNullAndValue(t *testing.T) {
	var r papercuts.UpdateRequest
	err := json.Unmarshal([]byte(`{"id": 7, "type": "bug", "severity": "high", "active": null, "duplicate_of": 3,
		"context_patch": {"github": {"pr_url": null}}}`), &r)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != 7 || r.Type != papercuts.Some(papercuts.TypeBug) || r.Severity != papercuts.Some(papercuts.SeverityHigh) || r.Active != papercuts.Null[bool]() ||
		r.DuplicateOf != papercuts.Some(int64(3)) {
		t.Errorf("decoded %+v", r)
	}
	if r.Resolution.Set || r.ResolutionNote.Set {
		t.Errorf("omitted fields set: %+v %+v", r.Resolution, r.ResolutionNote)
	}
	if !r.ContextPatch.HasValue() || !reflect.DeepEqual(r.ContextPatch.Value, map[string]any{"github": map[string]any{"pr_url": nil}}) {
		t.Errorf("context_patch = %+v", r.ContextPatch)
	}
	var arr papercuts.UpdateRequest
	if err := json.Unmarshal([]byte(`{"context_patch": [1]}`), &arr); err != nil || !arr.ContextPatch.HasValue() {
		t.Fatalf("array patch: %v %+v", err, arr.ContextPatch)
	}
	if err := papercuts.CheckUpdateRequest(arr); err == nil || !strings.Contains(err.Error(), "must be a JSON object") {
		t.Errorf("array patch error = %v", err)
	}
}
