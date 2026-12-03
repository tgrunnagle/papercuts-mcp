package redact

import (
	"runtime"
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

// growingEscapes returns n bytes of strings left open at ever deeper escape
// levels: k backslashes, a quote, and a name, for k = 1, 2, ... Each name's
// inside-a-quoted-string search is at a level no later string closes.
func growingEscapes(n int) string {
	var b strings.Builder
	for k := 1; b.Len() < n; k++ {
		b.WriteString(strings.Repeat(`\`, k))
		b.WriteString(`"token=x `)
	}
	return b.String()[:n]
}

// opTime returns the per-call time of Text over one trial long enough that
// the timer's resolution does not dominate.
func opTime(s string, mode Mode) time.Duration {
	runtime.GC()
	n := 0
	start := time.Now()
	for time.Since(start) < 40*time.Millisecond {
		Text(s, mode)
		n++
	}
	return time.Since(start) / time.Duration(n)
}

// ratio returns the best large-to-small time ratio over several trials. The
// small and large inputs alternate, so a slow stretch on a shared runner
// slows both rather than only one.
func ratio(small, large string, mode Mode) (r float64, ts, tl time.Duration) {
	ts, tl = time.Duration(1<<63-1), time.Duration(1<<63-1)
	for trial := 0; trial < 5; trial++ {
		ts = min(ts, opTime(small, mode))
		tl = min(tl, opTime(large, mode))
	}
	return float64(tl) / float64(ts), ts, tl
}

// TestRedactScalesLinearly compares inputs 4x apart: linear work gives a
// ratio near 4, and n^1.5 work near 8, so a bound of 6 leaves room for noise
// on either side.
func TestRedactScalesLinearly(t *testing.T) {
	const maxRatio = 6
	if testing.Short() {
		t.Skip("timing test")
	}
	oneLine := func(s string) string { return strings.ReplaceAll(s, "\n", " ") }
	inputs := []struct {
		name         string
		small, large string
	}{
		{"mixed lines", adversarial(4000), adversarial(16000)},
		// One long line: every name's line-start check must stay local.
		{"one line", oneLine(adversarial(4000)), oneLine(adversarial(16000))},
		// Escape levels that grow with the input.
		{"growing escapes", growingEscapes(64000), growingEscapes(256000)},
	}
	for _, in := range inputs {
		for _, mode := range []Mode{SingleLine, MultiLine} {
			r, ts, tl := ratio(in.small, in.large, mode)
			if r > maxRatio {
				// One retry, so a single noisy stretch does not fail the build.
				r, ts, tl = ratio(in.small, in.large, mode)
			}
			t.Logf("%s, mode %d: %d bytes %v, %d bytes %v, ratio %.2f", in.name, mode, len(in.small), ts, len(in.large), tl, r)
			if r > maxRatio {
				t.Errorf("%s, mode %d: quadrupling the input multiplied the runtime by %.2f, want at most %d", in.name, mode, r, maxRatio)
			}
		}
	}
}
