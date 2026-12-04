package papercuts_test

import (
	"slices"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

var defaultThresholds = papercuts.DedupThresholds{
	Vector:  papercuts.DefaultDedupVectorThreshold,
	Trigram: papercuts.DefaultDedupTrigramThreshold,
}

func vec(v float64) *float64 { return &v }

func matchedIDs(scores []papercuts.DedupScore, th papercuts.DedupThresholds) []int64 {
	var ids []int64
	for _, s := range papercuts.MatchDuplicates(scores, th) {
		ids = append(ids, s.ID)
	}
	return ids
}

// TestDedupRuleWorkedExamples covers AC1.1: each row of the issue's worked
// table, a one-row active pool holding "go test hangs when Docker is not
// running", gives the table's result.
func TestDedupRuleWorkedExamples(t *testing.T) {
	for _, tc := range []struct {
		name  string
		score papercuts.DedupScore
		match bool
	}{
		{
			name:  "pnpm install fails behind corporate proxy",
			score: papercuts.DedupScore{Vector: vec(0.41), Trigram: 0.04},
			match: false,
		},
		{
			name:  "Docker build cache is ignored in CI",
			score: papercuts.DedupScore{Vector: vec(0.72), Trigram: 0.12, FullText: 0.1, SharedLexemes: 1},
			match: false,
		},
		{
			name:  "go test hangs if Docker daemon is stopped (embedder down)",
			score: papercuts.DedupScore{Trigram: 0.5, FullText: 0.4, SharedLexemes: 4},
			match: true,
		},
		{
			name:  "any title, vector 0.86",
			score: papercuts.DedupScore{Vector: vec(0.86)},
			match: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.score.ID, tc.score.Kind = 1, papercuts.MatchDuplicate
			got := len(papercuts.MatchDuplicates([]papercuts.DedupScore{tc.score}, defaultThresholds)) == 1
			if got != tc.match {
				t.Errorf("match = %v, want %v", got, tc.match)
			}
		})
	}
}

// TestDedupOutrightThresholds covers AC1.2: below both outright thresholds,
// a candidate that ranks first on neither signal does not match; at either
// threshold it does.
func TestDedupOutrightThresholds(t *testing.T) {
	// A second candidate outscores the first on every signal, so the first
	// ranks first on none, and the two-of-three rule cannot fire for it.
	top := papercuts.DedupScore{ID: 2, Kind: papercuts.MatchDuplicate, Vector: vec(0.849), Trigram: 0.599}
	for _, tc := range []struct {
		name    string
		vector  float64
		trigram float64
		match   bool
	}{
		{"below both", 0.84, 0.59, false},
		{"vector at threshold", 0.85, 0.59, true},
		{"trigram at threshold", 0.84, 0.6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := papercuts.DedupScore{ID: 1, Kind: papercuts.MatchDuplicate, Vector: vec(tc.vector), Trigram: tc.trigram}
			th := defaultThresholds
			got := slices.Contains(matchedIDs([]papercuts.DedupScore{c, top}, th), 1)
			if got != tc.match {
				t.Errorf("match = %v, want %v", got, tc.match)
			}
		})
	}
}

// TestDedupRanksAndFloors: the two-of-three rule counts a signal only when
// the candidate ranks first in its own pool on it and clears its floor;
// ties rank first, and a zero score has no rank.
func TestDedupRanksAndFloors(t *testing.T) {
	dup, reg := papercuts.MatchDuplicate, papercuts.MatchRegression
	for _, tc := range []struct {
		name   string
		scores []papercuts.DedupScore
		want   []int64
	}{
		{
			name: "second on trigram does not count",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Trigram: 0.4, FullText: 0.5, SharedLexemes: 3},
				{ID: 2, Kind: dup, Trigram: 0.45, FullText: 0.1, SharedLexemes: 1},
			},
			want: nil,
		},
		{
			name: "ties both rank first",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Trigram: 0.4, FullText: 0.5, SharedLexemes: 2},
				{ID: 2, Kind: dup, Trigram: 0.4, FullText: 0.5, SharedLexemes: 2},
			},
			want: []int64{2, 1},
		},
		{
			name: "ranks are per pool",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Trigram: 0.55, FullText: 0.9, SharedLexemes: 5},
				{ID: 2, Kind: reg, Trigram: 0.35, FullText: 0.2, SharedLexemes: 2},
			},
			want: []int64{1, 2},
		},
		{
			name: "full-text first below the shared-lexeme floor",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Trigram: 0.4, FullText: 0.5, SharedLexemes: 1},
			},
			want: nil,
		},
		{
			name: "vector first below its floor",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Vector: vec(0.69), Trigram: 0.4},
			},
			want: nil,
		},
		{
			name: "vector and trigram counted",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Vector: vec(0.70), Trigram: 0.3},
			},
			want: []int64{1},
		},
		{
			name: "zero scores have no rank",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, SharedLexemes: 3},
			},
			want: nil,
		},
		{
			// Trigram counts; full-text would be the second signal only if
			// a zero score ranked first.
			name: "a zero score is the only thing stopping a match",
			scores: []papercuts.DedupScore{
				{ID: 1, Kind: dup, Trigram: 0.4, FullText: 0, SharedLexemes: 3},
			},
			want: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchedIDs(tc.scores, defaultThresholds); !slices.Equal(got, tc.want) {
				t.Errorf("matched = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDedupCandidateOrder: active candidates first, then regression ones,
// each by vector descending (absent last), trigram descending, id
// descending.
func TestDedupCandidateOrder(t *testing.T) {
	dup, reg := papercuts.MatchDuplicate, papercuts.MatchRegression
	scores := []papercuts.DedupScore{
		{ID: 1, Kind: reg, Vector: vec(0.99), Trigram: 0.9},
		{ID: 2, Kind: dup, Trigram: 0.9},
		{ID: 3, Kind: dup, Vector: vec(0.9), Trigram: 0.7},
		{ID: 4, Kind: dup, Vector: vec(0.9), Trigram: 0.8},
		{ID: 5, Kind: dup, Trigram: 0.9},
		{ID: 6, Kind: dup, Vector: vec(0.95), Trigram: 0.1},
		{ID: 7, Kind: reg, Trigram: 0.7},
	}
	want := []int64{6, 4, 3, 5, 2, 1, 7}
	if got := matchedIDs(scores, defaultThresholds); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// TestDedupStopWords: the issue's named function words are in the list, and
// every entry is a lowercase single word.
func TestDedupStopWords(t *testing.T) {
	for _, w := range []string{"the", "is", "when", "not", "a", "an", "in", "on", "to", "of", "if", "and", "or", "with", "for"} {
		if !slices.Contains(papercuts.DedupStopWords, w) {
			t.Errorf("stop words lack %q", w)
		}
	}
	for _, w := range papercuts.DedupStopWords {
		for _, r := range w {
			if r < 'a' || r > 'z' {
				t.Errorf("stop word %q is not a lowercase word", w)
				break
			}
		}
	}
}
