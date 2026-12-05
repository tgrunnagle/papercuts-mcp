package harness

import (
	"math"
	"slices"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
)

// TestJSONBlocksRenderedPrompts extracts the rendered calls from each
// prompt's preamble as skills.Render writes it, so a change to a preamble
// that the e2e scenarios cannot read fails here, without a deployment.
func TestJSONBlocksRenderedPrompts(t *testing.T) {
	const repo = "org/repo"
	filter := map[string]any{"repo_name": repo}
	for _, tc := range []struct {
		skill string
		args  map[string]string
		want  []map[string]any
	}{
		{skills.Check, map[string]string{"repo_name": repo, "task": "fix the build"}, []map[string]any{
			{"context_filter": filter, "sort": "occurrences", "limit": 5.0},
			{"query": "fix the build", "context_prefer": filter},
			{"context": filter},
		}},
		{skills.Filing, map[string]string{"repo_name": repo}, []map[string]any{
			{"query": "<symptom or error text>", "context_prefer": filter},
			{"context": filter},
		}},
		{skills.Fix, map[string]string{"repo_name": repo}, []map[string]any{
			{"sort": "occurrences", "context_filter": filter, "limit": 10.0},
			{"sort": "severity", "context_filter": filter, "limit": 10.0},
			{"state": "inactive", "resolution": "fixed", "sort": "resolved", "context_filter": filter, "limit": 10.0},
		}},
	} {
		t.Run(tc.skill, func(t *testing.T) {
			text, err := skills.Render(tc.skill, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			pre, ok := Preamble(text)
			if !ok {
				t.Fatal("rendered prompt has no preamble")
			}
			got, err := JSONBlocks(pre)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(got, tc.want, jsonEqual) {
				t.Errorf("JSONBlocks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPreambleAbsent(t *testing.T) {
	text, err := skills.Render(skills.Check, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := Preamble(text); ok {
		t.Error("Preamble found a preamble in a prompt rendered without arguments")
	}
}

func TestJSONBlocksErrors(t *testing.T) {
	for name, text := range map[string]string{
		"not an object": "```json\n[1, 2]\n```",
		"invalid":       "```json\n{\"a\": \n```",
		"null":          "```json\nnull\n```",
		"unclosed":      "```json\n{}\n",
	} {
		if _, err := JSONBlocks(text); err == nil {
			t.Errorf("%s: JSONBlocks(%q) succeeded, want an error", name, text)
		}
	}
	got, err := JSONBlocks("text\n```go\nx := 1\n```\n")
	if err != nil || len(got) != 0 {
		t.Errorf("JSONBlocks of a go block = %v, %v; want none", got, err)
	}
}

// TestTitleSimilarity checks the pg_trgm emulation against values
// PostgreSQL's pg_trgm returns.
func TestTitleSimilarity(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want float64
	}{
		{"word", "two words", 4.0 / 11}, // the pg_trgm documentation's example
		{"Word", "word!", 1},
		{"abc", "xyz", 0},
		{"", "abc", 0},
	} {
		if got := TitleSimilarity(tc.a, tc.b); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("TitleSimilarity(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSharedTitleWords(t *testing.T) {
	got := SharedTitleWords("The build fails on the CI runner", "When the CI build runs, it fails; the build log is empty.")
	if want := []string{"build", "fails", "ci"}; !slices.Equal(got, want) {
		t.Errorf("SharedTitleWords = %v, want %v", got, want)
	}
}

// jsonEqual compares two decoded JSON objects.
func jsonEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok {
			return false
		}
		ma, aObj := va.(map[string]any)
		mb, bObj := vb.(map[string]any)
		switch {
		case aObj && bObj:
			if !jsonEqual(ma, mb) {
				return false
			}
		case aObj || bObj:
			return false
		case va != vb:
			return false
		}
	}
	return true
}
