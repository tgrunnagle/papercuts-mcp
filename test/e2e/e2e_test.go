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
