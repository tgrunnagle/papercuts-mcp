package httpserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/auth/authtest"
	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// authServer serves NewHandler with auth enabled for iss (with scopes, when
// given) over srv (stubServer when nil), logging to log (discarded when nil),
// and returns its base URL.
func authServer(t *testing.T, iss *authtest.Issuer, cfg config.Auth, srv *mcp.Server, log *slog.Logger) string {
	t.Helper()
	if srv == nil {
		srv = stubServer()
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	v, err := auth.New(t.Context(), cfg, auth.Options{Logger: log})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	ping, state := readyStubs()
	h, err := NewHandler(Options{
		MCP: srv, AllowedOrigins: defaultOrigins, Logger: log, Ping: ping, Migrations: state,
		Auth: cfg, Verifier: v.Verify,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts.URL
}

// postToken is post with a bearer token, when token is not empty, and extra
// headers.
func postToken(t *testing.T, base, body, token string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// served checks that resp is a successful tools/list.
func served(t *testing.T, resp *http.Response) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d (%s), want 200; body %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), drain(t, resp))
	}
	var res mcp.ListToolsResult
	rpcResult(t, resp, &res)
	if len(res.Tools) == 0 {
		t.Error("tools/list returned no tools")
	}
}

func TestProtectedResourceMetadata(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := iss.Config()
	cfg.Resource = "https://h.example/papercuts/mcp"
	cfg.Audience = cfg.Resource
	cfg.Scopes = []string{"papercuts"}
	base := authServer(t, iss, cfg, nil, nil)

	resp, err := http.Get(base + "/.well-known/oauth-protected-resource/papercuts/mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("metadata: status %d, content type %q; want 200 JSON", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var md map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&md); err != nil {
		t.Fatal(err)
	}
	if md["resource"] != cfg.Resource {
		t.Errorf("resource = %v, want %q", md["resource"], cfg.Resource)
	}
	if as, _ := md["authorization_servers"].([]any); len(as) != 1 || as[0] != iss.URL {
		t.Errorf("authorization_servers = %v, want [%q]", md["authorization_servers"], iss.URL)
	}
	if s, _ := md["scopes_supported"].([]any); len(s) != 1 || s[0] != "papercuts" {
		t.Errorf("scopes_supported = %v", md["scopes_supported"])
	}
	if b, _ := md["bearer_methods_supported"].([]any); len(b) != 1 || b[0] != "header" {
		t.Errorf("bearer_methods_supported = %v", md["bearer_methods_supported"])
	}
	if md["resource_name"] != "papercuts-mcp" {
		t.Errorf("resource_name = %v", md["resource_name"])
	}

	for _, p := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/",
		"/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-protected-resource/papercuts/mcp/x",
	} {
		if code, _ := getStatus(t, base+p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
}

func getStatus(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, drain(t, resp)
}

func TestProtectedResourceMetadataAuthOff(t *testing.T) {
	base := newTestServer(t, nil, nil)
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		if code, _ := getStatus(t, base+p); code != http.StatusNotFound {
			t.Errorf("GET %s with auth off = %d, want 404", p, code)
		}
	}
}

func TestHealthWithoutToken(t *testing.T) {
	iss := authtest.NewIssuer(t)
	base := authServer(t, iss, iss.Config(), nil, nil)
	for _, p := range []string{"/healthz", "/readyz"} {
		if code, body := getStatus(t, base+p); code != http.StatusOK {
			t.Errorf("GET %s without a token = %d %q, want 200", p, code, body)
		}
	}
}

func TestBearerChallenge(t *testing.T) {
	iss := authtest.NewIssuer(t)
	base := authServer(t, iss, iss.Config(), nil, nil)
	want := `resource_metadata="https://papercuts.example/.well-known/oauth-protected-resource/mcp"`

	resp := postToken(t, base, toolsList, "", nil)
	if c := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(c, want) ||
		strings.Contains(c, "error=") {
		t.Errorf("no token: %d %q; want 401 naming the metadata URL and no error code", resp.StatusCode, c)
	}
	resp = postToken(t, base, toolsList, "garbage", nil)
	if c := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(c, want) ||
		!strings.Contains(c, `error="invalid_token"`) {
		t.Errorf("bad token: %d %q; want 401 with invalid_token", resp.StatusCode, c)
	}
	served(t, postToken(t, base, toolsList, iss.Token(t, "u"), nil))
}

