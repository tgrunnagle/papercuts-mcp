// Package authtest is a test OAuth issuer for the auth tests: an httptest
// server that publishes authorization server metadata and a JWKS, and signs
// access tokens with its keys.
package authtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// Resource is the resource and audience Config uses unless told otherwise.
const Resource = "https://papercuts.example/mcp"

// Key is a signing key, published in the issuer's JWKS or not.
type Key struct {
	ID      string
	Alg     jose.SignatureAlgorithm
	Private any
	Public  any
}

// Issuer is a test authorization server. Its issuer identifier is its URL,
// with no path; it serves /.well-known/oauth-authorization-server and /jwks.
type Issuer struct {
	Server *httptest.Server
	// URL is the issuer identifier.
	URL string

	mu         sync.Mutex
	published  []*Key
	raw        []jose.JSONWebKey
	body       string
	jwksStatus int
	jwksHook   func()
	fetches    atomic.Int64
	// Default signs Sign's tokens; it is published.
	Default *Key
}

// NewIssuer starts an issuer with one published RS256 key, kid "k1".
func NewIssuer(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{jwksStatus: http.StatusOK}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.URL, "jwks_uri": i.URL + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", i.serveJWKS)
	i.Server = httptest.NewServer(mux)
	t.Cleanup(i.Server.Close)
	i.URL = i.Server.URL
	i.Default = i.NewKey(t, "k1", true)
	return i
}

// Config returns an enabled auth configuration for this issuer, with
// Resource as resource and audience.
func (i *Issuer) Config() config.Auth {
	return config.Auth{Enabled: true, Issuer: i.URL, Resource: Resource, Audience: Resource}
}

func (i *Issuer) serveJWKS(w http.ResponseWriter, _ *http.Request) {
	i.fetches.Add(1)
	i.mu.Lock()
	hook := i.jwksHook
	i.mu.Unlock()
	if hook != nil {
		hook()
	}
	i.mu.Lock()
	status := i.jwksStatus
	set := jose.JSONWebKeySet{}
	for _, k := range i.published {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: k.Public, KeyID: k.ID, Algorithm: string(k.Alg), Use: "sig"})
	}
	set.Keys = append(set.Keys, i.raw...)
	body := i.body
	i.mu.Unlock()
	if status != http.StatusOK {
		http.Error(w, "jwks unavailable", status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if body != "" {
		_, _ = w.Write([]byte(body))
		return
	}
	_ = json.NewEncoder(w).Encode(set)
}

// PublishJWK adds k to the JWKS exactly as given: a private, symmetric, or
// encryption key is published as such.
func (i *Issuer) PublishJWK(k jose.JSONWebKey) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.raw = append(i.raw, k)
}

// SetJWKSBody makes /jwks answer body instead of the key set; "" restores
// the key set.
func (i *Issuer) SetJWKSBody(body string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.body = body
}

// NewKey makes an RS256 key with kid id, published in the JWKS when publish
// is true.
func (i *Issuer) NewKey(t testing.TB, id string, publish bool) *Key {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	k := &Key{ID: id, Alg: jose.RS256, Private: priv, Public: &priv.PublicKey}
	if publish {
		i.Publish(k)
	}
	return k
}

// NewECKey makes an ES256 key with kid id, published when publish is true.
func (i *Issuer) NewECKey(t testing.TB, id string, publish bool) *Key {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := &Key{ID: id, Alg: jose.ES256, Private: priv, Public: &priv.PublicKey}
	if publish {
		i.Publish(k)
	}
	return k
}

// Publish adds k to the JWKS.
func (i *Issuer) Publish(k *Key) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.published = append(i.published, k)
}

// SetJWKSStatus makes /jwks answer status (200 serves the keys).
func (i *Issuer) SetJWKSStatus(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.jwksStatus = status
}

// OnJWKS makes /jwks call f before it answers, for a test that holds a fetch
// in flight. Nil removes the hook.
func (i *Issuer) OnJWKS(f func()) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.jwksHook = f
}

// JWKSFetches counts the requests /jwks has received.
func (i *Issuer) JWKSFetches() int64 { return i.fetches.Load() }

// Claims returns a valid access token's claims for subject sub: this issuer,
// audience Resource, expiring in five minutes.
func (i *Issuer) Claims(sub string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": i.URL,
		"sub": sub,
		"aud": Resource,
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	}
}

// Sign signs claims with the default key and typ at+jwt.
func (i *Issuer) Sign(t testing.TB, claims map[string]any) string {
	t.Helper()
	return i.Default.Sign(t, claims, map[jose.HeaderKey]any{jose.HeaderType: "at+jwt"})
}

// Token is a valid access token for sub, signed with the default key.
func (i *Issuer) Token(t testing.TB, sub string) string {
	t.Helper()
	return i.Sign(t, i.Claims(sub))
}

// Sign signs claims with k, its kid, and the extra header fields.
func (k *Key) Sign(t testing.TB, claims map[string]any, header map[jose.HeaderKey]any) string {
	t.Helper()
	opts := &jose.SignerOptions{}
	opts.WithHeader("kid", k.ID)
	for name, v := range header {
		opts.WithHeader(name, v)
	}
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: k.Alg, Key: k.Private}, opts)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	jws, err := s.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}
