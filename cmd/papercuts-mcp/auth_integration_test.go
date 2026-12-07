//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth/authtest"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// authServeEnv is a serve environment with auth enabled for issuer, over a
// fresh database.
func authServeEnv(t *testing.T, issuer string) map[string]string {
	t.Helper()
	return map[string]string{
		"PAPERCUTS_DATABASE_URL":  testdb.EmptyURL(t),
		"EMBEDDING_ENABLED":       "false",
		"PAPERCUTS_AUTH_ENABLED":  "true",
		"PAPERCUTS_AUTH_ISSUER":   issuer,
		"PAPERCUTS_AUTH_RESOURCE": "https://papercuts.example/mcp",
	}
}

// TestServeAuthDiscoveryFails covers AC1.4: an issuer whose metadata
// answers 500, hangs past the discovery budget, or names another issuer
// stops serve with exit 1 before it listens, naming the issuer URL.
func TestServeAuthDiscoveryFails(t *testing.T) {
	old := discoveryTimeout
	t.Cleanup(func() { discoveryTimeout = old })
	discoveryTimeout = 500 * time.Millisecond

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(hanging.Close)
	mismatched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": "https://elsewhere.example", "jwks_uri": "https://elsewhere.example/keys"})
	}))
	t.Cleanup(mismatched.Close)

	for name, issuer := range map[string]string{"500": failing.URL, "hangs": hanging.URL, "mismatched issuer": mismatched.URL} {
		t.Run(name, func(t *testing.T) {
			// The environment starts the test database, which must not count
			// against the discovery budget.
			env := authServeEnv(t, issuer)
			start := time.Now()
			code, stderr, listened := serveUntilListen(t, env)
			if code != exitError || listened {
				t.Errorf("exit %d, listened %v; want exit 1 before listening (stderr %q)", code, listened, stderr)
			}
			if !strings.Contains(stderr, "PAPERCUTS_AUTH_ISSUER="+issuer) {
				t.Errorf("stderr %q does not name the issuer %s", stderr, issuer)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("serve took %s to fail; the discovery budget is %s", d, discoveryTimeout)
			}
		})
	}

	// A reachable issuer lets serve reach its listener.
	iss := authtest.NewIssuer(t)
	code, stderr, listened := serveUntilListen(t, authServeEnv(t, iss.URL))
	if !listened || !strings.Contains(stderr, "bearer token authentication enabled") {
		t.Errorf("valid issuer: exit %d, listened %v, stderr %q; want serve to reach its listener", code, listened, stderr)
	}
}
