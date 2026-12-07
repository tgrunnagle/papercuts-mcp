package httpserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// readyTimeout bounds the database checks of one /readyz request.
const readyTimeout = 5 * time.Second

// Options configures NewHandler.
type Options struct {
	// MCP is the server /mcp serves.
	MCP *mcp.Server
	// AllowedOrigins is PAPERCUTS_ALLOWED_ORIGINS, as config.Load parsed it.
	AllowedOrigins []string
	// Logger receives the request log.
	Logger *slog.Logger
	// Ping checks that the database answers, for /readyz.
	Ping func(context.Context) error
	// Migrations reports the migration state, for /readyz.
	Migrations func(context.Context) (migrations.State, error)
	// Auth is the PAPERCUTS_AUTH_* configuration. When Auth.Enabled, /mcp
	// requires a bearer token and the protected resource metadata is
	// served.
	Auth config.Auth
	// Verifier checks bearer tokens; required when Auth.Enabled.
	Verifier mcpauth.TokenVerifier
}

// NewHandler returns the server's mux (docs/design/mvp.md § 8.1):
//
//   - POST /mcp, served by the SDK's streamable HTTP handler in stateless
//     mode, behind the request log and the origin check. Other methods get
//     405 from the mux, whatever the SDK would answer, because letting
//     requests without an Origin header through is safe only on a POST-only
//     endpoint. JSON-RPC batches get 400 before the SDK sees them. An MCP
//     handler's context is cancelled when its HTTP
//     request's is: when the client disconnects or Serve's drain times out.
//   - GET /healthz: 200 while the process serves.
//   - GET /readyz: 200 when the database answers a ping and the migrations
//     are current, otherwise 503 with a body naming the cause.
//
// With o.Auth.Enabled, /mcp also requires a bearer token, checked after the
// origin check and before the batch refusal, and GET on the path-inserted
// protected resource metadata URL (auth.MetadataPath) serves the RFC 9728
// document without a token. The health endpoints never need one.
//
// It adds the request log's and the cancellation's receiving middleware to
// o.MCP.
func NewHandler(o Options) (http.Handler, error) {
	if o.MCP == nil || o.Logger == nil || o.Ping == nil || o.Migrations == nil {
		return nil, errors.New("httpserver: Options.MCP, Logger, Ping, and Migrations are required")
	}
	if o.Auth.Enabled && o.Verifier == nil {
		return nil, errors.New("httpserver: Options.Verifier is required when Options.Auth.Enabled")
	}
	policy, err := newOriginPolicy(o.AllowedOrigins)
	if err != nil {
		return nil, err
	}
	o.MCP.AddReceivingMiddleware(recordOutcome, cancelWithRequest)
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return o.MCP }, &mcp.StreamableHTTPOptions{
		Stateless:        true,
		OnRequestSummary: summarize,
		// Covers 2026-07-28 clients inside the SDK; cancelWithRequest covers
		// every protocol version.
		PropagateRequestCancellation: true,
	})

	mcpChain := refuseBatches(withRequestContext(mcpHandler))
	mux := http.NewServeMux()
	if o.Auth.Enabled {
		mcpChain = requireBearer(o.Auth, o.Verifier, mcpChain)
		// The metadata path is matched exactly rather than registered as a
		// pattern, which would read braces in the resource path as
		// wildcards. Every other path under the prefix, and the bare
		// prefix, is 404.
		path := auth.MetadataPath(o.Auth.Resource)
		metadata := mcpauth.ProtectedResourceMetadataHandler(auth.ResourceMetadata(o.Auth))
		mux.Handle("GET /.well-known/oauth-protected-resource/", logDebug(o.Logger, "metadata request",
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != path {
					http.NotFound(w, r)
					return
				}
				metadata.ServeHTTP(w, r)
			})))
	}
	mux.Handle("POST /mcp", logMCP(o.Logger, checkOrigin(policy, mcpChain)))
	mux.Handle("GET /healthz", logDebug(o.Logger, "health request", http.HandlerFunc(healthz)))
	mux.Handle("GET /readyz", logDebug(o.Logger, "health request", readyz(o.Ping, o.Migrations)))
	return mux, nil
}

// refuseBatches answers a JSON-RPC batch (a body whose first non-whitespace
// byte is '[') with 400. Protocol 2025-06-18 and later have no batches, but
// the SDK still dispatches one sent without an Mcp-Protocol-Version header,
// and the request log describes one message per request. It reads only the
// leading whitespace and the first byte; the SDK reads the rest.
func refuseBatches(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		br := bufio.NewReader(r.Body)
		for {
			b, err := br.ReadByte()
			if err != nil {
				break // empty or unreadable: the SDK reports it
			}
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			_ = br.UnreadByte()
			if b == '[' {
				markError(r.Context(), "batch_not_supported")
				writeText(w, http.StatusBadRequest, "JSON-RPC batches are not supported")
				return
			}
			break
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{br, r.Body}
		next.ServeHTTP(w, r)
	})
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	writeText(w, http.StatusOK, "ok")
}

// writeText writes a one-line plain-text response.
func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintln(w, body)
}

// readyz reports readiness. Its bodies name the cause but never quote a
// database error, which can carry connection details.
func readyz(ping func(context.Context) error, state func(context.Context) (migrations.State, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		notReady := func(cause string) {
			writeText(w, http.StatusServiceUnavailable, "not ready: "+cause)
		}
		if err := ping(ctx); err != nil {
			notReady("the database does not answer a ping")
			return
		}
		st, err := state(ctx)
		if err != nil {
			notReady("cannot read the database migration state")
			return
		}
		if !st.Current() {
			var causes []string
			if len(st.Pending) > 0 {
				causes = append(causes, "migration version(s) "+joinVersions(st.Pending)+" are pending")
			}
			if len(st.Unknown) > 0 {
				causes = append(causes, "the database has migration version(s) "+joinVersions(st.Unknown)+
					" applied, which this binary does not include")
			}
			notReady(strings.Join(causes, "; "))
			return
		}
		writeText(w, http.StatusOK, "ready")
	}
}

func joinVersions(vs []int64) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = fmt.Sprintf("%04d", v)
	}
	return strings.Join(parts, ", ")
}
