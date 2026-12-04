//go:build integration

package store_test

import (
	"strings"
	"testing"
)

// TestDuplicateRootStopsOnCycle: the service never lets a duplicate_of cycle
// form, so one is inserted with raw SQL; the walk must end with an error
// rather than run forever.
func TestDuplicateRootStopsOnCycle(t *testing.T) {
	s, pool := newStore(t)
	a := create(t, s, "A", nil).Papercut.ID
	b := create(t, s, "B", nil).Papercut.ID
	for _, pair := range [][2]int64{{a, b}, {b, a}} {
		exec(t, pool, `UPDATE papercut_metadata
			SET active = false, resolution = 'duplicate', resolution_note = 'n', resolved_at = now(), duplicate_of = $2
			WHERE papercut_id = $1`, pair[0], pair[1])
	}
	_, _, err := s.DuplicateRoot(ctx, a)
	if err == nil || !strings.Contains(err.Error(), "does not reach a root within") {
		t.Errorf("DuplicateRoot on a cycle: error = %v, want the chain-bound error", err)
	}
}
