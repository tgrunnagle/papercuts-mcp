package auth_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/auth/authtest"
	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// clock is a settable clock for the verifier.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newVerifier(t *testing.T, iss *authtest.Issuer, now func() time.Time) *auth.Verifier {
	t.Helper()
	v, err := auth.New(context.Background(), iss.Config(), auth.Options{Now: now})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	return v
}

// newProfileVerifier is newVerifier under the token profile profile.
func newProfileVerifier(t *testing.T, iss *authtest.Issuer, profile string, now func() time.Time) *auth.Verifier {
	t.Helper()
	cfg := iss.Config()
	cfg.TokenProfile = profile
	v, err := auth.New(context.Background(), cfg, auth.Options{Now: now})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	return v
}

func b64(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// unsigned builds a compact token with header and claims and an HMAC-SHA256
// signature under key, or an empty signature when key is nil.
func unsigned(header, claims map[string]any, key []byte) string {
	in := b64(header) + "." + b64(claims)
	if key == nil {
		return in + "."
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(in))
	return in + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func with(claims map[string]any, k string, v any) map[string]any {
	out := map[string]any{}
	for kk, vv := range claims {
		out[kk] = vv
	}
	if v == nil {
		delete(out, k)
	} else {
		out[k] = v
	}
	return out
}

// TestVerifierRejects covers AC3.2: each token is refused as invalid_token.
func TestVerifierRejects(t *testing.T) {
	iss := authtest.NewIssuer(t)
	good := iss.Claims("user-42")
	now := time.Now()
	// The verifier's clock stays at now, so the key generation below does
	// not move the exp and nbf cases across their leeway.
	v := newVerifier(t, iss, func() time.Time { return now })
	stranger := iss.NewKey(t, "k1", false) // the published kid, another key
	unpublished := iss.NewKey(t, "k-unpublished", false)
	pubDER, err := x509.MarshalPKIXPublicKey(iss.Default.Public)
	if err != nil {
		t.Fatal(err)
	}
	typ := map[jose.HeaderKey]any{jose.HeaderType: "at+jwt"}

	cases := map[string]string{
		"bad signature":       stranger.Sign(t, good, typ),
		"key not in the JWKS": unpublished.Sign(t, good, typ),
		"alg none":            unsigned(map[string]any{"alg": "none", "kid": "k1", "typ": "at+jwt"}, good, nil),
		"HS256 with the public key bytes": unsigned(map[string]any{"alg": "HS256", "kid": "k1", "typ": "at+jwt"},
			good, pubDER),
		"wrong iss":              iss.Sign(t, with(good, "iss", "https://other.example")),
		"no aud":                 iss.Sign(t, with(good, "aud", nil)),
		"aud for another":        iss.Sign(t, with(good, "aud", "https://papercuts.example/other")),
		"aud list for another":   iss.Sign(t, with(good, "aud", []string{"https://a.example/mcp", "https://b.example/mcp"})),
		"nonce claim":            iss.Sign(t, with(good, "nonce", "n-1")),
		"at_hash claim":          iss.Sign(t, with(good, "at_hash", "x")),
		"c_hash claim":           iss.Sign(t, with(good, "c_hash", "x")),
		"typ id_token+jwt":       iss.Default.Sign(t, good, map[jose.HeaderKey]any{jose.HeaderType: "id_token+jwt"}),
		"exp 61s in the past":    iss.Sign(t, with(good, "exp", now.Add(-61*time.Second).Unix())),
		"nbf 61s in the future":  iss.Sign(t, with(good, "nbf", now.Add(61*time.Second).Unix())),
		"no exp":                 iss.Sign(t, with(good, "exp", nil)),
		"exp not a number":       iss.Sign(t, with(good, "exp", "soon")),
		"no sub":                 iss.Sign(t, with(good, "sub", nil)),
		"empty sub":              iss.Sign(t, with(good, "sub", "")),
		"not a JWT":              "not-a-token",
		"JWS JSON serialization": `{"payload":"` + b64(good) + `","signatures":[]}`,
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			ti, err := v.Verify(context.Background(), token, nil)
			if !errors.Is(err, mcpauth.ErrInvalidToken) {
				t.Fatalf("Verify = %+v, %v; want an error wrapping ErrInvalidToken", ti, err)
			}
			// The error text is the 401 body: it must not quote the token or
			// a claim value.
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "user-42") ||
				strings.Contains(err.Error(), "other.example") {
				t.Errorf("error %q quotes the token or a claim", err)
			}
		})
	}
}

