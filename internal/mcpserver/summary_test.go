package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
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

// TestSummaryEncoderFixPRURL checks that fix_pr_url reaches the wire when the
// service summary has one, and is left out when it has none.
func TestSummaryEncoderFixPRURL(t *testing.T) {
	url := "https://github.com/o/r/pull/8"
	b, err := json.Marshal(newSummary(papercuts.Summary{ID: 1, FixPRURL: &url}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"fix_pr_url":"`+url+`"`) {
		t.Errorf("summary %s, want fix_pr_url %s", b, url)
	}
	b, err = json.Marshal(newSummary(papercuts.Summary{ID: 1}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "fix_pr_url") {
		t.Errorf("summary %s has fix_pr_url; want none", b)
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

	// The maintenance error, wrapped as the service returns it, carries the
	// maintenance code, and nothing failed, so nothing is logged.
	var logs bytes.Buffer
	maint := fmt.Errorf("report: %w", store.ErrMaintenance)
	res, _, goErr := toolError[searchOut](ctx, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), ReportToolName, maint)
	if want := map[string]any{"code": CodeMaintenance}; goErr != nil || !res.IsError || !reflect.DeepEqual(res.StructuredContent, want) {
		t.Errorf("maintenance: result %+v, err %v; want isError with structuredContent %v", res, goErr, want)
	}
	if msg := text(res); !strings.HasPrefix(msg, maint.Error()) || !strings.Contains(msg, "nothing was written") {
		t.Errorf("maintenance: message %q, want the maintenance error and that nothing was written", msg)
	}
	if logs.Len() != 0 {
		t.Errorf("maintenance: logged %q, want nothing", logs.String())
	}

	internal := errors.New("pq: relation \"papercuts\" does not exist")
	res, _, goErr = toolError[searchOut](ctx, slog.New(slog.NewTextHandler(&logs, nil)), SearchToolName, internal)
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
