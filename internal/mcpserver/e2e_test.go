package mcpserver_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// connect serves the papercuts server, with no tool dependencies, through
// httpserver's handler on an httptest server and connects a go-sdk client
// with default options over streamable HTTP. originHeaders counts the
// requests that carried an Origin header.
func connect(t *testing.T) (cs *mcp.ClientSession, originHeaders *atomic.Int64) {
	t.Helper()
	return connectWith(t, mcpserver.Options{})
}

// connectWith is connect for a server whose tools call opts.
func connectWith(t *testing.T, opts mcpserver.Options) (cs *mcp.ClientSession, originHeaders *atomic.Int64) {
	t.Helper()
	h, err := httpserver.NewHandler(httpserver.Options{
		MCP:            mcpserver.New("test", opts),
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

// listTools returns the listed tools by name.
func listTools(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		tools[tool.Name] = tool
	}
	return tools
}

// readTools are the read tools of docs/design/mvp.md § 8.3.
var readTools = []string{mcpserver.SearchToolName, mcpserver.GetToolName}

// TestE2EReadToolsListed covers AC1.1.
func TestE2EReadToolsListed(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range readTools {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tools/list has no %s", name)
			continue
		}
		if tool.Description == "" {
			t.Errorf("%s has no description", name)
		}
		for what, schema := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			m, ok := schema.(map[string]any)
			if !ok || m["type"] != "object" || len(asMap(m["properties"])) == 0 {
				t.Errorf("%s %s schema = %v, want an object schema with properties", name, what, schema)
			}
		}
	}
}

// TestE2EReadToolAnnotations covers AC1.2.
func TestE2EReadToolAnnotations(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range readTools {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("tools/list has no %s", name)
		}
		a := tool.Annotations
		if a == nil {
			t.Errorf("%s has no annotations", name)
			continue
		}
		if !a.ReadOnlyHint || !a.IdempotentHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
			t.Errorf("%s annotations: readOnlyHint %v, idempotentHint %v, openWorldHint %v; want true, true, false",
				name, a.ReadOnlyHint, a.IdempotentHint, a.OpenWorldHint)
		}
	}
}

// TestE2ESearchSchema covers AC1.3.
func TestE2ESearchSchema(t *testing.T) {
	cs, _ := connect(t)
	tool, ok := listTools(t, cs)[mcpserver.SearchToolName]
	if !ok {
		t.Fatalf("tools/list has no %s", mcpserver.SearchToolName)
	}
	schema := asMap(tool.InputSchema)
	props := asMap(schema["properties"])
	want := []string{"query", "state", "resolution", "context_filter", "context_prefer", "severity_min",
		"seen_since", "resolved_since", "sort", "limit", "cursor"}
	var got []string
	for k := range props {
		got = append(got, k)
	}
	slices.Sort(got)
	sorted := slices.Sorted(slices.Values(want))
	if !slices.Equal(got, sorted) {
		t.Errorf("input properties = %v, want %v", got, sorted)
	}
	if req, ok := schema["required"]; ok && len(req.([]any)) > 0 {
		t.Errorf("required = %v, want none", req)
	}
	for prop, values := range map[string][]any{
		"state": {"active", "inactive", "any"},
		"sort":  {"last_seen", "occurrences", "severity", "created", "resolved"},
	} {
		if got := asMap(props[prop])["enum"]; !reflect.DeepEqual(got, values) {
			t.Errorf("%s enum = %v, want %v", prop, got, values)
		}
	}
	for _, prop := range []string{"seen_since", "resolved_since"} {
		p := asMap(props[prop])
		if p["type"] != "string" || p["format"] != "date-time" {
			t.Errorf("%s = %v, want a string with format date-time", prop, p)
		}
	}
	for _, prop := range []string{"context_filter", "context_prefer"} {
		if typ := asMap(props[prop])["type"]; typ != "object" {
			t.Errorf("%s type = %v, want object", prop, typ)
		}
	}
	if typ := asMap(props["limit"])["type"]; typ != "integer" {
		t.Errorf("limit type = %v, want integer", typ)
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