// TestBearerLeeway covers AC3.3, through the SDK middleware's own exp check.
func TestBearerLeeway(t *testing.T) {
	iss := authtest.NewIssuer(t)
	base := authServer(t, iss, iss.Config(), nil, nil)
	now := time.Now()
	for name, claims := range map[string]map[string]any{
		"aud with a trailing /": withClaim(iss.Claims("u"), "aud", authtest.Resource+"/"),
		"exp 30s in the past":   withClaim(iss.Claims("u"), "exp", now.Add(-30*time.Second).Unix()),
		"nbf 30s in the future": withClaim(iss.Claims("u"), "nbf", now.Add(30*time.Second).Unix()),
	} {
		t.Run(name, func(t *testing.T) { served(t, postToken(t, base, toolsList, iss.Sign(t, claims), nil)) })
	}
	resp := postToken(t, base, toolsList, iss.Sign(t, withClaim(iss.Claims("u"), "exp", now.Add(-61*time.Second).Unix())), nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("exp 61s in the past: %d, want 401", resp.StatusCode)
	}
}

func withClaim(c map[string]any, k string, v any) map[string]any {
	c[k] = v
	return c
}

// TestBearerScopes covers AC3.4.
func TestBearerScopes(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := iss.Config()
	cfg.Scopes = []string{"papercuts"}
	base := authServer(t, iss, cfg, nil, nil)

	resp := postToken(t, base, toolsList, iss.Sign(t, withClaim(iss.Claims("u"), "scope", "other")), nil)
	c := resp.Header.Get("WWW-Authenticate")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(c, `error="insufficient_scope"`) || !strings.Contains(c, `scope="papercuts"`) {
		t.Errorf("without the scope: %d %q; want 403 insufficient_scope naming scope papercuts", resp.StatusCode, c)
	}
	for name, claims := range map[string]map[string]any{
		"scope":      withClaim(iss.Claims("u"), "scope", "openid papercuts"),
		"scp array":  withClaim(iss.Claims("u"), "scp", []string{"papercuts"}),
		"scp string": withClaim(iss.Claims("u"), "scp", "papercuts other"),
	} {
		t.Run(name, func(t *testing.T) { served(t, postToken(t, base, toolsList, iss.Sign(t, claims), nil)) })
	}
}

// TestBearerJWKSUnavailable covers AC3.6.
func TestBearerJWKSUnavailable(t *testing.T) {
	iss := authtest.NewIssuer(t)
	iss.SetJWKSStatus(http.StatusInternalServerError)
	base := authServer(t, iss, iss.Config(), nil, nil)
	resp := postToken(t, base, toolsList, iss.Token(t, "u"), nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("JWKS down: %d %q, want 503", resp.StatusCode, drain(t, resp))
	}
	if body := drain(t, resp); strings.Contains(body, "500") || strings.Contains(body, "jwks unavailable") {
		t.Errorf("503 body %q quotes the JWKS fetch error", body)
	}
}

// TestOriginBeforeBearer covers AC3.7.
func TestOriginBeforeBearer(t *testing.T) {
	iss := authtest.NewIssuer(t)
	base := authServer(t, iss, iss.Config(), nil, nil)
	resp := postToken(t, base, toolsList, "", map[string]string{"Origin": "https://evil.example"})
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("WWW-Authenticate") != "" {
		t.Errorf("disallowed origin, no token: %d %q; want 403 from the origin check", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

// infoLines returns the info lines in out.
func infoLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var info []map[string]any
	for _, l := range logLines(t, out) {
		if l["level"] == "INFO" {
			info = append(info, l)
		}
	}
	return info
}

// TestRequestLogSubject covers AC4.1.
func TestRequestLogSubject(t *testing.T) {
	iss := authtest.NewIssuer(t)
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := authServer(t, iss, iss.Config(), nil, log)
	served(t, postToken(t, base, toolsList, iss.Token(t, "user-42"), nil))

	info := infoLines(t, out.String())
	if len(info) != 1 {
		t.Fatalf("got %d info lines, want 1:\n%s", len(info), out.String())
	}
	if info[0]["msg"] != "mcp request" || info[0]["subject"] != "user-42" || info[0]["error"] != nil {
		t.Errorf("log line %v; want an mcp request with subject user-42 and no error", info[0])
	}

	// The subject is cut to 256 bytes.
	out = syncBuffer{}
	long := strings.Repeat("s", 300)
	drain(t, postToken(t, base, toolsList, iss.Token(t, long), nil))
	if info := infoLines(t, out.String()); len(info) != 1 || info[0]["subject"] != long[:256] {
		t.Errorf("long subject logged as %v, want its first 256 bytes", info)
	}
}

// TestRequestLogAuthFailure covers AC4.3.
func TestRequestLogAuthFailure(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := iss.Config()
	cfg.Scopes = []string{"papercuts"}
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := authServer(t, iss, cfg, nil, log)
	// A second server whose issuer's JWKS has been down since startup.
	down := authtest.NewIssuer(t)
	down.SetJWKSStatus(http.StatusInternalServerError)
	cfgDown := down.Config()
	cfgDown.Scopes = cfg.Scopes
	baseDown := authServer(t, down, cfgDown, nil, log)

	cases := []struct {
		name, base, token string
		status            int
		class             string
	}{
		{"no token", base, "", http.StatusUnauthorized, "unauthorized"},
		{"invalid token", base, iss.Sign(t, withClaim(iss.Claims("u"), "aud", "https://other.example/mcp")), http.StatusUnauthorized, "invalid_token"},
		{"insufficient scope", base, iss.Token(t, "u"), http.StatusForbidden, "insufficient_scope"},
		{"JWKS unavailable", baseDown, down.Sign(t, withClaim(down.Claims("u"), "scope", "papercuts")),
			http.StatusServiceUnavailable, "auth_unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out = syncBuffer{}
			resp := postToken(t, tc.base, toolsList, tc.token, nil)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.status)
			}
			info := infoLines(t, out.String())
			if len(info) != 1 {
				t.Fatalf("got %d info lines, want 1:\n%s", len(info), out.String())
			}
			l := info[0]
			if l["status"] != float64(tc.status) || l["error"] != tc.class {
				t.Errorf("log line %v; want status %d and error %q", l, tc.status, tc.class)
			}
			if _, ok := l["subject"]; ok {
				t.Errorf("refused request logged a subject: %v", l)
			}
		})
	}
}

