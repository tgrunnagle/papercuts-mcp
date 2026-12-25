package papercuts

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// Field is one input of an update. It tells an omitted field, an explicit
// JSON null, and a value apart, which Go's zero values cannot
// (docs/design/mvp.md § 4.5: an omitted field is unchanged, and null is
// rejected). The zero Field is omitted. Decoding a JSON object into a struct
// of Fields with encoding/json sets Set for every key present, so the tool
// layer can pass a decoded call through.
type Field[T any] struct {
	// Set is true when the field was present, as a value or as null.
	Set bool
	// Null is true when the field was an explicit null.
	Null bool
	// Value is the value when Set and not Null.
	Value T
}

// Some returns a Field holding v.
func Some[T any](v T) Field[T] { return Field[T]{Set: true, Value: v} }

// Null returns a Field holding an explicit null.
func Null[T any]() Field[T] { return Field[T]{Set: true, Null: true} }

// HasValue reports whether the field holds a value (set and not null).
func (f Field[T]) HasValue() bool { return f.Set && !f.Null }

// UnmarshalJSON records that the field was present; null sets Null.
// encoding/json calls it for a JSON null too.
func (f *Field[T]) UnmarshalJSON(b []byte) error {
	*f = Field[T]{Set: true}
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		f.Null = true
		return nil
	}
	return json.Unmarshal(b, &f.Value)
}

// UpdateRequest is a papercuts_update call (docs/design/mvp.md § 4.5, § 8.3).
type UpdateRequest struct {
	ID             int64             `json:"id"`
	Type           Field[Type]       `json:"type"`
	Severity       Field[Severity]   `json:"severity"`
	Active         Field[bool]       `json:"active"`
	Resolution     Field[Resolution] `json:"resolution"`
	ResolutionNote Field[string]     `json:"resolution_note"`
	DuplicateOf    Field[int64]      `json:"duplicate_of"`
	ContextPatch   Field[any]        `json:"context_patch"`
}

// Transition is the outcome of applying an update to a locked metadata row.
type Transition struct {
	// Metadata is the row to write. UpdatedAt is the current row's; the store
	// sets it on write.
	Metadata Metadata
	// Changed is false when the call changes nothing (a no-op): nothing is
	// written and Metadata equals the current row.
	Changed bool
	// StateChange is true when active, resolution, or duplicate_of changes,
	// so a state_change addendum must be appended.
	StateChange bool
	// Cleared holds the metadata context keys a reactivation removed, or nil.
	Cleared map[string]any
}

// ApplyUpdate applies req to the locked metadata row cur and returns the new
// row, or the error the agent sees (docs/design/mvp.md § 4.5, "Update
// semantics" and "State rules"). It is pure: req's resolution_note and
// context_patch must already be redacted, and now is the time a resolution
// takes effect. It does not check the duplicate_of target, which needs the
// target's locked row; the service does that when duplicate_of changes.
func ApplyUpdate(cur Metadata, req UpdateRequest, now time.Time) (Transition, error) {
	if err := CheckUpdateRequest(req); err != nil {
		return Transition{}, err
	}
	active, err := nextActive(cur, req)
	if err != nil {
		return Transition{}, err
	}
	next := cur
	if req.Type.Set {
		next.Type = req.Type.Value
	}
	if req.Severity.Set {
		next.Severity = req.Severity.Value
	}
	cleared, err := applyActive(&next, cur, req, active, now)
	if err != nil {
		return Transition{}, err
	}
	if err := applyDuplicateOf(&next, req); err != nil {
		return Transition{}, err
	}
	if next.Context, err = mergeContext(next.Context, req.ContextPatch); err != nil {
		return Transition{}, err
	}

	t := Transition{Metadata: next, Cleared: cleared}
	t.StateChange = IsStateChange(cur, next)
	t.Changed = t.StateChange || next.Type != cur.Type || next.Severity != cur.Severity ||
		!equalPtr(next.ResolutionNote, cur.ResolutionNote) || !equalTime(next.ResolvedAt, cur.ResolvedAt) ||
		!sameJSON(next.Context, cur.Context)
	if !t.Changed {
		return Transition{Metadata: cur}, nil
	}
	return t, nil
}

// nextActive returns the active value the update leads to, after rejecting
// the combinations the state rules forbid: a papercut as its own duplicate,
// reactivating with resolution fields, and resolution fields on a papercut
// that stays active.
func nextActive(cur Metadata, req UpdateRequest) (bool, error) {
	id := cur.PapercutID
	if req.DuplicateOf.Set && req.DuplicateOf.Value == id {
		return false, &StateError{ID: id, Message: "papercut " + itoa(id) +
			" cannot be a duplicate of itself; pass the id of a different papercut as duplicate_of"}
	}
	resolving := req.Resolution.Set || req.ResolutionNote.Set || req.DuplicateOf.Set
	active := cur.Active
	if req.Active.Set {
		active = req.Active.Value
	}
	if req.Active.Set && req.Active.Value && resolving {
		return false, &StateError{ID: id, Message: "active: true cannot be combined with resolution, " +
			"resolution_note, or duplicate_of, because reactivating clears them; omit them to reactivate, " +
			"or pass active: false with them to resolve"}
	}
	if active && resolving {
		return false, &StateError{ID: id, Message: "papercut " + itoa(id) + " is active; resolution, " +
			"resolution_note, and duplicate_of are accepted only when resolving it: pass active: false with them"}
	}
	return active, nil
}

