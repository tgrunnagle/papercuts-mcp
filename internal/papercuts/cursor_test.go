package papercuts

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
)

// TestCursorBindingWithoutType: a search with no type hashes as it did before
// the type existed, so a cursor issued then still continues it.
func TestCursorBindingWithoutType(t *testing.T) {
	before := `{"state":"active","resolution":null,"context_filter":null,"severity_min":null,` +
		`"seen_since":null,"resolved_since":null,"context_prefer":null,"sort":"last_seen"}`
	sum := sha256.Sum256([]byte(before))
	want := base64.RawURLEncoding.EncodeToString(sum[:12])

	f := SearchFilter{State: SearchStateActive}
	if got := cursorBinding(f, nil, SortLastSeen); got != want {
		t.Errorf("binding without a type = %q, want %q", got, want)
	}
	typ := TypeBug
	f.Type = &typ
	if got := cursorBinding(f, nil, SortLastSeen); got == want {
		t.Error("binding with a type equals the one without")
	}
}
