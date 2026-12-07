package mcpserver_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/auth"
	"github.com/tgrunnagle/papercuts-mcp/internal/auth/authtest"
	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// bearerTransport adds a bearer token to every request, when it has one, and
// records the WWW-Authenticate header of each 401 response.
type bearerTransport struct {
	token      string
	mu         sync.Mutex
	challenges []string
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		b.mu.Lock()
		b.challenges = append(b.challenges, resp.Header.Get("WWW-Authenticate"))
		b.mu.Unlock()
	}
	return resp, err
}

// TestE2EAuth covers AC3.1: a go-sdk client with a valid token completes the
// handshake and lists the tools; without one it fails on a 401 whose
// challenge names the path-inserted metadata URL.
func TestE2EAuth(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := iss.Config()
	ts := httptest.NewUnstartedServer(nil)
	t.Cleanup(ts.Close)
	ts.Start()
	// The resource is the server's own MCP endpoint, as a client would be
	// configured with it.
	cfg.Resource = ts.URL + "/mcp"
	cfg.Audience = cfg.Resource
	v, err := auth.New(context.Background(), cfg, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := httpserver.NewHandler(httpserver.Options{
		MCP:            mcpserver.New("test", mcpserver.Options{}),
		AllowedOrigins: []string{"http://localhost:*", "http://127.0.0.1:*"},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Ping:           func(context.Context) error { return nil },
		Migrations:     func(context.Context) (migrations.State, error) { return migrations.State{}, nil },
		Auth:           cfg,
		Verifier:       v.Verify,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = h

	connect := func(token string) (*mcp.ClientSession, *bearerTransport, error) {
		bt := &bearerTransport{token: token}
		client := mcp.NewClient(&mcp.Implementation{Name: "e2e-auth", Version: "1"}, nil)
		cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
			Endpoint:   cfg.Resource,
			HTTPClient: &http.Client{Transport: bt},
		}, nil)
		return cs, bt, err
	}

	claims := iss.Claims("user-42")
	claims["aud"] = cfg.Resource
	cs, _, err := connect(iss.Sign(t, claims))
	if err != nil {
		t.Fatalf("connect with a valid token: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	tools := listTools(t, cs)
	for _, name := range append(slices.Clone(readTools), writeTools...) {
		if _, ok := tools[name]; !ok {
			t.Errorf("tools/list with a valid token has no %s", name)
		}
	}

	anon, bt, err := connect("")
	if err == nil {
		_ = anon.Close()
		t.Fatal("connect without a token succeeded")
	}
	want := `resource_metadata="` + strings.TrimSuffix(ts.URL, "/") + `/.well-known/oauth-protected-resource/mcp"`
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if len(bt.challenges) == 0 || !strings.Contains(bt.challenges[0], want) {
		t.Errorf("401 challenges %q; want the first to contain %s", bt.challenges, want)
	}
}