// applyActive applies the move to active on next: resolve, edit an inactive
// papercut's resolution and note, or reactivate. A reactivation also removes
// the fix links from next's context and returns them as cleared.
func applyActive(next *Metadata, cur Metadata, req UpdateRequest, active bool, now time.Time) (cleared map[string]any, err error) {
	switch {
	case !active && cur.Active: // resolve
		if !req.Resolution.Set || !req.ResolutionNote.Set {
			return nil, &StateError{ID: cur.PapercutID, Message: "resolving papercut " + itoa(cur.PapercutID) +
				" needs both resolution and resolution_note; pass them with active: false"}
		}
		next.Active = false
		next.Resolution = new(req.Resolution.Value)
		next.ResolutionNote = new(req.ResolutionNote.Value)
		next.ResolvedAt = new(now)
	case !active: // edit an inactive papercut
		if req.Resolution.Set && (cur.Resolution == nil || *cur.Resolution != req.Resolution.Value) {
			next.Resolution = new(req.Resolution.Value)
			next.ResolvedAt = new(now)
		}
		if req.ResolutionNote.Set {
			next.ResolutionNote = new(req.ResolutionNote.Value)
		}
	case !cur.Active: // reactivate
		next.Active = true
		next.Resolution, next.ResolutionNote, next.DuplicateOf, next.ResolvedAt = nil, nil, nil, nil
		next.Context, cleared = RemoveFixLinks(next.Context)
	}
	return cleared, nil
}

// applyDuplicateOf applies the duplicate_of rules to an inactive next:
// resolution duplicate needs a duplicate_of, and any other resolution has
// none. An active next has no resolution and is left alone.
func applyDuplicateOf(next *Metadata, req UpdateRequest) error {
	if next.Active {
		return nil
	}
	// An inactive row always has a resolution: resolving sets one, and the
	// schema's CHECK (active = (resolution IS NULL)) holds for a stored row.
	if *next.Resolution != ResolutionDuplicate {
		if req.DuplicateOf.Set {
			return &StateError{ID: next.PapercutID, Message: "duplicate_of requires resolution: duplicate; " +
				"pass resolution: duplicate with it, or omit duplicate_of"}
		}
		next.DuplicateOf = nil
		return nil
	}
	if req.DuplicateOf.Set {
		next.DuplicateOf = new(req.DuplicateOf.Value)
	}
	if next.DuplicateOf == nil {
		return &StateError{ID: next.PapercutID, Message: "resolution: duplicate requires duplicate_of: " +
			"pass the id of the papercut this one duplicates"}
	}
	return nil
}

// mergeContext applies a set context_patch to the metadata context meta and
// checks the result against the context rules, reporting a violation under
// context_patch. An omitted patch returns meta unchanged.
func mergeContext(meta map[string]any, patch Field[any]) (map[string]any, error) {
	if !patch.Set {
		return meta, nil
	}
	merged := MergePatch(meta, patch.Value.(map[string]any))
	if err := ValidateContext(merged); err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			e := *ve
			e.Field = "context_patch"
			e.Detail = joinDetail(e.Detail, "checked on the metadata context after the merge")
			return nil, &e
		}
		return nil, err
	}
	return merged, nil
}

