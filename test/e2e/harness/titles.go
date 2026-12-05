package harness

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// A report a test expects to come back created without confirm_new must stay
// clear of the duplicate check's title rules (docs/design/mvp.md § 7.4)
// against every papercut in either pool. These helpers let a test check that
// before it reports, so a failure names the wording rather than the server.

// The limits a report expected to be created stays within against each
// papercut in either pool: the most non-stop title words it may share with
// the papercut's text, one under the full-text floor's two, and the trigram
// similarity its title stays under, the title rule's floor.
const (
	MaxSharedTitleWords = 1
	TrigramFloor        = 0.3
)

// TitleRulesClear returns an error unless a report titled title stays clear
// of the duplicate check's title rules against a papercut with the title
// otherTitle and the full text otherText (title, description, workaround,
// and addendum bodies): it shares at most MaxSharedTitleWords non-stop words
// with otherText, and its trigram similarity to otherTitle is under
// TrigramFloor. With embeddings off, such a report is created without
// confirm_new.
func TitleRulesClear(title, otherTitle, otherText string) error {
	if shared := SharedTitleWords(title, otherText); len(shared) > MaxSharedTitleWords {
		return fmt.Errorf("%q shares %v with papercut %q; a report expected to be created shares at most %d non-stop word",
			title, shared, otherTitle, MaxSharedTitleWords)
	}
	if sim := TitleSimilarity(title, otherTitle); sim >= TrigramFloor {
		return fmt.Errorf("%q has trigram similarity %.3f to %q; a report expected to be created stays under %.1f",
			title, sim, otherTitle, TrigramFloor)
	}
	return nil
}

// Words returns the lowercase runs of letters and digits in s, in order.
func Words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !isWordRune(r) })
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// lexemes returns Words(s) and, as PostgreSQL's simple text search parser
// does, each hyphenated compound whole as well: "built-in" gives "built-in",
// "built", and "in".
func lexemes(s string) []string {
	out := Words(s)
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !isWordRune(r) && r != '-' }) {
		parts := strings.FieldsFunc(f, func(r rune) bool { return r == '-' })
		if len(parts) > 1 {
			out = append(out, strings.Join(parts, "-"))
		}
	}
	return out
}

// SharedTitleWords returns the words of title, other than the duplicate
// check's stop words (papercuts.DedupStopWords), that also occur in text,
// each once, counting each hyphenated compound whole as well as its parts.
// With text a candidate's full text, it is an upper bound on the title
// lexemes the check's full-text floor counts in the candidate's search_tsv.
func SharedTitleWords(title, text string) []string {
	in := lexemes(text)
	var out []string
	for _, w := range lexemes(title) {
		if slices.Contains(papercuts.DedupStopWords, w) || slices.Contains(out, w) {
			continue
		}
		if slices.Contains(in, w) {
			out = append(out, w)
		}
	}
	return out
}

// TitleSimilarity returns pg_trgm's similarity(a, b): the trigrams the two
// strings share over the trigrams either has. Each word, a run of letters and
// digits, is lowercased and padded with two spaces before and one after
// before it is cut into trigrams, as pg_trgm does.
func TitleSimilarity(a, b string) float64 {
	ta, tb := trigrams(a), trigrams(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	common := 0
	for g := range ta {
		if tb[g] {
			common++
		}
	}
	return float64(common) / float64(len(ta)+len(tb)-common)
}

// trigrams returns the set of pg_trgm trigrams of s.
func trigrams(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range Words(s) {
		r := []rune("  " + w + " ")
		for i := 0; i+3 <= len(r); i++ {
			set[string(r[i:i+3])] = true
		}
	}
	return set
}
