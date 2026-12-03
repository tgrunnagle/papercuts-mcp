package redact

import (
	"strings"
	"testing"
)

// TestQuoteIndexMatchesScan checks that quoteIndex.closingQuote returns what
// the scanning closingQuote returns, for every string up to 7 bytes over
// backslashes, both quotes, and a letter, every start its callers can use
// (not inside a run of backslashes), both quotes, and escape levels 0 to 4.
func TestQuoteIndexMatchesScan(t *testing.T) {
	const alphabet = `\"'x`
	const maxLen = 7
	var gen func(prefix string)
	checked := 0
	gen = func(s string) {
		var x quoteIndex
		for i := 0; i <= len(s); i++ {
			if i > 0 && s[i-1] == '\\' {
				continue
			}
			for _, q := range []byte{'"', '\''} {
				for nb := 0; nb <= 4; nb++ {
					want := closingQuote(s, i, q, nb)
					if got := x.closingQuote(s, i, q, nb); got != want {
						t.Fatalf("closingQuote(%q, %d, %q, %d): index %d, scan %d", s, i, q, nb, got, want)
					}
					checked++
				}
			}
		}
		if len(s) < maxLen {
			for _, c := range []byte(alphabet) {
				gen(s + string(c))
			}
		}
	}
	gen("")
	if checked == 0 {
		t.Fatal("nothing checked")
	}
}

// TestClosingQuoteEscapeLevels pins the closing rule for strings that end in
// a backslash at each escape level.
func TestClosingQuoteEscapeLevels(t *testing.T) {
	for _, c := range []struct {
		in   string // starts right after the opening quote
		nb   int
		want int // index where the closing sequence begins
	}{
		{`ab"`, 0, 2},
		{`a\"b"`, 0, 4},    // \" is an escaped quote inside
		{`C:\\"`, 0, 4},    // ends in a backslash
		{`ab\"`, 1, 2},     // escaped once
		{`a\\\"b\"`, 1, 6}, // \\\" is a quote inside
		{`C:\\\\\"`, 1, 6}, // ends in a backslash, escaped once
		{`C:` + strings.Repeat(`\`, 11) + `"`, 3, 10}, // twice escaped
	} {
		if got := closingQuote(c.in, 0, '"', c.nb); got != c.want {
			t.Errorf("closingQuote(%q, nb %d) = %d, want %d", c.in, c.nb, got, c.want)
		}
	}
}
