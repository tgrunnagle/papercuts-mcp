package harness

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
			if !reflect.DeepEqual(got, tc.want) {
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
		{"v2 v2", "v2", 1}, // trigrams form a set, so a repeated word adds none

	} {
		if got := TitleSimilarity(tc.a, tc.b); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("TitleSimilarity(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSharedTitleWords(t *testing.T) {
	for _, tc := range []struct {
		title, text string
		want        []string
	}{
		{"The build fails on the CI runner", "When the CI build runs, it fails; the build log is empty.", []string{"build", "fails", "ci"}},
		{"build build build", "the build", []string{"build"}},                // a repeated word counts once
		{"Go 123 breaks vet", "after 123 vet fails", []string{"123", "vet"}}, // digits are words
		{"the and of", "the and of", nil},                                    // stop words never count
		{"Markdown preview", "pnpm install hangs", nil},                      // no overlap
		// A hyphenated compound counts whole as well as in parts, as the
		// simple text search parser emits it.
		{"Built-in formatter", "the built-in tool", []string{"built", "built-in"}},
	} {
		if got := SharedTitleWords(tc.title, tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("SharedTitleWords(%q, %q) = %v, want %v", tc.title, tc.text, got, tc.want)
		}
	}
}

func TestTitleRulesClear(t *testing.T) {
	if err := TitleRulesClear("Markdown preview drops rows", "pnpm install hangs", "pnpm install hangs at peers"); err != nil {
		t.Errorf("an unrelated title: %v", err)
	}
	if err := TitleRulesClear("pnpm install freezes", "Spinner hangs", "pnpm install spinner hangs"); err == nil {
		t.Error("a title sharing two words with the text passed")
	}
	if err := TitleRulesClear("pnpm install hangs", "pnpm install hangs!", "unrelated text"); err == nil {
		t.Error("a title with trigram similarity 1 passed")
	}
}

func TestJSONBlocksCRLFAndSecondInvalid(t *testing.T) {
	got, err := JSONBlocks("```json\r\n{\"a\": 1}\r\n```\r\n")
	if want := []map[string]any{{"a": 1.0}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("JSONBlocks with CRLF = %v, %v; want %v", got, err, want)
	}
	if _, err := JSONBlocks("```json\n{}\n```\n```json\n{\"a\":\n```\n"); err == nil || !strings.Contains(err.Error(), "block 2") {
		t.Errorf("JSONBlocks with an invalid second block: err = %v, want one naming block 2", err)
	}
}

// TestConcurrentFailureMessage builds the outcomes of a batch of concurrent
// calls by hand, since the deployed server cannot be made to fail one call
// on demand, and checks that the message names each failed call's index,
// tool, and error, and nothing about the calls that succeeded.
func TestConcurrentFailureMessage(t *testing.T) {
	ok := &mcp.CallToolResult{StructuredContent: map[string]any{"status": "created"}}
	failed := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "papercut 7 does not exist"}}}
	outcomes := []CallOutcome{
		{Index: 0, Tool: "papercuts_report", Result: ok},
		{Index: 1, Tool: "papercuts_report", Err: errors.New("connection reset by peer")},
		{Index: 2, Tool: "papercuts_record_occurrence", Result: failed},
		{Index: 3, Tool: "papercuts_get"},
	}
	msg := ConcurrentFailureMessage(outcomes)
	for _, want := range []string{
		"3 of 4 concurrent calls failed",
		"call 1 (papercuts_report): connection reset by peer",
		"call 2 (papercuts_record_occurrence): isError: papercut 7 does not exist",
		"call 3 (papercuts_get): no result",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("ConcurrentFailureMessage = %q, want it to contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "call 0") {
		t.Errorf("ConcurrentFailureMessage = %q, names call 0, which succeeded", msg)
	}
	if msg := ConcurrentFailureMessage(outcomes[:1]); msg != "" {
		t.Errorf("ConcurrentFailureMessage of a successful call = %q, want none", msg)
	}
	if msg := ConcurrentFailureMessage(nil); msg != "" {
		t.Errorf("ConcurrentFailureMessage of no calls = %q, want none", msg)
	}
}

func TestCallOutcomeOutput(t *testing.T) {
	out := map[string]any{"status": "created"}
	for _, tc := range []struct {
		name    string
		outcome CallOutcome
		want    map[string]any
	}{
		{"object", CallOutcome{Result: &mcp.CallToolResult{StructuredContent: out}}, out},
		{"isError", CallOutcome{Result: &mcp.CallToolResult{IsError: true, StructuredContent: out}}, nil},
		{"error", CallOutcome{Err: errors.New("timeout")}, nil},
		{"no result", CallOutcome{}, nil},
		{"not an object", CallOutcome{Result: &mcp.CallToolResult{StructuredContent: []any{1}}}, nil},
	} {
		if got := tc.outcome.Output(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Output = %v, want %v", tc.name, got, tc.want)
		}
	}
}
