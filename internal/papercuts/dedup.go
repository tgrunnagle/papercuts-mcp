package papercuts

import (
	"cmp"
	"slices"
)

// MatchKind says which pool a duplicate-check candidate came from
// (docs/design/mvp.md § 7.4): an active papercut is a likely duplicate, and
// a recently fixed one a likely regression.
type MatchKind string

// Match kinds.
const (
	MatchDuplicate  MatchKind = "duplicate"
	MatchRegression MatchKind = "regression"
)

// Duplicate-check defaults (docs/design/mvp.md § 9): DEDUP_VECTOR_THRESHOLD,
// DEDUP_TRIGRAM_THRESHOLD, and DEDUP_REGRESSION_WINDOW_DAYS.
const (
	DefaultDedupVectorThreshold      = 0.85
	DefaultDedupTrigramThreshold     = 0.6
	DefaultDedupRegressionWindowDays = 90
)

// The floors of the two-of-three rule (docs/design/mvp.md § 7.4). They are
// fixed, not configurable (§ 9): a signal counts toward the rule only when
// the candidate ranks first in its pool on it and its score clears the
// floor.
const (
	// DedupVectorFloor is the least cosine similarity that counts.
	DedupVectorFloor = 0.70
	// DedupTrigramFloor is the least whole-title similarity() that counts.
	DedupTrigramFloor = 0.3
	// DedupSharedLexemesFloor is the least number of the new title's
	// lexemes, stop words removed, that the candidate must share for its
	// full-text rank to count.
	DedupSharedLexemesFloor = 2
)

// MaxDuplicateCandidates is the most candidates a possible_duplicates
// result holds (docs/design/mvp.md § 7.4).
const MaxDuplicateCandidates = 5

// DedupStopWords are the common English function words the full-text signal
// of the duplicate check ignores (docs/design/mvp.md § 7.4). The simple
// configuration (§ 2 D11) keeps every word, so without this list two titles
// would share "the" and "is" and clear the full-text floor on those alone.
// Entries are lexemes as the simple configuration produces them: lowercase,
// single words. Words that change a symptom's meaning in a title, such as
// "out" in "times out" or "up" in "set up", are deliberately left out.
var DedupStopWords = []string{
	"a", "about", "am", "an", "and", "are", "as", "at",
	"be", "been", "being", "but", "by",
	"can", "could",
	"did", "do", "does",
	"for", "from",
	"had", "has", "have", "he", "her", "his", "how",
	"i", "if", "in", "into", "is", "it", "its",
	"me", "my",
	"no", "nor", "not",
	"of", "on", "or", "our",
	"she", "should", "so",
	"than", "that", "the", "their", "them", "then", "there", "these", "they", "this", "those", "to",
	"was", "we", "were", "what", "when", "where", "which", "while", "who", "why", "will", "with", "would",
	"you", "your",
}

// DedupScore is one candidate's scores against a new report, as the
// duplicate check computes them exactly over its pool (docs/design/mvp.md
// § 7.4). Every score comes from the new report alone.
type DedupScore struct {
	ID int64
	// Kind is the candidate's pool: MatchDuplicate for the active pool,
	// MatchRegression for the recently fixed one.
	Kind MatchKind
	// Vector is the cosine similarity between the new report's embedding
	// and the candidate's, or nil when either has no vector from the
	// configured model; the signal is then absent for this candidate.
	Vector *float64
	// Trigram is similarity(title, new title), whole title against whole
	// title.
	Trigram float64
	// FullText is ts_rank_cd of the candidate's search_tsv against the new
	// title's lexemes combined with OR.
	FullText float64
	// SharedLexemes is how many of the new title's lexemes, stop words
	// removed, the candidate's search_tsv holds.
	SharedLexemes int
}

// DedupThresholds are the outright-match thresholds of the duplicate check:
// DEDUP_VECTOR_THRESHOLD and DEDUP_TRIGRAM_THRESHOLD.
type DedupThresholds struct {
	Vector  float64
	Trigram float64
}

// MatchDuplicates applies the duplicate-check rule (docs/design/mvp.md
// § 7.4) to every candidate of both pools and returns those that match, in
// result order: active-pool candidates first, then regression-pool ones,
// each by vector similarity descending (an absent vector last), then
// trigram similarity descending, then id descending.
//
// A candidate matches when its vector similarity reaches th.Vector, its
// trigram similarity reaches th.Trigram, or it ranks first in its pool on
// at least two signals whose scores clear their floors. Ranks are per pool;
// a zero or absent score has no rank, and candidates tied for the best score
// all rank first.
func MatchDuplicates(scores []DedupScore, th DedupThresholds) []DedupScore {
	type best struct{ vector, trigram, fullText float64 }
	bests := map[MatchKind]*best{}
	for _, s := range scores {
		b := bests[s.Kind]
		if b == nil {
			b = &best{}
			bests[s.Kind] = b
		}
		if s.Vector != nil {
			b.vector = max(b.vector, *s.Vector)
		}
		b.trigram = max(b.trigram, s.Trigram)
		b.fullText = max(b.fullText, s.FullText)
	}

	var out []DedupScore
	for _, s := range scores {
		vectorOutright := s.Vector != nil && *s.Vector >= th.Vector
		if vectorOutright || s.Trigram >= th.Trigram {
			out = append(out, s)
			continue
		}
		b := bests[s.Kind]
		counted := 0
		if s.Vector != nil && firstAndClears(*s.Vector, b.vector, *s.Vector >= DedupVectorFloor) {
			counted++
		}
		if firstAndClears(s.Trigram, b.trigram, s.Trigram >= DedupTrigramFloor) {
			counted++
		}
		if firstAndClears(s.FullText, b.fullText, s.SharedLexemes >= DedupSharedLexemesFloor) {
			counted++
		}
		if counted >= 2 {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, compareCandidates)
	return out
}

// firstAndClears reports whether a score ranks first (it is positive and
// equals the pool's best) and clears its floor.
func firstAndClears(score, best float64, clearsFloor bool) bool {
	return score > 0 && score == best && clearsFloor
}

// compareCandidates orders matched candidates for a possible_duplicates
// result (MatchDuplicates).
func compareCandidates(a, b DedupScore) int {
	if a.Kind != b.Kind {
		if a.Kind == MatchDuplicate {
			return -1
		}
		return 1
	}
	switch {
	case a.Vector != nil && b.Vector == nil:
		return -1
	case a.Vector == nil && b.Vector != nil:
		return 1
	case a.Vector != nil && *a.Vector != *b.Vector:
		return -cmp.Compare(*a.Vector, *b.Vector)
	}
	if c := -cmp.Compare(a.Trigram, b.Trigram); c != 0 {
		return c
	}
	return -cmp.Compare(a.ID, b.ID)
}