func TestVerifierAccepts(t *testing.T) {
	iss := authtest.NewIssuer(t)
	ec := iss.NewECKey(t, "ec1", true)
	v := newVerifier(t, iss, nil)
	good := iss.Claims("user-42")
	now := time.Now()

	cases := map[string]string{
		"valid":                    iss.Sign(t, good),
		"no typ":                   iss.Default.Sign(t, good, nil),
		"typ JWT":                  iss.Default.Sign(t, good, map[jose.HeaderKey]any{jose.HeaderType: "JWT"}),
		"typ application/at+jwt":   iss.Default.Sign(t, good, map[jose.HeaderKey]any{jose.HeaderType: "application/AT+JWT"}),
		"ES256":                    ec.Sign(t, good, nil),
		"aud with a trailing /":    iss.Sign(t, with(good, "aud", authtest.Resource+"/")),
		"aud list":                 iss.Sign(t, with(good, "aud", []string{"https://a.example", authtest.Resource})),
		"exp 30s in the past":      iss.Sign(t, with(good, "exp", now.Add(-30*time.Second).Unix())),
		"nbf 30s in the future":    iss.Sign(t, with(good, "nbf", now.Add(30*time.Second).Unix())),
		"fractional exp":           iss.Sign(t, with(good, "exp", float64(now.Add(time.Minute).Unix())+0.5)),
		"no kid, key found by try": noKid(t, iss, good),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			ti, err := v.Verify(context.Background(), token, nil)
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if ti.UserID != "user-42" || ti.Expiration.IsZero() {
				t.Errorf("token info = %+v; want subject user-42 and an expiration", ti)
			}
		})
	}
}

// TestVerifierRFC9068Accepts covers #64 AC2.1: under rfc9068 a token typed
// at+jwt with valid claims is accepted.
func TestVerifierRFC9068Accepts(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newProfileVerifier(t, iss, config.TokenProfileRFC9068, nil)
	good := iss.Claims("user-42")
	exp := time.Unix(good["exp"].(int64), 0)

	cases := map[string]string{
		"typ at+jwt":             iss.Sign(t, good),
		"typ application/AT+JWT": iss.Default.Sign(t, good, map[jose.HeaderKey]any{jose.HeaderType: "application/AT+JWT"}),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			ti, err := v.Verify(context.Background(), token, nil)
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if ti.UserID != "user-42" || !ti.Expiration.Equal(exp) {
				t.Errorf("token info = %+v; want subject user-42 and expiration %s", ti, exp)
			}
		})
	}
}

// TestVerifierRFC9068Rejects covers #64 AC2.2 and AC2.3: under rfc9068 a
// token whose typ is not at+jwt is refused, and so is an at+jwt token that
// breaks any lenient claim rule, the ID-token heuristic included.
func TestVerifierRFC9068Rejects(t *testing.T) {
	iss := authtest.NewIssuer(t)
	good := iss.Claims("user-42")
	now := time.Now()
	v := newProfileVerifier(t, iss, config.TokenProfileRFC9068, func() time.Time { return now })
	typed := func(typ any) string {
		return iss.Default.Sign(t, good, map[jose.HeaderKey]any{jose.HeaderType: typ})
	}

	cases := []struct {
		name, token string
		// typRule is true for a refusal by the typ rule, false for one by a
		// claim rule.
		typRule bool
		// value is a header value the error must not quote.
		value string
	}{
		{"no typ", iss.Default.Sign(t, good, nil), true, ""},
		{"typ JWT", typed("JWT"), true, "JWT"},
		{"typ application/jwt", typed("application/jwt"), true, "application/"},
		{"typ id_token+jwt", typed("id_token+jwt"), true, "id_token"},
		{"typ a number", typed(90681), true, "90681"},
		{"wrong iss", iss.Sign(t, with(good, "iss", "https://other.example")), false, ""},
		{"aud for another", iss.Sign(t, with(good, "aud", "https://other.example/mcp")), false, ""},
		{"exp 61s in the past", iss.Sign(t, with(good, "exp", now.Add(-61*time.Second).Unix())), false, ""},
		{"no sub", iss.Sign(t, with(good, "sub", nil)), false, ""},
		{"nonce claim", iss.Sign(t, with(good, "nonce", "n-1")), false, ""},
		{"at_hash claim", iss.Sign(t, with(good, "at_hash", "x")), false, ""},
		{"c_hash claim", iss.Sign(t, with(good, "c_hash", "x")), false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ti, err := v.Verify(context.Background(), tc.token, nil)
			if !errors.Is(err, mcpauth.ErrInvalidToken) {
				t.Fatalf("Verify = %+v, %v; want an error wrapping ErrInvalidToken", ti, err)
			}
			msg := err.Error()
			if strings.Contains(msg, tc.token) || strings.Contains(msg, "user-42") || strings.Contains(msg, "other.example") ||
				(tc.value != "" && strings.Contains(msg, tc.value)) {
				t.Errorf("error %q quotes the token, a header, or a claim", err)
			}
			if got := strings.Contains(msg, "typ is not at+jwt"); got != tc.typRule {
				t.Errorf("error %q: refused by the typ rule = %v, want %v", err, got, tc.typRule)
			}
		})
	}
}

