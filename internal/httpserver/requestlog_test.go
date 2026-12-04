package httpserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
)

const marker = "s3cr3t-marker"

type echoIn struct {
	Q string `json:"q"`
	N int    `json:"n,omitempty"`
}

// stubServer is the papercuts server plus a test tool, echo, and a test
// prompt, greet, both of which return their arguments.
func stubServer() *mcp.Server {
	s := mcpserver.New("test", mcpserver.Options{})
	mcp.AddTool(s, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Q}}}, nil, nil
	})
	s.AddPrompt(&mcp.Prompt{Name: "greet", Arguments: []*mcp.PromptArgument{{Name: "who"}}},
		func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: "hello " + req.Params.Arguments["who"]}},
			}}, nil
		})
	return s
}

// logLines parses the JSON log output.
func logLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line %q: %v", l, err)
		}
		lines = append(lines, m)
	}
	return lines
}

func drain(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRequestLogOnePerRequest(t *testing.T) {
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := newTestServer(t, stubServer(), log)

	type want struct{ method, tool, err string }
	var wants []want
	send := func(body string, w want) {
		drain(t, post(t, base, body))
		wants = append(wants, w)
	}
	send(legacyInitialize, want{method: "initialize"})
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, want{method: "tools/list"})
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"q":"hi"}}}`,
		want{method: "tools/call", tool: "echo"})
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"n":"x"}}}`,
		want{method: "tools/call", tool: "echo", err: "invalid_arguments"})
	send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"missing"}}`,
		want{method: "tools/call", tool: "missing", err: "invalid_params"})
	long := strings.Repeat("x", 500)
	send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"`+long+`"}}`,
		want{method: "tools/call", tool: long[:maxNameLen], err: "invalid_params"})
	send(`{"jsonrpc":"2.0","id":7,"method":"`+long+`"}`,
		want{method: long[:maxNameLen], err: "invalid_request"})
	send(` [{"jsonrpc":"2.0","id":8,"method":"tools/list"},{"jsonrpc":"2.0","id":9,"method":"tools/list"}]`,
		want{err: "batch_not_supported"})

	req, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(legacyInitialize))
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	wants = append(wants, want{err: "forbidden_origin"})

	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}

	var info, health []map[string]any
	for _, l := range logLines(t, out.String()) {
		switch {
		case l["level"] == "INFO":
			info = append(info, l)
		case l["msg"] == "health request":
			health = append(health, l)
		}
	}
	if len(info) != len(wants) {
		t.Fatalf("got %d info lines, want %d (one per MCP request):\n%s", len(info), len(wants), out.String())
	}
	for i, w := range wants {
		l := info[i]
		if l["msg"] != "mcp request" || l["method"] != w.method {
			t.Errorf("line %d: msg %v method %v, want mcp request %q", i, l["msg"], l["method"], w.method)
		}
		if _, ok := l["duration"]; !ok {
			t.Errorf("line %d has no duration: %v", i, l)
		}
		if got, _ := l["tool"].(string); got != w.tool {
			t.Errorf("line %d: tool %q, want %q", i, got, w.tool)
		}
		if got, _ := l["error"].(string); got != w.err {
			t.Errorf("line %d: error %q, want %q", i, got, w.err)
		}
	}
	if len(health) != 2 {
		t.Errorf("got %d debug health lines, want 2:\n%s", len(health), out.String())
	}
	for _, l := range health {
		if l["level"] != "DEBUG" {
			t.Errorf("health line at %v, want DEBUG", l["level"])
		}
	}
}

func TestRequestLogOmitsArguments(t *testing.T) {
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	base := newTestServer(t, stubServer(), log)

	// A successful tools/call.
	if body := drain(t, post(t, base, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"q":"`+marker+`"}}}`)); !strings.Contains(body, marker) {
		t.Fatalf("echo did not return the marker: %s", body)
	}
	// A tools/call that fails validation. The SDK's message quotes the
	// offending value, which is why only the error class is logged.
	if body := drain(t, post(t, base, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"q":"a","n":"`+marker+`"}}}`)); !strings.Contains(body, marker) || !strings.Contains(body, `"isError":true`) {
		t.Fatalf("validation failure did not quote the marker: %s", body)
	}
	// A body that is malformed after the marker.
	resp := post(t, base, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"q":"`+marker+`",,}}}`)
	drain(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed body: status %d, want 400", resp.StatusCode)
	}
	// A prompts/get.
	if body := drain(t, post(t, base, `{"jsonrpc":"2.0","id":4,"method":"prompts/get","params":{"name":"greet","arguments":{"who":"`+marker+`"}}}`)); !strings.Contains(body, marker) {
		t.Fatalf("greet did not return the marker: %s", body)
	}

	if strings.Contains(out.String(), marker) {
		t.Errorf("log output contains the marker:\n%s", out.String())
	}
	lines := logLines(t, out.String())
	if len(lines) != 4 {
		t.Fatalf("got %d log lines, want 4:\n%s", len(lines), out.String())
	}
	for i, w := range []struct{ method, name, err string }{
		{"tools/call", "echo", ""},
		{"tools/call", "echo", "invalid_arguments"},
		{"", "", "parse_error"},
		{"prompts/get", "greet", ""},
	} {
		l := lines[i]
		name, _ := l["tool"].(string)
		if w.method == "prompts/get" {
			name, _ = l["prompt"].(string)
		}
		gotErr, _ := l["error"].(string)
		if l["method"] != w.method || name != w.name || gotErr != w.err {
			t.Errorf("line %d = %v; want method %q, name %q, error %q", i, l, w.method, w.name, w.err)
		}
	}
}

func TestBoundName(t *testing.T) {
	ascii := strings.Repeat("a", maxNameLen)
	for in, want := range map[string]string{
		"tools/call":                     "tools/call",
		ascii:                            ascii,
		ascii + "b":                      ascii,
		ascii[:maxNameLen-1] + "é" + "z": ascii[:maxNameLen-1], // é would straddle the limit
	} {
		if got := boundName(in); got != want {
			t.Errorf("boundName(%q) = %q, want %q", in, got, want)
		}
	}
}
