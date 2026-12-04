package httpserver

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK runs a stateless request's MCP handlers on a context that never
// reports Done, unless the client speaks protocol 2026-07-28 or later and
// PropagateRequestCancellation is set. So without the two pieces below,
// neither a client disconnect nor Serve's drain timeout would cancel a
// running tool call, and an abandoned query would keep its pool connection.
// withRequestContext stores the HTTP request's context, and cancelWithRequest
// cancels each MCP handler's context when that one is done.

type requestCtxKey struct{}

// withRequestContext makes the HTTP request's context reachable from the MCP
// handlers next runs.
func withRequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, requestCtxKey{}, ctx)))
	})
}

// cancelWithRequest is a receiving middleware that cancels the handler's
// context when the HTTP request's context is done.
func cancelWithRequest(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		httpCtx, ok := ctx.Value(requestCtxKey{}).(context.Context)
		if !ok {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(httpCtx, cancel)
		defer stop()
		return next(ctx, method, req)
	}
}
