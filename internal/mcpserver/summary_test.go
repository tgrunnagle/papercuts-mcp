package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// TestSummaryEncoderTruncation covers AC2.3. The workarounds are multi-byte,
// so a cut by bytes instead of characters would show.
func TestSummaryEncoderTruncation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		in        string
		want      string
		truncated bool
	}{
		{"301 characters", strings.Repeat("é", 301), strings.Repeat("é", 300), true},
		{"300 characters", strings.Repeat("é", 300), strings.Repeat("é", 300), false},
		{"short", "restart the daemon", "restart the daemon", false},
		{"empty", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSummary(papercuts.Summary{ID: 1, CurrentWorkaround: &tc.in})
			if s.CurrentWorkaround == nil || *s.CurrentWorkaround != tc.want || s.WorkaroundTruncated != tc.truncated {
				t.Errorf("current_workaround %d characters, truncated %v; want %d characters, %v",
					len([]rune(deref(s.CurrentWorkaround))), s.WorkaroundTruncated, len([]rune(tc.want)), tc.truncated)
			}
		})
	}
	if s := newSummary(papercuts.Summary{ID: 1}); s.CurrentWorkaround != nil || s.WorkaroundTruncated {
		t.Errorf("no workaround: current_workaround %v, truncated %v; want null, false", s.CurrentWorkaround, s.WorkaroundTruncated)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TestToolErrorMessages checks that a service error reaches the client
// verbatim and any other error is logged and replaced by a generic message.
func TestToolErrorMessages(t *testing.T) {
	ctx := context.Background()
	for _, err := range []error{
		&papercuts.ValidationError{Field: "limit", Rule: papercuts.RuleRange, Limit: "1 to 50"},
		&papercuts.StateError{ID: 1, Message: "papercut 1 is resolved"},
		&papercuts.NotFoundError{Field: "ids", IDs: []int64{7, 8}},
	} {
		res, _, goErr := toolError[searchOut](ctx, slog.New(slog.DiscardHandler), SearchToolName, err)
		if goErr != nil || !res.IsError || res.StructuredContent != nil || text(res) != err.Error() {
			t.Errorf("%T: result %+v, err %v; want isError with %q", err, res, goErr, err.Error())
		}
	}

	var logs bytes.Buffer
	internal := errors.New("pq: relation \"papercuts\" does not exist")
	res, _, goErr := toolError[searchOut](ctx, slog.New(slog.NewTextHandler(&logs, nil)), SearchToolName, internal)
	if goErr != nil || !res.IsError || strings.Contains(text(res), "relation") || !strings.Contains(text(res), SearchToolName) {
		t.Errorf("internal error: result %q, err %v; want a generic isError naming the tool", text(res), goErr)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "relation") {
		t.Errorf("internal error was not logged at ERROR: %q", logs.String())
	}

	// A cancelled call still gets the generic message, but nothing on the
	// server failed, so it is logged at DEBUG rather than ERROR.
	for _, cancel := range []error{
		fmt.Errorf("search: %w", context.Canceled),
		fmt.Errorf("get: %w", context.DeadlineExceeded),
	} {
		logs.Reset()
		log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		res, _, goErr := toolError[searchOut](ctx, log, SearchToolName, cancel)
		if goErr != nil || !res.IsError || !strings.Contains(text(res), SearchToolName) {
			t.Errorf("%v: result %q, err %v; want a generic isError naming the tool", cancel, text(res), goErr)
		}
		if !strings.Contains(logs.String(), "level=DEBUG") || strings.Contains(logs.String(), "level=ERROR") {
			t.Errorf("%v: logged %q, want DEBUG only", cancel, logs.String())
		}
	}
}

func text(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) != 1 {
		return ""
	}
	tc, _ := res.Content[0].(*mcp.TextContent)
	if tc == nil {
		return ""
	}
	return tc.Text
}
