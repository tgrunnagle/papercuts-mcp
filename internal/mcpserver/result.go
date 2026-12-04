package mcpserver

import (
	"context"
	"errors"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// result is a tool's successful return (docs/design/mvp.md § 8.3): out
// becomes structuredContent, and the SDK adds one text block holding the
// same JSON, because the result sets no content of its own. Every tool
// returns through it.
func result[Out any](out Out) (*mcp.CallToolResult, Out, error) {
	return &mcp.CallToolResult{}, out, nil
}

// toolError turns a handler's error into its return. A service validation,
// state, or not-found error becomes an isError result carrying the
// service's message, which tells the agent what to change (§ 8.3), with no
// structuredContent. Any other error, such as a database failure, is logged
// and becomes an isError result with a generic message, so no internal
// detail reaches the client. A cancelled or timed-out call is logged at
// Debug instead of Error, since nothing on the server failed.
func toolError[Out any](ctx context.Context, log *slog.Logger, tool string, err error) (*mcp.CallToolResult, Out, error) {
	var zero Out
	var (
		ve *papercuts.ValidationError
		se *papercuts.StateError
		ne *papercuts.NotFoundError
	)
	msg := err.Error()
	if !errors.As(err, &ve) && !errors.As(err, &se) && !errors.As(err, &ne) {
		level := slog.LevelError
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			level = slog.LevelDebug
		}
		log.Log(ctx, level, "tool call failed", slog.String("tool", tool), slog.String("error", msg))
		msg = tool + " failed with an internal error; retry the call, and if it keeps failing report it to the server operator"
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, zero, nil
}