// TestBearerRFC9068 covers #64 AC2.5: with an rfc9068 verifier, a token typed
// JWT gets 401 invalid_token, and its log line has that class and no subject,
// while a token typed at+jwt is served.
func TestBearerRFC9068(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := iss.Config()
	cfg.TokenProfile = config.TokenProfileRFC9068
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := authServer(t, iss, cfg, nil, log)

	token := iss.Default.Sign(t, iss.Claims("user-42"), map[jose.HeaderKey]any{jose.HeaderType: "JWT"})
	resp := postToken(t, base, toolsList, token, nil)
	if c := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(c, `error="invalid_token"`) {
		t.Errorf("typ JWT: %d %q; want 401 with invalid_token", resp.StatusCode, c)
	}
	info := infoLines(t, out.String())
	if len(info) != 1 {
		t.Fatalf("got %d info lines, want 1:\n%s", len(info), out.String())
	}
	if l := info[0]; l["status"] != float64(http.StatusUnauthorized) || l["error"] != "invalid_token" {
		t.Errorf("log line %v; want status 401 and error invalid_token", l)
	}
	if _, ok := info[0]["subject"]; ok {
		t.Errorf("refused request logged a subject: %v", info[0])
	}

	served(t, postToken(t, base, toolsList, iss.Token(t, "user-42"), nil))
}

// TestRequestLogOmitsToken covers AC4.2: neither the token nor a custom
// claim appears in any log line, or in the response body, for an accepted
// request, a refused one, and a 503.
func TestRequestLogOmitsToken(t *testing.T) {
	const claimMarker = "custom-claim-m4rker"
	iss := authtest.NewIssuer(t)
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := authServer(t, iss, iss.Config(), nil, log)

	// A second server whose issuer's JWKS has been down since startup.
	down := authtest.NewIssuer(t)
	down.SetJWKSStatus(http.StatusInternalServerError)
	baseDown := authServer(t, down, down.Config(), nil, log)

	accepted := iss.Sign(t, withClaim(iss.Claims("u"), "marker", claimMarker))
	refused := iss.Sign(t, withClaim(withClaim(iss.Claims("u"), "marker", claimMarker), "iss", "https://"+claimMarker))
	unavailable := down.Sign(t, withClaim(down.Claims("u"), "marker", claimMarker))

	var bodies []string
	for _, token := range []string{accepted, refused} {
		resp := postToken(t, base, toolsList, token, nil)
		bodies = append(bodies, drain(t, resp))
	}
	resp := postToken(t, baseDown, toolsList, unavailable, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unavailable: status %d, want 503", resp.StatusCode)
	}
	bodies = append(bodies, drain(t, resp))

	logs := out.String()
	if n := len(infoLines(t, logs)); n != 3 {
		t.Errorf("got %d info lines, want 3:\n%s", n, logs)
	}
	for _, token := range []string{accepted, refused, unavailable} {
		sig := token[strings.LastIndex(token, ".")+1:]
		if strings.Contains(logs, token) || strings.Contains(logs, sig) {
			t.Errorf("the log holds a token:\n%s", logs)
		}
	}
	if strings.Contains(logs, claimMarker) {
		t.Errorf("the log holds the custom claim:\n%s", logs)
	}
	for _, b := range bodies[1:] {
		if strings.Contains(b, claimMarker) || strings.Contains(b, "eyJ") {
			t.Errorf("refusal body %q quotes the token or a claim", b)
		}
	}
}

// TestRequestLogNoSubjectAuthOff adds to AC4.4: with auth disabled no line
// has a subject field.
func TestRequestLogNoSubjectAuthOff(t *testing.T) {
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := newTestServer(t, nil, log)
	drain(t, postToken(t, base, toolsList, "", nil))
	for _, l := range logLines(t, out.String()) {
		if _, ok := l["subject"]; ok {
			t.Errorf("auth off: log line with a subject: %v", l)
		}
	}
}
