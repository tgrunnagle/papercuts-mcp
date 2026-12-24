package mcpserver

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// instructionsBudget is the § 8.2 budget, well under the 4,096 characters at
// which Claude Code truncates server instructions.
const instructionsBudget = 2000

func TestInstructionsBudget(t *testing.T) {
	if n := utf8.RuneCountInString(Instructions); n > instructionsBudget {
		t.Errorf("Instructions is %d characters, over the %d budget", n, instructionsBudget)
	}
	// Clients that cut the text keep its start, so the leading words stay.
	if lead := "Known gotchas, workarounds, known issues, and flaky tools for this workflow"; !strings.HasPrefix(Instructions, lead) {
		t.Errorf("Instructions does not start with %q", lead)
	}
	for _, w := range []string{"gotcha", "workaround", "known issue", "flaky", "bug", "vulnerabilit"} {
		if !strings.Contains(Instructions, w) {
			t.Errorf("Instructions does not contain %q", w)
		}
	}
}

// TestDescriptionsNameType covers #88 AC3.5: the report description tells a
// bug from friction and rules out security vulnerabilities, and the search,
// update, and get descriptions name the type.
func TestDescriptionsNameType(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		ReportToolName: {reportDescription, []string{
			"Set type to bug when software does not do what it is meant to do",
			"leave it as friction, the default, for any other problem in the workflow",
			"Never report a security vulnerability",
		}},
		SearchToolName: {searchDescription, []string{"has a type, friction or bug", "pass type"}},
		UpdateToolName: {updateDescription, []string{"type (friction or bug)"}},
		GetToolName:    {getDescription, []string{"(type, severity,"}},
	} {
		for _, w := range tc.want {
			if !strings.Contains(tc.text, w) {
				t.Errorf("%s description does not contain %q", name, w)
			}
		}
	}
}

// TestInstructionsMatchDesign holds the constant to the § 8.2 block quote,
// whose lines are joined with single spaces.
func TestInstructionsMatchDesign(t *testing.T) {
	doc, err := os.ReadFile("../../docs/design/mvp.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(doc), "\n### 8.2 ")
	if !ok {
		t.Fatal("docs/design/mvp.md has no § 8.2 heading")
	}
	var quote []string
	for _, line := range strings.Split(sec, "\n") {
		line = strings.TrimRight(line, "\r")
		if text, ok := strings.CutPrefix(line, "> "); ok {
			quote = append(quote, text)
		} else if len(quote) > 0 {
			break
		}
	}
	if want := strings.Join(quote, " "); Instructions != want {
		t.Errorf("Instructions differs from docs/design/mvp.md § 8.2\n got: %q\nwant: %q", Instructions, want)
	}
}
