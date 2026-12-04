package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// syncBuffer is a bytes.Buffer safe for a logger and a test to share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func readyStubs() (func(context.Context) error, func(context.Context) (migrations.State, error)) {
	return func(context.Context) error { return nil },
		func(context.Context) (migrations.State, error) { return migrations.State{}, nil }
}

// newTestServer serves NewHandler over srv (mcpserver.New when nil) with the
// default origins, ready stubs, and log, and returns its base URL.
func newTestServer(t *testing.T, srv *mcp.Server, log *slog.Logger) string {
	t.Helper()
	if srv == nil {
		srv = mcpserver.New("test", mcpserver.Options{})
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	ping, state := readyStubs()
	h, err := NewHandler(Options{MCP: srv, AllowedOrigins: defaultOrigins, Logger: log, Ping: ping, Migrations: state})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts.URL
}

// post sends one raw JSON-RPC body to /mcp the way a streamable HTTP client
// does, without a session header.
func post(t *testing.T, base, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// rpcResult decodes the JSON-RPC response in resp, sent as JSON or as one
// event-stream message, into result.
func rpcResult(t *testing.T, resp *http.Response, result any) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	payload := body
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		payload = nil
		for _, line := range strings.Split(string(body), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				payload = []byte(data)
				break
			}
		}
	}
	var msg struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		t.Fatalf("decode response %q: %v", body, err)
	}
	if msg.Error != nil {
		t.Fatalf("JSON-RPC error: %s", msg.Error.Message)
	}
	if err := json.Unmarshal(msg.Result, result); err != nil {
		t.Fatalf("decode result %s: %v", msg.Result, err)
	}
}

const legacyInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"legacy","version":"1"}}}`

func TestLegacyInitialize(t *testing.T) {
	resp := post(t, newTestServer(t, nil, nil), legacyInitialize)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	rpcResult(t, resp, &res)
	if res.ProtocolVersion != "2025-06-18" {
		t.Errorf("protocolVersion = %q, want 2025-06-18", res.ProtocolVersion)
	}
	if res.ServerInfo.Name != "papercuts-mcp" {
		t.Errorf("serverInfo.name = %q, want papercuts-mcp", res.ServerInfo.Name)
	}
	if res.Instructions != mcpserver.Instructions {
		t.Errorf("instructions = %q, want the § 8.2 text", res.Instructions)
	}
}

func TestStatelessNoSessionHeader(t *testing.T) {
	base := newTestServer(t, nil, nil)
	for i, body := range []string{legacyInitialize, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`} {
		resp := post(t, base, body)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("request %d: status %d, want 200", i+1, resp.StatusCode)
		}
		if v, ok := resp.Header["Mcp-Session-Id"]; ok {
			t.Errorf("request %d: response sets Mcp-Session-Id %q", i+1, v)
		}
		var res map[string]any
		rpcResult(t, resp, &res)
	}
}

func TestMCPGetDeleteNotAllowed(t *testing.T) {
	base := newTestServer(t, nil, nil)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, err := http.NewRequest(method, base+"/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /mcp: status %d, want 405", method, resp.StatusCode)
		}
	}
}

func TestHealthz(t *testing.T) {
	resp, err := http.Get(newTestServer(t, nil, nil) + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d, want 200", resp.StatusCode)
	}
}

func TestReadyzStates(t *testing.T) {
	failing := func(context.Context) error { return io.ErrUnexpectedEOF }
	cases := []struct {
		name  string
		ping  func(context.Context) error
		state migrations.State
		err   error
		code  int
		body  string
	}{
		{"ready", nil, migrations.State{}, nil, http.StatusOK, "ready"},
		{"ping fails", failing, migrations.State{}, nil, http.StatusServiceUnavailable, "ping"},
		{"state fails", nil, migrations.State{}, io.ErrUnexpectedEOF, http.StatusServiceUnavailable, "migration state"},
		{"pending", nil, migrations.State{Pending: []int64{2}}, nil, http.StatusServiceUnavailable, "0002 are pending"},
		{"newer", nil, migrations.State{Unknown: []int64{9}}, nil, http.StatusServiceUnavailable, "0009 applied, which this binary does not include"},
	}
	for _, tc := range cases {
		ping, _ := readyStubs()
		if tc.ping != nil {
			ping = tc.ping
		}
		st, err := tc.state, tc.err
		rr := httptest.NewRecorder()
		readyz(ping, func(context.Context) (migrations.State, error) { return st, err })(rr, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rr.Code != tc.code || !strings.Contains(rr.Body.String(), tc.body) {
			t.Errorf("%s: %d %q, want %d containing %q", tc.name, rr.Code, rr.Body.String(), tc.code, tc.body)
		}
		if strings.Contains(rr.Body.String(), io.ErrUnexpectedEOF.Error()) {
			t.Errorf("%s: body quotes the underlying error: %q", tc.name, rr.Body.String())
		}
	}
}

func TestBatchRefused(t *testing.T) {
	base := newTestServer(t, stubServer(), slog.New(slog.DiscardHandler))
	for _, body := range []string{
		`[{"jsonrpc":"2.0","id":1,"method":"tools/list"}]`,
		" \r\n\t[" + `{"jsonrpc":"2.0","id":1,"method":"tools/list"}]`,
	} {
		resp := post(t, base, body)
		got := drain(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(got, "batches are not supported") {
			t.Errorf("batch %q: status %d, body %q; want 400 refusing the batch", body, resp.StatusCode, got)
		}
	}
	// Leading whitespace before a single message is still served.
	resp := post(t, base, "\n  "+`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if got := drain(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(got, `"tools"`) {
		t.Errorf("single message after whitespace: status %d, body %q; want served", resp.StatusCode, got)
	}
}
