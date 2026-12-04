package mcpserver_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// connect serves the papercuts server through httpserver's handler on an
// httptest server and connects a go-sdk client with default options over
// streamable HTTP. originHeaders counts the requests that carried an Origin
// header.
func connect(t *testing.T) (cs *mcp.ClientSession, originHeaders *atomic.Int64) {
	t.Helper()
	h, err := httpserver.NewHandler(httpserver.Options{
		MCP:            mcpserver.New("test"),
		AllowedOrigins: []string{"http://localhost:*", "http://127.0.0.1:*"},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Ping:           func(context.Context) error { return nil },
		Migrations:     func(context.Context) (migrations.State, error) { return migrations.State{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	originHeaders = new(atomic.Int64)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Origin"]; ok {
			originHeaders.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil)
	cs, err = client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, originHeaders
}

func TestE2EHandshakeDiscover(t *testing.T) {
	cs, originHeaders := connect(t)
	res := cs.InitializeResult()
	if res == nil {
		t.Fatal("no handshake result")
	}
	// A default go-sdk client negotiates 2026-07-28 or later through
	// server/discover and never sends initialize.
	if res.ProtocolVersion < "2026-07-28" {
		t.Errorf("protocol version %q; want 2026-07-28 or later, the server/discover path", res.ProtocolVersion)
	}
	if res.ServerInfo == nil || res.ServerInfo.Name != mcpserver.Name {
		t.Errorf("server info = %+v, want name %q", res.ServerInfo, mcpserver.Name)
	}
	if res.Instructions == "" || res.Instructions != mcpserver.Instructions {
		t.Errorf("instructions = %q, want the § 8.2 text", res.Instructions)
	}
	if n := originHeaders.Load(); n != 0 {
		t.Errorf("%d requests carried an Origin header; the go-sdk client sends none", n)
	}
}

func TestE2EToolsListSucceeds(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(res.Tools) != 0 {
		t.Errorf("tools/list returned %d tools, want none before the tool issues land", len(res.Tools))
	}
}