// TestVerifierRFC9068TypBeforeKeys covers #64 AC2.4: under rfc9068 a token
// typed JWT is refused before any key lookup, so an uncached kid does not
// refresh the JWKS; under lenient the same token does.
func TestVerifierRFC9068TypBeforeKeys(t *testing.T) {
	for profile, wantFetches := range map[string]int64{
		config.TokenProfileRFC9068: 1,
		config.TokenProfileLenient: 2,
	} {
		t.Run(profile, func(t *testing.T) {
			iss := authtest.NewIssuer(t)
			clk := &clock{t: time.Now()}
			v := newProfileVerifier(t, iss, profile, clk.now)
			if _, err := v.Verify(context.Background(), iss.Token(t, "u"), nil); err != nil {
				t.Fatalf("a valid token to fill the JWKS cache: %v", err)
			}
			if n := iss.JWKSFetches(); n != 1 {
				t.Fatalf("JWKS fetched %d times by the first token, want 1", n)
			}
			clk.advance(auth.RefreshInterval + time.Second)
			uncached := iss.NewKey(t, "k-uncached", false)
			token := uncached.Sign(t, iss.Claims("u"), map[jose.HeaderKey]any{jose.HeaderType: "JWT"})
			if _, err := v.Verify(context.Background(), token, nil); !errors.Is(err, mcpauth.ErrInvalidToken) {
				t.Fatalf("typ JWT with an uncached kid: %v, want invalid", err)
			}
			if n := iss.JWKSFetches(); n != wantFetches {
				t.Errorf("JWKS fetched %d times after typ JWT with an uncached kid, want %d", n, wantFetches)
			}
		})
	}
}

// noKid signs claims with the default key and no kid header.
func noKid(t *testing.T, iss *authtest.Issuer, claims map[string]any) string {
	t.Helper()
	k := *iss.Default
	k.ID = ""
	return k.Sign(t, claims, nil)
}

func TestVerifierScopes(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, nil)
	good := iss.Claims("u")
	cases := []struct {
		name   string
		claims map[string]any
		want   []string
	}{
		{"none", good, nil},
		{"scope string", with(good, "scope", "papercuts read"), []string{"papercuts", "read"}},
		{"scp array", with(good, "scp", []string{"papercuts", "read"}), []string{"papercuts", "read"}},
		{"scp string", with(good, "scp", "papercuts read"), []string{"papercuts", "read"}},
	}
	for _, tc := range cases {
		ti, err := v.Verify(context.Background(), iss.Sign(t, tc.claims), nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(ti.Scopes, tc.want) {
			t.Errorf("%s: scopes %q, want %q", tc.name, ti.Scopes, tc.want)
		}
	}
	if _, err := v.Verify(context.Background(), iss.Sign(t, with(good, "scope", []int{1})), nil); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("a non-string scope: %v, want invalid", err)
	}
}

// TestVerifierKeyRotation covers AC3.5: a key published after the JWKS was
// cached is found by refreshing on its unknown kid.
func TestVerifierKeyRotation(t *testing.T) {
	iss := authtest.NewIssuer(t)
	clk := &clock{t: time.Now()}
	v := newVerifier(t, iss, clk.now)
	if _, err := v.Verify(context.Background(), iss.Token(t, "u"), nil); err != nil {
		t.Fatalf("token from the startup key: %v", err)
	}
	rotated := iss.NewKey(t, "k2", true)
	clk.advance(auth.RefreshInterval)
	if _, err := v.Verify(context.Background(), rotated.Sign(t, iss.Claims("u"), nil), nil); err != nil {
		t.Fatalf("token from the rotated key: %v", err)
	}
	if n := iss.JWKSFetches(); n != 2 {
		t.Errorf("JWKS fetched %d times, want 2 (startup key, then the rotation)", n)
	}
}