// CheckUpdateRequest runs the checks on an update that need no metadata
// row: no explicit null, at least one field set, type, severity, and resolution
// values, the resolution_note (on the redacted note), and a context_patch
// that is a JSON object. ApplyUpdate runs it too.
func CheckUpdateRequest(req UpdateRequest) error {
	fields := []struct {
		name      string
		set, null bool
	}{
		{"type", req.Type.Set, req.Type.Null},
		{"severity", req.Severity.Set, req.Severity.Null},
		{"active", req.Active.Set, req.Active.Null},
		{"resolution", req.Resolution.Set, req.Resolution.Null},
		{"resolution_note", req.ResolutionNote.Set, req.ResolutionNote.Null},
		{"duplicate_of", req.DuplicateOf.Set, req.DuplicateOf.Null},
		{"context_patch", req.ContextPatch.Set, req.ContextPatch.Null},
	}
	set := false
	for _, f := range fields {
		if f.null {
			return &ValidationError{Field: f.name, Rule: RuleNull}
		}
		set = set || f.set
	}
	if !set {
		return &ValidationError{Field: "update", Rule: RuleNoField}
	}
	if req.Type.Set {
		// parseEnum, not ParseType: an empty type is not an omitted one here.
		if _, err := parseEnum("type", string(req.Type.Value), Types); err != nil {
			return err
		}
	}
	if req.Severity.Set && req.Severity.Value == "" {
		return enumError("severity", "", Severities)
	}
	if req.Severity.Set {
		if _, err := ParseSeverity(string(req.Severity.Value)); err != nil {
			return err
		}
	}
	if req.Resolution.Set {
		if _, err := ParseResolution(string(req.Resolution.Value)); err != nil {
			return err
		}
	}
	if req.ResolutionNote.Set {
		// A note is accepted only on a papercut that is or becomes inactive,
		// where it is the required reason (docs/design/mvp.md § 4.5, D6), so
		// it must not be blank.
		if err := checkText("resolution_note", req.ResolutionNote.Value, true, 1, MaxResolutionNoteLen); err != nil {
			return err
		}
	}
	if req.ContextPatch.Set {
		if patch, ok := req.ContextPatch.Value.(map[string]any); !ok || patch == nil {
			return &ValidationError{Field: "context_patch", Rule: RuleObject,
				Detail: "got " + jsonKind(req.ContextPatch.Value)}
		}
	}
	return nil
}

// IsStateChange reports whether a and b differ in active, resolution, or
// duplicate_of: the changes a state_change addendum records.
func IsStateChange(a, b Metadata) bool {
	return a.Active != b.Active || !equalPtr(a.Resolution, b.Resolution) || !equalPtr(a.DuplicateOf, b.DuplicateOf)
}

// MergePatch applies an RFC 7396 JSON merge patch to target and returns the
// result: a null deletes a key, objects merge, and arrays and scalars
// replace. Neither argument is modified.
func MergePatch(target, patch map[string]any) map[string]any {
	out := make(map[string]any, len(target)+len(patch))
	for k, v := range target {
		out[k] = v
	}
	for k, v := range patch {
		switch pv := v.(type) {
		case nil:
			delete(out, k)
		case map[string]any:
			base, _ := out[k].(map[string]any)
			out[k] = MergePatch(base, pv)
		default:
			out[k] = v
		}
	}
	return out
}

// RemoveFixLinks returns metadata context without the keys a reactivation
// removes (docs/design/mvp.md § 4.5, "State rules"): fix, and github.pr_url,
// since they describe a fix that didn't hold. github.issue_url and every
// other key are kept; a github object left empty is dropped. cleared holds
// what was removed, in the same shape, or nil. meta is not modified.
func RemoveFixLinks(meta map[string]any) (rest, cleared map[string]any) {
	rest = make(map[string]any, len(meta))
	for k, v := range meta {
		rest[k] = v
	}
	cleared = map[string]any{}
	if v, ok := rest["fix"]; ok {
		cleared["fix"] = v
		delete(rest, "fix")
	}
	if gh, ok := rest["github"].(map[string]any); ok {
		if v, ok := gh["pr_url"]; ok {
			cleared["github"] = map[string]any{"pr_url": v}
			kept := make(map[string]any, len(gh))
			for k, e := range gh {
				if k != "pr_url" {
					kept[k] = e
				}
			}
			if len(kept) == 0 {
				delete(rest, "github")
			} else {
				rest["github"] = kept
			}
		}
	}
	if len(cleared) == 0 {
		cleared = nil
	}
	return rest, cleared
}

// StateChangeContext builds the context of the state_change addendum for a
// change from one metadata row to another (docs/design/mvp.md § 4.2):
// {"from": {…}, "to": {…}, "cleared": {…}?}. from and to hold active,
// resolution, duplicate_of, and resolved_at (null when unset); from also
// holds the resolution_note the change replaced or cleared. resolved_at is
// an RFC 3339 timestamp in UTC.
func StateChangeContext(from, to Metadata, cleared map[string]any) map[string]any {
	f := stateFields(from)
	f["resolution_note"] = ptrValue(from.ResolutionNote)
	out := map[string]any{"from": f, "to": stateFields(to)}
	if len(cleared) > 0 {
		out["cleared"] = cleared
	}
	return out
}

func stateFields(md Metadata) map[string]any {
	m := map[string]any{
		"active":       md.Active,
		"resolution":   nil,
		"duplicate_of": ptrValue(md.DuplicateOf),
		"resolved_at":  nil,
	}
	if md.Resolution != nil {
		m["resolution"] = string(*md.Resolution)
	}
	if md.ResolvedAt != nil {
		m["resolved_at"] = md.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	return m
}

func ptrValue[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// sameJSON compares two contexts by their JSON encoding, which sorts keys,
// so a value decoded from the database equals the same value from a patch.
// A nil and an empty object are the same context.
func sameJSON(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

func joinDetail(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
