package search

import (
	"math"
	"reflect"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

const eps = 1e-9

func list(m papercuts.MatchReason, ids ...int64) RankedList { return RankedList{Match: m, IDs: ids} }

func byID(rs []Fused) map[int64]Fused {
	out := map[int64]Fused{}
	for _, r := range rs {
		out[r.ID] = r
	}
	return out
}

func TestFuseScores(t *testing.T) {
	// Id 7 ranks first in all three lists.
	got := byID(Fuse([]RankedList{
		list(papercuts.MatchFullText, 7, 1),
		list(papercuts.MatchTrigram, 7),
		list(papercuts.MatchVector, 7, 2),
	}, nil))
	if want := 1.0/61 + 1.0/61 + 1.0/61; math.Abs(got[7].Score-want) > eps {
		t.Errorf("first in all three: score = %.12f, want %.12f", got[7].Score, want)
	}
	if want := []papercuts.MatchReason{"fulltext", "trigram", "vector"}; !reflect.DeepEqual(got[7].Match, want) {
		t.Errorf("first in all three: match = %v, want %v", got[7].Match, want)
	}

	// The worked example: A (1) is rank 2 in full-text and rank 3 in vector;
	// B (2) is rank 1 in full-text only.
	const a, b = 1, 2
	got = byID(Fuse([]RankedList{
		list(papercuts.MatchFullText, b, a),
		list(papercuts.MatchVector, 10, 11, a),
	}, nil))
	if want := 1.0/62 + 1.0/63; math.Abs(got[a].Score-want) > eps {
		t.Errorf("A: score = %.12f, want %.12f", got[a].Score, want)
	}
	if want := 1.0 / 61; math.Abs(got[b].Score-want) > eps {
		t.Errorf("B: score = %.12f, want %.12f", got[b].Score, want)
	}
	if want := []papercuts.MatchReason{"fulltext"}; !reflect.DeepEqual(got[b].Match, want) {
		t.Errorf("B: match = %v, want %v", got[b].Match, want)
	}
}

func TestFuseContextPreferBoost(t *testing.T) {
	const a, b = 1, 2
	got := Fuse([]RankedList{
		list(papercuts.MatchFullText, b, a),
		list(papercuts.MatchVector, 10, 11, a),
	}, map[int64]bool{b: true})
	m := byID(got)
	if want := 1.0 / 61 * 1.25; math.Abs(m[b].Score-want) > eps {
		t.Errorf("B: score = %.12f, want %.12f (0.02049)", m[b].Score, want)
	}
	if want := []papercuts.MatchReason{"fulltext", "context"}; !reflect.DeepEqual(m[b].Match, want) {
		t.Errorf("B: match = %v, want %v", m[b].Match, want)
	}
	if want := 1.0/62 + 1.0/63; math.Abs(m[a].Score-want) > eps {
		t.Errorf("A is not preferred: score = %.12f, want %.12f", m[a].Score, want)
	}
	if got[0].ID != a || got[1].ID != b {
		t.Errorf("order = %v, want A (%d) then B (%d)", got, a, b)
	}
}

func TestFusePreferredOutsideListsIsNotAdded(t *testing.T) {
	got := Fuse([]RankedList{list(papercuts.MatchTrigram, 3)}, map[int64]bool{3: true, 99: true})
	if len(got) != 1 || got[0].ID != 3 {
		t.Fatalf("got %v, want only id 3", got)
	}
	if want := []papercuts.MatchReason{"trigram", "context"}; !reflect.DeepEqual(got[0].Match, want) {
		t.Errorf("match = %v, want %v", got[0].Match, want)
	}
}

func TestFuseTiesOrderByIDDesc(t *testing.T) {
	// 4 and 9 each rank first in one list, so their scores are equal.
	got := Fuse([]RankedList{
		list(papercuts.MatchFullText, 4),
		list(papercuts.MatchTrigram, 9),
		list(papercuts.MatchVector),
	}, nil)
	if len(got) != 2 || got[0].ID != 9 || got[1].ID != 4 {
		t.Errorf("got %v, want 9 then 4", got)
	}
}

func TestFuseRepeatedIDCountsOnce(t *testing.T) {
	got := Fuse([]RankedList{list(papercuts.MatchFullText, 5, 5)}, nil)
	if len(got) != 1 || math.Abs(got[0].Score-1.0/61) > eps {
		t.Errorf("got %v, want one result scored 1/61", got)
	}
	if got := Fuse(nil, nil); len(got) != 0 {
		t.Errorf("no lists: got %v, want none", got)
	}
}
