package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The request log (docs/design/mvp.md § 8.1) writes one info line per MCP
// request: method, tool or prompt name, HTTP status, duration, and an error
// class when the request failed. It never reads the request body or the
// arguments. The fields come from the SDK: OnRequestSummary gives the method
// of a decoded message, and a receiving middleware gives the tool or prompt
// name and the outcome of a dispatched one. A request carries exactly one
// message, because refuseBatches turns JSON-RPC batches away before the SDK
// (the SDK skips OnRequestSummary for batches). Error messages are never
// logged: SDK decode and schema-validation messages can quote the offending
// value, and this runs before the service redacts anything. Method, tool, and
// prompt names are client-chosen, even for unknown ones, so they are cut to
// maxNameLen bytes. With auth enabled, the line also names the subject of the
// verified token, cut to maxSubjectLen bytes; a refused request has an error
// class and no subject. The token itself is never logged.

// requestRecord collects one /mcp request's log fields. The SDK can fill it
// from its own goroutines, hence the mutex.
type requestRecord struct {
	mu         sync.Mutex
	method     string
	tool       string
	prompt     string
	subject    string
	errClass   string
	summarized bool
}

type recordKey struct{}

// maxNameLen bounds the method, tool, and prompt names logged.
const maxNameLen = 64

// maxSubjectLen bounds the subject logged.
const maxSubjectLen = 256

// boundName cuts s to at most maxNameLen bytes, at a UTF-8 character
// boundary.
func boundName(s string) string { return bound(s, maxNameLen) }

// bound cuts s to at most n bytes, at a UTF-8 character boundary.
func bound(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func recordFrom(ctx context.Context) *requestRecord {
	rec, _ := ctx.Value(recordKey{}).(*requestRecord)
	return rec
}

// markError sets the error class of the request ctx belongs to, unless one is
// already set.
func markError(ctx context.Context, class string) {
	if rec := recordFrom(ctx); rec != nil {
		rec.mu.Lock()
		if rec.errClass == "" {
			rec.errClass = class
		}
		rec.mu.Unlock()
	}
}

// setSubject records the subject of the verified token of the request ctx
// belongs to.
func setSubject(ctx context.Context, subject string) {
	if rec := recordFrom(ctx); rec != nil {
		rec.mu.Lock()
		rec.subject = bound(subject, maxSubjectLen)
		rec.mu.Unlock()
	}
}

// summarize is the handler's OnRequestSummary hook. It runs for each decoded
// single message, dispatched or not.
func summarize(ctx context.Context, s mcp.StreamableHTTPRequestSummary) {
	if rec := recordFrom(ctx); rec != nil {
		rec.mu.Lock()
		rec.summarized = true
		if rec.method == "" {
			rec.method = boundName(s.Method)
		}
		rec.mu.Unlock()
	}
}

// recordOutcome is a receiving middleware that records the tool or prompt
// name and the error class of each dispatched message. It reads only the
// name from the params, never the arguments.
func recordOutcome(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		rec := recordFrom(ctx)
		if rec == nil {
			return res, err
		}
		var tool, prompt string
		switch p := req.GetParams().(type) {
		case *mcp.CallToolParamsRaw:
			if p != nil {
				tool = p.Name
			}
		case *mcp.GetPromptParams:
			if p != nil {
				prompt = p.Name
			}
		}
		rec.mu.Lock()
		if rec.method == "" {
			rec.method = boundName(method)
		}
		if rec.tool == "" {
			rec.tool = boundName(tool)
		}
		if rec.prompt == "" {
			rec.prompt = boundName(prompt)
		}
		if c := errorClass(res, err); c != "" && rec.errClass == "" {
			rec.errClass = c
		}
		rec.mu.Unlock()
		return res, err
	}
}

// invalidArgumentsPrefix starts the message the SDK puts in a tool result when
// the arguments fail the tool's input schema.
const invalidArgumentsPrefix = `validating "arguments"`

// errorClass names the failure of a dispatched message, or returns "" when it
// succeeded. The class is a fixed word, never the error's message.
func errorClass(res mcp.Result, err error) string {
	if err != nil {
		var we *jsonrpc.Error
		switch {
		case errors.As(err, &we):
			return rpcErrorClass(we.Code)
		case errors.Is(err, context.Canceled):
			return "canceled"
		case errors.Is(err, context.DeadlineExceeded):
			return "timeout"
		}
		return "internal_error"
	}
	if r, ok := res.(*mcp.CallToolResult); ok && r != nil && r.IsError {
		if e := r.GetError(); e != nil && strings.HasPrefix(e.Error(), invalidArgumentsPrefix) {
			return "invalid_arguments"
		}
		return "tool_error"
	}
	return ""
}

func rpcErrorClass(code int64) string {
	switch code {
	case jsonrpc.CodeParseError:
		return "parse_error"
	case jsonrpc.CodeInvalidRequest:
		return "invalid_request"
	case jsonrpc.CodeMethodNotFound:
		return "method_not_found"
	case jsonrpc.CodeInvalidParams:
		return "invalid_params"
	case jsonrpc.CodeInternalError:
		return "internal_error"
	}
	return "rpc_error"
}

// statusClass names a failed HTTP status for a request nothing else
// classified. summarized says whether the SDK decoded the body.
func statusClass(status int, summarized bool) string {
	switch {
	case status == http.StatusBadRequest && !summarized:
		return "parse_error"
	case status == http.StatusBadRequest:
		return "invalid_request"
	case status == http.StatusForbidden:
		return "forbidden"
	case status == http.StatusNotFound:
		return "not_found"
	case status == http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case status == http.StatusRequestEntityTooLarge:
		return "body_too_large"
	case status == http.StatusUnsupportedMediaType:
		return "unsupported_media_type"
	case status >= 500:
		return "internal_error"
	case status >= 400:
		return "http_error"
	}
	return ""
}

// logMCP writes the one info line per /mcp request.
func logMCP(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &requestRecord{}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), recordKey{}, rec)))

		rec.mu.Lock()
		attrs := []slog.Attr{slog.String("method", rec.method)}
		if rec.tool != "" {
			attrs = append(attrs, slog.String("tool", rec.tool))
		}
		if rec.prompt != "" {
			attrs = append(attrs, slog.String("prompt", rec.prompt))
		}
		if rec.subject != "" {
			attrs = append(attrs, slog.String("subject", rec.subject))
		}
		attrs = append(attrs, slog.Int("status", sw.code()), slog.Duration("duration", time.Since(start)))
		class := rec.errClass
		if class == "" {
			class = statusClass(sw.code(), rec.summarized)
		}
		rec.mu.Unlock()
		if class != "" {
			attrs = append(attrs, slog.String("error", class))
		}
		log.LogAttrs(r.Context(), slog.LevelInfo, "mcp request", attrs...)
	})
}

// logDebug writes a debug line msg per request, for the health and metadata
// endpoints; the Docker HEALTHCHECK polls /healthz continuously, so these
// never log at info.
func logDebug(log *slog.Logger, msg string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		log.LogAttrs(r.Context(), slog.LevelDebug, msg,
			slog.String("path", r.URL.Path), slog.Int("status", sw.code()), slog.Duration("duration", time.Since(start)))
	})
}

// statusWriter records the response status. Unwrap lets
// http.ResponseController reach the underlying writer's Flush, which the
// SDK's event streams need.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) code() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
