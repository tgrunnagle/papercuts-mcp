package search

import (
	"cmp"
	"slices"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// RRFK is the reciprocal rank fusion constant k in score(d) = Σ 1/(k +
// rank_i(d)) (docs/design/mvp.md § 7.2).
const RRFK = 60

// PreferBoost multiplies the fused score of a result that matches
// context_prefer (docs/design/mvp.md § 7.2).
const PreferBoost = 1.25

// RankedList is one retrieval list's result: papercut ids in rank order,
// best first, under the match reason the list stands for.
type RankedList struct {
	Match papercuts.MatchReason
	IDs   []int64
}

// Fused is one fused result.
type Fused struct {
	ID    int64
	Score float64
	// Match names the lists that returned the id, in the order of
	// papercuts.MatchReasons, plus MatchContext when it is preferred.
	Match []papercuts.MatchReason
}

// Fuse combines lists with reciprocal rank fusion (docs/design/mvp.md
// § 7.2). Ranks are 1-based, so an id ranked first in a list adds
// 1/(RRFK+1). An id that appears more than once in one list counts at its
// best rank. An id in preferred has its fused score multiplied by
// PreferBoost and MatchContext added to its match reasons; preferred never
// adds an id that no list returned. Results are ordered by score
// descending, then id descending. Fuse is pure.
func Fuse(lists []RankedList, preferred map[int64]bool) []Fused {
	byID := map[int64]*Fused{}
	var order []int64
	for _, l := range lists {
		seen := map[int64]bool{}
		for i, id := range l.IDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			f := byID[id]
			if f == nil {
				f = &Fused{ID: id}
				byID[id] = f
				order = append(order, id)
			}
			f.Score += 1 / float64(RRFK+i+1)
			if !slices.Contains(f.Match, l.Match) {
				f.Match = append(f.Match, l.Match)
			}
		}
	}
	out := make([]Fused, 0, len(order))
	for _, id := range order {
		f := byID[id]
		if preferred[id] {
			f.Score *= PreferBoost
			f.Match = append(f.Match, papercuts.MatchContext)
		}
		slices.SortFunc(f.Match, func(a, b papercuts.MatchReason) int {
			return cmp.Compare(slices.Index(papercuts.MatchReasons, a), slices.Index(papercuts.MatchReasons, b))
		})
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b Fused) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b.ID, a.ID))
	})
	return out
}
