package httpserver

import (
	"context"
	"errors"
	"net/http"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// The bearer check (docs/design/mvp.md § 8.1) is the SDK's
// mcpauth.RequireBearerToken with a thin wrapper around it. The SDK writes
// its own 401 and 403 responses, with the WWW-Authenticate challenge, but
// answers 500 for any verifier error other than an invalid token, and never
// calls the request log. The wrapper turns the verifier's auth.ErrUnavailable
// into 503, records the request log's error class for every refusal, and
// records the subject of an accepted token.

// bearerState is one request's passage through the bearer check.
type bearerState struct {
	verified    bool // the verifier was called: the request had a token
	unavailable bool // the verifier could not fetch the issuer's keys
	reached     bool // the token was accepted and next was called
	w           http.ResponseWriter
}

type bearerKey struct{}

// requireBearer wraps next in the bearer check for a, with verify checking
// each token.
func requireBearer(a config.Auth, verify mcpauth.TokenVerifier, next http.Handler) http.Handler {
	tracked := func(ctx context.Context, token string, r *http.Request) (*mcpauth.TokenInfo, error) {
		st, _ := ctx.Value(bearerKey{}).(*bearerState)
		ti, err := verify(ctx, token, r)
		if st != nil {
			st.verified = true
			st.unavailable = errors.Is(err, auth.ErrUnavailable)
		}
		return ti, err
	}
	sdk := mcpauth.RequireBearerToken(tracked, &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: auth.MetadataURL(a.Resource),
		Scopes:              a.Scopes,
		// The verifier checks exp with the same leeway; the SDK checks it
		// again.
		ClockSkew: auth.Leeway,
	})
	inner := sdk(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		st := r.Context().Value(bearerKey{}).(*bearerState)
		st.reached = true
		if ti := mcpauth.TokenInfoFromContext(r.Context()); ti != nil {
			setSubject(r.Context(), ti.UserID)
		}
		// next writes to the original writer, so the SDK's streams reach
		// it unwrapped.
		next.ServeHTTP(st.w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &bearerState{w: w}
		bw := &bearerWriter{ResponseWriter: w, st: st}
		inner.ServeHTTP(bw, r.WithContext(context.WithValue(r.Context(), bearerKey{}, st)))
		if !st.reached {
			markError(r.Context(), bearerClass(bw.code, st))
		}
	})
}

// bearerClass names a refusal by the bearer check.
func bearerClass(status int, st *bearerState) string {
	switch {
	case status == http.StatusUnauthorized && !st.verified:
		return "unauthorized"
	case status == http.StatusUnauthorized:
		return "invalid_token"
	case status == http.StatusForbidden:
		return "insufficient_scope"
	case status == http.StatusServiceUnavailable:
		return "auth_unavailable"
	}
	return statusClass(status, false)
}

// bearerWriter carries the SDK middleware's refusals. It records the status
// and turns the 500 the SDK writes for auth.ErrUnavailable into 503. The
// body stays the verifier's fixed error text.
type bearerWriter struct {
	http.ResponseWriter
	st   *bearerState
	code int
}

func (w *bearerWriter) WriteHeader(code int) {
	if code == http.StatusInternalServerError && w.st.unavailable {
		code = http.StatusServiceUnavailable
	}
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *bearerWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}
