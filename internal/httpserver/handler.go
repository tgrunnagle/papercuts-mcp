package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
}

// NewHandler returns the server's mux (docs/design/mvp.md § 8.1):
//
//   - POST /mcp, served by the SDK's streamable HTTP handler in stateless
//     mode, behind the request log and the origin check. Other methods get
//     405 from the mux, whatever the SDK would answer, because letting
//     requests without an Origin header through is safe only on a POST-only
//     endpoint.
//   - GET /healthz: 200 while the process serves.
//   - GET /readyz: 200 when the database answers a ping and the migrations
//     are current, otherwise 503 with a body naming the cause.
//
// It adds the request log's receiving middleware to o.MCP.
func NewHandler(o Options) (http.Handler, error) {
	if o.MCP == nil || o.Logger == nil || o.Ping == nil || o.Migrations == nil {
		return nil, errors.New("httpserver: Options.MCP, Logger, Ping, and Migrations are required")
	}
	policy, err := newOriginPolicy(o.AllowedOrigins)
	if err != nil {
		return nil, err
	}
	o.MCP.AddReceivingMiddleware(recordOutcome)
	srv := o.MCP
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:        true,
		OnRequestSummary: summarize,
	})

	mux := http.NewServeMux()
	mux.Handle("POST /mcp", logMCP(o.Logger, checkOrigin(policy, mcpHandler)))
	mux.Handle("GET /healthz", logHealth(o.Logger, http.HandlerFunc(healthz)))
	mux.Handle("GET /readyz", logHealth(o.Logger, readyz(o.Ping, o.Migrations)))
	return mux, nil
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(w, "ok")
}

// readyz reports readiness. Its bodies name the cause but never quote a
// database error, which can carry connection details.
func readyz(ping func(context.Context) error, state func(context.Context) (migrations.State, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		notReady := func(format string, args ...any) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, "not ready: "+format+"\n", args...)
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
			notReady("%s", strings.Join(causes, "; "))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintln(w, "ready")
	}
}

func joinVersions(vs []int64) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = fmt.Sprintf("%04d", v)
	}
	return strings.Join(parts, ", ")
}
