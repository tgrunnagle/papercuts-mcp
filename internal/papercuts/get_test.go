package papercuts

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPlanGetDefaults(t *testing.T) {
	q, err := planGet(GetInput{IDs: []int64{3}})
	if err != nil {
		t.Fatal(err)
	}
	if q.AddendumLimit != DefaultAddendumLimit || q.AddendumKinds != nil || q.AddendumBefore != nil {
		t.Errorf("plan = %+v, want limit %d, every kind, no bound", q, DefaultAddendumLimit)
	}
}

func TestPlanGetRejects(t *testing.T) {
	ids := func(n int) []int64 {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(i + 1)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		in   GetInput
		want []string
	}{
		{"no ids", GetInput{}, []string{"ids", "1 to 20"}},
		{"21 ids", GetInput{IDs: ids(21)}, []string{"ids", "1 to 20", "got 21"}},
		{"one id over 200", GetInput{IDs: ids(1), AddendumLimit: new(201)}, []string{"addendum_limit", "0 to 200 with one id"}},
		{"two ids over 50", GetInput{IDs: ids(2), AddendumLimit: new(51)}, []string{"addendum_limit", "0 to 50 with several ids"}},
		{"negative limit", GetInput{IDs: ids(1), AddendumLimit: new(-1)}, []string{"addendum_limit"}},
		{"unknown kind", GetInput{IDs: ids(1), AddendumKinds: []string{"comment"}}, []string{"addendum_kinds", "state_change"}},
		{"before with two ids", GetInput{IDs: ids(2), AddendumBefore: new(int64(9))}, []string{"addendum_before", "one id"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := planGet(tc.in)
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v, want a *ValidationError", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("message %q does not contain %q", err.Error(), w)
				}
			}
		})
	}
}

func TestPlanGetAccepts(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   GetInput
	}{
		{"one id at 200", GetInput{IDs: []int64{1}, AddendumLimit: new(200)}},
		{"two ids at 50", GetInput{IDs: []int64{1, 2}, AddendumLimit: new(50)}},
		// A repeated id is one papercut, so the one-id cap and
		// addendum_before apply.
		{"repeated id at 200 with before", GetInput{IDs: []int64{1, 1}, AddendumLimit: new(200), AddendumBefore: new(int64(9))}},
		{"zero limit", GetInput{IDs: []int64{1}, AddendumLimit: new(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := planGet(tc.in); err != nil {
				t.Errorf("planGet: %v", err)
			}
		})
	}
	q, err := planGet(GetInput{IDs: []int64{1}, AddendumKinds: []string{"note", "workaround", "note"}})
	if err != nil || !slices.Equal(q.AddendumKinds, []AddendumKind{AddendumNote, AddendumWorkaround}) {
		t.Errorf("kinds = %v, %v; want [note workaround]", q.AddendumKinds, err)
	}
}

func TestNotFoundErrorNamesIDs(t *testing.T) {
	for _, tc := range []struct {
		err  *NotFoundError
		want string
	}{
		{&NotFoundError{Field: "id", ID: 4}, "papercut 4 not found; check the id"},
		{&NotFoundError{Field: "ids", IDs: []int64{4}}, "ids: papercut 4 not found; check the id"},
		{&NotFoundError{Field: "ids", IDs: []int64{4, 5}}, "ids: papercuts 4, 5 not found; check the ids"},
	} {
		if got := tc.err.Error(); !strings.HasPrefix(got, tc.want) {
			t.Errorf("Error() = %q, want prefix %q", got, tc.want)
		}
	}
}
