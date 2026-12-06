package harness

import (
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Call is one tool call: the tool's name and its arguments.
type Call struct {
	Tool string
	Args map[string]any
}

// CallOutcome is what one of a batch of concurrent calls returned: its index
// in the batch, its tool, and either the result, which may be an isError, or
// the error that kept the call from returning one.
type CallOutcome struct {
	Index  int
	Tool   string
	Result *mcp.CallToolResult
	Err    error
}

// Output returns the result's structuredContent as an object, or nil when the
// call failed, returned an isError, or returned no object.
func (o CallOutcome) Output() map[string]any {
	if o.Err != nil || o.Result == nil || o.Result.IsError {
		return nil
	}
	out, _ := o.Result.StructuredContent.(map[string]any)
	return out
}

// ConcurrentFailureMessage returns a message naming every call in outcomes
// that returned an error or an isError, one line each with its index, tool,
// and error, or "" when every call succeeded.
func ConcurrentFailureMessage(outcomes []CallOutcome) string {
	var lines []string
	for _, o := range outcomes {
		switch {
		case o.Err != nil:
			lines = append(lines, fmt.Sprintf("call %d (%s): %v", o.Index, o.Tool, o.Err))
		case o.Result == nil:
			lines = append(lines, fmt.Sprintf("call %d (%s): no result", o.Index, o.Tool))
		case o.Result.IsError:
			lines = append(lines, fmt.Sprintf("call %d (%s): isError: %s", o.Index, o.Tool, Text(o.Result)))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d concurrent calls failed:\n%s", len(lines), len(outcomes), strings.Join(lines, "\n"))
}

// Text joins a result's text content blocks.
func Text(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}
