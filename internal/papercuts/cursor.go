package papercuts

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math"
	"time"
)

// A browse cursor (docs/design/mvp.md § 7.3) is the URL-safe, unpadded
// base64 of a small JSON object: a version, the binding hash of the search
// that issued it, and the keyset (preferred, sort key, id) of the last row
// of its page. preferred is present only when context_prefer is set. limit is
// not bound, so a caller may change it between pages.

// cursorVersion is the version of the cursor format.
const cursorVersion = 1

// maxCursorLen bounds the cursor text decodeCursor reads; a real cursor is
// well under 200 characters.
const maxCursorLen = 512

// ErrCursorMismatch is the message of the error for a cursor reused with a
// different filter, context_prefer, or sort.
const ErrCursorMismatch = "cursor was issued for a different search; repeat the search without cursor"

type cursorData struct {
	V  int        `json:"v"`
	H  string     `json:"h"`
	P  *bool      `json:"p,omitempty"`
	T  *time.Time `json:"t,omitempty"`
	S  *Severity  `json:"s,omitempty"`
	N  *int       `json:"n,omitempty"`
	ID int64      `json:"id"`
}

// cursorBinding hashes everything a cursor is bound to: the normalized
// filter, context_prefer, and sort. Timestamps are normalized to UTC, and
// encoding/json writes object keys sorted, so equal searches hash equally. A
// field added later is omitted when unset, so cursors issued before it existed
// stay valid for the searches that do not use it.
func cursorBinding(f SearchFilter, prefer map[string]any, sort SearchSort) string {
	utc := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return &u
	}
	b, err := json.Marshal(struct {
		State         SearchState    `json:"state"`
		Type          *Type          `json:"type,omitempty"`
		Resolution    *Resolution    `json:"resolution"`
		ContextFilter map[string]any `json:"context_filter"`
		SeverityMin   *Severity      `json:"severity_min"`
		SeenSince     *time.Time     `json:"seen_since"`
		ResolvedSince *time.Time     `json:"resolved_since"`
		Prefer        map[string]any `json:"context_prefer"`
		Sort          SearchSort     `json:"sort"`
	}{f.State, f.Type, f.Resolution, f.ContextFilter, f.SeverityMin, utc(f.SeenSince), utc(f.ResolvedSince), prefer, sort})
	if err != nil {
		// The contexts were validated as JSON objects, so they marshal.
		panic("papercuts: cannot marshal a search binding: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// encodeCursor returns the cursor after k in a search with the given binding
// and sort; preferred says whether context_prefer is set.
func encodeCursor(binding string, sort SearchSort, preferred bool, k BrowseKey) string {
	d := cursorData{V: cursorVersion, H: binding, ID: k.ID}
	if preferred {
		d.P = &k.Preferred
	}
	switch sort {
	case SortOccurrences:
		d.N = &k.Count
	case SortSeverity:
		d.S, d.N = &k.Severity, &k.Count
	default:
		t := k.Time.UTC()
		d.T = &t
	}
	b, err := json.Marshal(d)
	if err != nil {
		panic("papercuts: cannot marshal a cursor: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeCursor decodes a cursor issued for the search with the given
// binding, sort, and preference. A cursor that does not decode, or whose
// keyset does not fit the sort, is a RuleCursor error; one issued for a
// different search is a RuleConflict error with the message
// ErrCursorMismatch.
func decodeCursor(s, binding string, sort SearchSort, preferred bool) (BrowseKey, error) {
	malformed := &ValidationError{Field: "cursor", Rule: RuleCursor}
	if len(s) > maxCursorLen {
		return BrowseKey{}, malformed
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return BrowseKey{}, malformed
	}
	var d cursorData
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil || dec.More() || d.V != cursorVersion || d.H == "" {
		return BrowseKey{}, malformed
	}
	if d.H != binding {
		return BrowseKey{}, conflict("cursor", ErrCursorMismatch)
	}
	if d.ID < 1 || (d.P != nil) != preferred {
		return BrowseKey{}, malformed
	}
	k := BrowseKey{ID: d.ID}
	if d.P != nil {
		k.Preferred = *d.P
	}
	switch sort {
	case SortOccurrences:
		if !validCount(d.N) || d.S != nil || d.T != nil {
			return BrowseKey{}, malformed
		}
		k.Count = *d.N
	case SortSeverity:
		if !validCount(d.N) || d.S == nil || d.S.Rank() == 0 || d.T != nil {
			return BrowseKey{}, malformed
		}
		k.Severity, k.Count = *d.S, *d.N
	default:
		if d.T == nil || d.N != nil || d.S != nil {
			return BrowseKey{}, malformed
		}
		k.Time = *d.T
	}
	return k, nil
}

// validCount reports whether a cursor's count is present and within
// occurrence_count's range: an INTEGER of at least 1.
func validCount(n *int) bool {
	return n != nil && *n >= 1 && *n <= math.MaxInt32
}

// browseKey returns a browse row's keyset under sort.
func browseKey(sort SearchSort, h BrowseHit) BrowseKey {
	k := BrowseKey{Preferred: h.Preferred, ID: h.ID}
	switch sort {
	case SortOccurrences:
		k.Count = h.OccurrenceCount
	case SortSeverity:
		k.Severity, k.Count = h.Severity, h.OccurrenceCount
	case SortCreated:
		k.Time = h.CreatedAt
	case SortResolved:
		if h.ResolvedAt != nil {
			k.Time = *h.ResolvedAt
		}
	default:
		k.Time = h.LastSeenAt
	}
	return k
}
