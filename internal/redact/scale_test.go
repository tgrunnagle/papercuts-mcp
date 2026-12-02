package redact

import (
	"strings"
	"testing"
	"time"
)

// nearMisses are fragments that start to match a rule and then fail, or that
// make a rule search ahead: unclosed and mismatched-escape strings around
// names, authorization values, block indicators, prefixes of the key formats,
// connection strings and -u arguments without a password, and an unclosed
// PEM header. Unclosed brackets and quoted values are left out on purpose:
// they consume the rest of the field, which ends the scan.
var nearMisses = []string{
	`"token: a `, `\"token: a `, `'secret: b `, `\\\"apikey: c `,
	"Authorization: Bot ", "authorization ", "token: |\n", "  - password\n",
	"--password -x ", "?token&", "&secret#", "max_tokens=1 ", "dbPass ",
	"ghp_short ", "github_pat_x ", "AKIA12 ", "sk-short ", "xoxb-1 ",
	"a://b:c ", "x://y@z ", "-u a ", "--user=b ",
	"-----BEGIN RSA PUBLIC KEY----- ", "[REDACTED:", "Secret::x token == y ",
}

func adversarial(n int) string {
	var b strings.Builder
	for b.Len() < n {
		for _, m := range nearMisses {
			b.WriteString(m)
		}
	}
	return b.String()[:n]
}

// opTime returns the fastest per-call time of Text over several trials, each
// long enough that the timer's resolution does not dominate.
func opTime(s string, mode Mode) time.Duration {
	best := time.Duration(1<<63 - 1)
	for trial := 0; trial < 5; trial++ {
		n := 0
		start := time.Now()
		for time.Since(start) < 40*time.Millisecond {
			Text(s, mode)
			n++
		}
		if d := time.Since(start) / time.Duration(n); d < best {
			best = d
		}
	}
	return best
}

func TestRedactScalesLinearly(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	oneLine := func(s string) string { return strings.ReplaceAll(s, "\n", " ") }
	inputs := []struct {
		name         string
		small, large string
	}{
		{"mixed lines", adversarial(8000), adversarial(16000)},
		// One long line: every name's line-start check must stay local.
		{"one line", oneLine(adversarial(8000)), oneLine(adversarial(16000))},
	}
	for _, in := range inputs {
		for _, mode := range []Mode{SingleLine, MultiLine} {
			ts, tl := opTime(in.small, mode), opTime(in.large, mode)
			ratio := float64(tl) / float64(ts)
			t.Logf("%s, mode %d: 8000 chars %v, 16000 chars %v, ratio %.2f", in.name, mode, ts, tl, ratio)
			if ratio > 3 {
				t.Errorf("%s, mode %d: doubling the input multiplied the runtime by %.2f, want at most 3", in.name, mode, ratio)
			}
		}
	}
}