// TestVerifierRefreshLimit covers AC3.8: unknown kids refresh the JWKS at
// most once a minute, and each such token is invalid.
func TestVerifierRefreshLimit(t *testing.T) {
	iss := authtest.NewIssuer(t)
	clk := &clock{t: time.Now()}
	v := newVerifier(t, iss, clk.now)
	unknown := iss.NewKey(t, "", false)
	claims := iss.Claims("u")
	for n := range 100 {
		k := *unknown
		k.ID = fmt.Sprintf("unknown-%d", n)
		_, err := v.Verify(context.Background(), k.Sign(t, claims, nil), nil)
		if !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Fatalf("request %d: %v, want invalid", n, err)
		}
		clk.advance(500 * time.Millisecond) // 100 requests within 50 s
	}
	if n := iss.JWKSFetches(); n > 1 {
		t.Errorf("100 unknown kids within a minute fetched the JWKS %d times, want at most 1", n)
	}
	// A known kid in the same minute needs no fetch either.
	if _, err := v.Verify(context.Background(), iss.Token(t, "u"), nil); err != nil {
		t.Fatal(err)
	}
	if n := iss.JWKSFetches(); n > 1 {
		t.Errorf("JWKS fetched %d times after a known kid, want at most 1", n)
	}
	// Once the minute has passed, an unknown kid refreshes again.
	clk.advance(auth.RefreshInterval)
	k := *unknown
	k.ID = "unknown-late"
	_, _ = v.Verify(context.Background(), k.Sign(t, claims, nil), nil)
	if n := iss.JWKSFetches(); n != 2 {
		t.Errorf("JWKS fetched %d times after the minute, want 2", n)
	}
}

// TestVerifierUnavailable: a JWKS that cannot be fetched gives
// ErrUnavailable, not an invalid token, until a fetch succeeds.
func TestVerifierUnavailable(t *testing.T) {
	iss := authtest.NewIssuer(t)
	iss.SetJWKSStatus(http.StatusInternalServerError)
	clk := &clock{t: time.Now()}
	v := newVerifier(t, iss, clk.now)
	token := iss.Token(t, "u")
	for range 2 {
		_, err := v.Verify(context.Background(), token, nil)
		if !errors.Is(err, auth.ErrUnavailable) || errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Fatalf("Verify with the JWKS down = %v; want ErrUnavailable", err)
		}
	}
	if n := iss.JWKSFetches(); n != 1 {
		t.Errorf("JWKS fetched %d times within a minute, want 1", n)
	}
	iss.SetJWKSStatus(http.StatusOK)
	clk.advance(auth.RefreshInterval)
	if _, err := v.Verify(context.Background(), token, nil); err != nil {
		t.Fatalf("Verify once the JWKS is back: %v", err)
	}
}

