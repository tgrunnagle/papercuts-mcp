package harness

import (
	"slices"
	"strings"
	"unicode"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// A report a test expects to come back created without confirm_new must stay
// clear of the duplicate check's title rules (docs/design/mvp.md § 7.4)
// against every papercut in either pool. These helpers let a test check that
// before it reports, so a failure names the wording rather than the server.

// Words returns the lowercase runs of letters and digits in s, in order.
func Words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// SharedTitleWords returns the words of title, other than the duplicate
// check's stop words (papercuts.DedupStopWords), that also occur in text,
// each once. With text a candidate's full text, it is an upper bound on the
// title lexemes the check's full-text floor counts in the candidate's
// search_tsv.
func SharedTitleWords(title, text string) []string {
	in := Words(text)
	var out []string
	for _, w := range Words(title) {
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
