package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

func TestDiscoveryURLs(t *testing.T) {
	cases := map[string][]string{
		"https://idp.example/realms/x": {
			"https://idp.example/.well-known/oauth-authorization-server/realms/x",
			"https://idp.example/.well-known/openid-configuration/realms/x",
			"https://idp.example/realms/x/.well-known/openid-configuration",
		},
		"https://idp.example": {
			"https://idp.example/.well-known/oauth-authorization-server",
			"https://idp.example/.well-known/openid-configuration",
		},
		"https://idp.example/": {
			"https://idp.example/.well-known/oauth-authorization-server",
			"https://idp.example/.well-known/openid-configuration",
		},
	}
	for issuer, want := range cases {
		got, err := auth.DiscoveryURLs(issuer)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("DiscoveryURLs(%q) = %q, %v; want %q", issuer, got, err, want)
		}
	}
}

// issuerServing starts a server whose issuer is its URL plus path, and which
// serves the metadata document only at the well-known path serve, built from
// the issuer the same way. Every other path is 404.
func issuerServing(t *testing.T, path string, serve func(issuer string) string) string {
	t.Helper()
	var issuer string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != serve(issuer) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/keys"})
	}))
	t.Cleanup(ts.Close)
	issuer = ts.URL + path
	return issuer
}

// TestDiscoveryOrder covers AC1.5: an issuer with a path is found whichever
// one of the three documents it publishes, and one without a path by either
// of its two.
func TestDiscoveryOrder(t *testing.T) {
	cases := map[string]struct {
		path  string
		serve func(issuer string) string
	}{
		"path-inserted oauth-authorization-server only": {"/realms/x", func(string) string {
			return "/.well-known/oauth-authorization-server/realms/x"
		}},
		"path-inserted openid-configuration only": {"/realms/x", func(string) string {
			return "/.well-known/openid-configuration/realms/x"
		}},
		"appended openid-configuration only": {"/realms/x", func(string) string {
			return "/realms/x/.well-known/openid-configuration"
		}},
		"no path, oauth-authorization-server": {"", func(string) string {
			return "/.well-known/oauth-authorization-server"
		}},
		"no path, openid-configuration": {"", func(string) string {
			return "/.well-known/openid-configuration"
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			issuer := issuerServing(t, tc.path, tc.serve)
			md, err := auth.Discover(context.Background(), http.DefaultClient, issuer)
			if err != nil {
				t.Fatalf("Discover: %v", err)
			}
			if md.Issuer != issuer || md.JWKSURI != issuer+"/keys" {
				t.Errorf("metadata = %+v", md)
			}
		})
	}
}

func TestDiscoverFails(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	mismatched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": "https://elsewhere.example", "jwks_uri": "https://elsewhere.example/keys"})
	}))
	t.Cleanup(mismatched.Close)
	var plainJWKS string
	insecureJWKS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": plainJWKS, "jwks_uri": "http://keys.example/jwks"})
	}))
	t.Cleanup(insecureJWKS.Close)
	plainJWKS = insecureJWKS.URL
	hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(hanging.Close)

	// Only the hanging case needs a short budget; the others get a generous
	// one, so a slow runner cannot turn them into a budget failure.
	cases := map[string]struct {
		issuer string
		budget time.Duration
		want   string
	}{
		"500 everywhere":         {failing.URL, 30 * time.Second, "no authorization server metadata found"},
		"mismatched issuer":      {mismatched.URL, 30 * time.Second, `names issuer "https://elsewhere.example"`},
		"non-loopback http jwks": {insecureJWKS.URL, 30 * time.Second, "no usable jwks_uri"},
		"hangs":                  {hanging.URL, 200 * time.Millisecond, "within the discovery budget"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.budget)
			defer cancel()
			_, err := auth.Discover(ctx, http.DefaultClient, tc.issuer)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Discover = %v; want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestResourceMetadata(t *testing.T) {
	cfg := config.Auth{
		Enabled: true, Issuer: "https://idp.example", Resource: "https://h.example/papercuts/mcp",
		Audience: "api://papercuts", Scopes: []string{"papercuts"},
	}
	got := auth.ResourceMetadata(cfg)
	want := &oauthex.ProtectedResourceMetadata{
		Resource:               "https://h.example/papercuts/mcp",
		AuthorizationServers:   []string{"https://idp.example"},
		ScopesSupported:        []string{"papercuts"},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "papercuts-mcp",
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Errorf("metadata = %s, want %s", gb, wb)
	}
	if p := auth.MetadataPath(cfg.Resource); p != "/.well-known/oauth-protected-resource/papercuts/mcp" {
		t.Errorf("MetadataPath = %q", p)
	}
	if u := auth.MetadataURL(cfg.Resource); u != "https://h.example/.well-known/oauth-protected-resource/papercuts/mcp" {
		t.Errorf("MetadataURL = %q", u)
	}
	cfg.Scopes = nil
	if b, _ := json.Marshal(auth.ResourceMetadata(cfg)); strings.Contains(string(b), "scopes_supported") {
		t.Errorf("metadata without scopes = %s; want no scopes_supported", b)
	}
}