// TestVerifierCachedKeyDuringFetch: a token whose key is cached is verified
// while a JWKS fetch for an unknown kid is still in flight.
func TestVerifierCachedKeyDuringFetch(t *testing.T) {
	iss := authtest.NewIssuer(t)
	clk := &clock{t: time.Now()}
	v := newVerifier(t, iss, clk.now)
	if _, err := v.Verify(context.Background(), iss.Token(t, "u"), nil); err != nil {
		t.Fatal(err)
	}
	clk.advance(auth.RefreshInterval)

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	iss.OnJWKS(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	unknown := iss.NewKey(t, "k-unknown", false)
	done := make(chan error, 1)
	go func() {
		_, err := v.Verify(context.Background(), unknown.Sign(t, iss.Claims("u"), nil), nil)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the unknown kid did not start a JWKS fetch")
	}

	cached := make(chan error, 1)
	go func() {
		_, err := v.Verify(context.Background(), iss.Token(t, "u"), nil)
		cached <- err
	}()
	select {
	case err := <-cached:
		if err != nil {
			t.Errorf("cached kid during a fetch: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("a cached kid waited for the JWKS fetch in flight")
	}

	close(release)
	if err := <-done; !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("unknown kid after the fetch: %v, want invalid", err)
	}
}

// TestVerifierWaiterCancels: a request waiting for a JWKS fetch in flight
// returns once its own context ends, without waiting for the fetch.
func TestVerifierWaiterCancels(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	iss.OnJWKS(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	token := iss.Token(t, "u")
	go func() { _, _ = v.Verify(context.Background(), token, nil) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no JWKS fetch started")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := v.Verify(ctx, token, nil)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, auth.ErrUnavailable) {
			t.Errorf("cancelled waiter: %v, want ErrUnavailable", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("a cancelled request kept waiting for the JWKS fetch in flight")
	}
	releaseOnce.Do(func() { close(release) })
	// Once the fetch ends, the key is cached for the next request.
	if _, err := v.Verify(context.Background(), token, nil); err != nil {
		t.Errorf("after the fetch: %v", err)
	}
}

// TestRedirectRule: through the verifier, discovery follows a loopback
// redirect, and a JWKS redirect to plain HTTP on another host is refused by
// the redirect rule, not by a failed lookup. TestNewClientRedirects (an
// internal test) covers the client itself.
func TestRedirectRule(t *testing.T) {
	const insecure = "http://keys.example.invalid/jwks"
	iss := authtest.NewIssuer(t)
	var issuer string
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			// A loopback redirect is followed.
			http.Redirect(w, r, issuer+"/meta", http.StatusFound)
		case "/meta":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/jwks"})
		case "/jwks":
			http.Redirect(w, r, insecure, http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(front.Close)
	issuer = front.URL
	cfg := iss.Config()
	cfg.Issuer = issuer
	var logs bytes.Buffer
	v, err := auth.New(context.Background(), cfg, auth.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatalf("discovery through a loopback redirect: %v", err)
	}
	claims := iss.Claims("u")
	claims["iss"] = issuer
	if _, err := v.Verify(context.Background(), iss.Sign(t, claims), nil); !errors.Is(err, auth.ErrUnavailable) {
		t.Errorf("JWKS redirected to plain HTTP: %v, want ErrUnavailable", err)
	}
	if !strings.Contains(logs.String(), "refusing redirect") {
		t.Errorf("the JWKS fetch did not fail on the redirect rule; log: %s", logs.String())
	}
}

// TestVerifierKeyFiltering: the JWKS's symmetric, private, and encryption
// keys are never used, a key published for another alg does not verify a
// token, and a JWKS that is not JSON makes the keys unavailable.
func TestVerifierKeyFiltering(t *testing.T) {
	iss := authtest.NewIssuer(t)
	priv := iss.NewKey(t, "priv", false)
	enc := iss.NewKey(t, "enc", false)
	rs512 := iss.NewKey(t, "rs512", false)
	iss.PublishJWK(jose.JSONWebKey{Key: []byte("0123456789abcdef0123456789abcdef"), KeyID: "oct", Algorithm: "HS256", Use: "sig"})
	iss.PublishJWK(jose.JSONWebKey{Key: priv.Private, KeyID: "priv", Algorithm: "RS256", Use: "sig"})
	iss.PublishJWK(jose.JSONWebKey{Key: enc.Public, KeyID: "enc", Algorithm: "RS256", Use: "enc"})
	iss.PublishJWK(jose.JSONWebKey{Key: rs512.Public, KeyID: "rs512", Algorithm: "RS512", Use: "sig"})
	v := newVerifier(t, iss, nil)
	claims := iss.Claims("u")
	// The default key's signature under the oct key's kid.
	octKid := *iss.Default
	octKid.ID = "oct"

	cases := map[string]struct {
		token, reason string
	}{
		"symmetric key":       {octKid.Sign(t, claims, nil), "signing key not in the issuer's JWKS"},
		"private key":         {priv.Sign(t, claims, nil), "signing key not in the issuer's JWKS"},
		"encryption key":      {enc.Sign(t, claims, nil), "signing key not in the issuer's JWKS"},
		"key for another alg": {rs512.Sign(t, claims, nil), "signature does not verify"},
	}
	for name, tc := range cases {
		_, err := v.Verify(context.Background(), tc.token, nil)
		if !errors.Is(err, mcpauth.ErrInvalidToken) || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%s: %v; want invalid with %q", name, err, tc.reason)
		}
	}
	if _, err := v.Verify(context.Background(), iss.Token(t, "u"), nil); err != nil {
		t.Errorf("the published signature key next to the skipped ones: %v", err)
	}

	bad := authtest.NewIssuer(t)
	bad.SetJWKSBody("<html>not a key set</html>")
	vb := newVerifier(t, bad, nil)
	if _, err := vb.Verify(context.Background(), bad.Token(t, "u"), nil); !errors.Is(err, auth.ErrUnavailable) {
		t.Errorf("JWKS body that is not JSON: %v, want ErrUnavailable", err)
	}
}
