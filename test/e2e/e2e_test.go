//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serverName is the name the deployed server reports in the handshake.
const serverName = "papercuts-mcp"

// baseURL returns the deployed instance's URL from PAPERCUTS_E2E_URL, and
// fails the test when it is unset. Every test calls it first.
func baseURL(t *testing.T) string {
	t.Helper()
	u := strings.TrimRight(os.Getenv("PAPERCUTS_E2E_URL"), "/")
	if u == "" {
		t.Fatal("PAPERCUTS_E2E_URL is not set: the e2e tests drive a deployed instance; run them with task test:e2e")
	}
	return u
}

func TestReadyz(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"/readyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /readyz status = %d, want 200", resp.StatusCode)
	}
}

func TestMCPHandshake(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect to %s/mcp: %v", u, err)
	}
	defer func() { _ = cs.Close() }()

	res := cs.InitializeResult()
	if res == nil || res.ServerInfo == nil {
		t.Fatalf("handshake result = %+v, want server info", res)
	}
	if res.ServerInfo.Name != serverName {
		t.Errorf("server name = %q, want %q", res.ServerInfo.Name, serverName)
	}
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Errorf("tools/list: %v", err)
	}
}

// TestReadTools calls the read tools on the deployed server: the instance's
// database is empty, so a search with a context_filter on repo_name returns
// no results, and a get of an id that does not exist is an isError naming it.
func TestReadTools(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect to %s/mcp: %v", u, err)
	}
	defer func() { _ = cs.Close() }()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	listed := map[string]bool{}
	for _, tool := range tools.Tools {
		listed[tool.Name] = true
	}
	for _, name := range []string{"papercuts_search", "papercuts_get"} {
		if !listed[name] {
			t.Errorf("tools/list has no %s", name)
		}
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "papercuts_search", Arguments: map[string]any{
		"query": "docker", "context_filter": map[string]any{"repo_name": "org/repo"},
	}})
	if err != nil {
		t.Fatalf("papercuts_search: %v", err)
	}
	out, _ := res.StructuredContent.(map[string]any)
	if res.IsError || out == nil {
		t.Fatalf("papercuts_search: isError %v, structuredContent %v", res.IsError, res.StructuredContent)
	}
	if results, ok := out["results"].([]any); !ok || len(results) != 0 {
		t.Errorf("papercuts_search results = %v, want none from an empty database", out["results"])
	}
	// The deploy targets set EMBEDDING_ENABLED=false.
	if d, _ := out["degraded"].([]any); len(d) != 1 || d[0] != "vector" {
		t.Errorf("papercuts_search degraded = %v, want [vector] with embeddings disabled", out["degraded"])
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "papercuts_get", Arguments: map[string]any{"ids": []int64{424242}}})
	if err != nil {
		t.Fatalf("papercuts_get: %v", err)
	}
	if !res.IsError || len(res.Content) != 1 {
		t.Fatalf("papercuts_get of a missing id: isError %v, %d content blocks; want an isError", res.IsError, len(res.Content))
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); !ok || !strings.Contains(tc.Text, "424242") {
		t.Errorf("papercuts_get of a missing id: %v, want a message naming 424242", res.Content[0])
	}
}
