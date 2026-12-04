package search

import "testing"

func TestStripNegation(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"go test -race hangs", "go test race hangs"},
		{"--no-verify", "no-verify"},
		{"-race", "race"},
		{"git commit --no-verify -m", "git commit no-verify m"},
		{"---x", "x"},
		{"no-verify", "no-verify"},
		{"foo-bar-baz", "foo-bar-baz"},
		{`"docker compose" OR podman`, `"docker compose" OR podman`},
		{`"keep -this" -drop`, `"keep -this" drop`},
		{`-"negated phrase"`, `"negated phrase"`},
		{`"phrase"-x`, `"phrase"x`},
		{"(-race)", "(race)"},
		{"x - y", "x  y"},
		{"v1-2", "v1-2"},
		{"élan-vital -é", "élan-vital é"},
		{"", ""},
	} {
		if got := StripNegation(tc.in); got != tc.want {
			t.Errorf("StripNegation(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
