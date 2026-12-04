package search

import (
	"strings"
	"unicode"
)

// StripNegation removes every '-' that begins a token outside a quoted
// phrase, so "go test -race hangs" becomes "go test race hangs" and
// "--no-verify" becomes "no-verify" (docs/design/mvp.md § 7.1).
// websearch_to_tsquery reads a leading '-' as NOT, which would exclude every
// papercut that mentions the flag the agent searched for; agents cannot
// negate a term in v1. A dash begins a token when the character before it is
// not a letter or digit, so a hyphen inside a word, as in "no-verify", is
// kept. Quoted phrases and OR keep their meaning.
func StripNegation(q string) string {
	var b strings.Builder
	b.Grow(len(q))
	inQuote := false
	prevWord := false
	for _, r := range q {
		switch {
		case r == '"':
			inQuote = !inQuote
		case r == '-' && !inQuote && !prevWord:
			// Dropped; prevWord stays false, so a run of dashes goes too.
			continue
		}
		b.WriteRune(r)
		prevWord = unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return b.String()
}
