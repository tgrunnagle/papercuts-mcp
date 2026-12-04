//go:build integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// syncBuffer is a bytes.Buffer safe for serve's logger and the test to share.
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

// running is a serve started by startServe.
type running struct {
	addr     string
	signal   context.CancelFunc // stands in for SIGTERM
	entered  chan struct{}      // receives when the slow tool starts
	release  chan struct{}      // closed by finish to let the slow tool return
	once     sync.Once
	exitCode chan int
	stderr   *syncBuffer
}

// finish lets the slow tool return.
func (r *running) finish() { r.once.Do(func() { close(r.release) }) }

// startServe runs serve on a loopback port over a fresh database, with a
// test tool, slow, that blocks until release is closed. It replaces serve's
// signal, listen, and MCP server seams for the rest of the test.
func startServe(t *testing.T, drain time.Duration) *running {
	t.Helper()
	r := &running{
		entered:  make(chan struct{}, 1),
		release:  make(chan struct{}),
		exitCode: make(chan int, 1),
		stderr:   &syncBuffer{},
	}
	t.Cleanup(r.finish)

	sigCtx, trigger := context.WithCancel(context.Background())
	r.signal = trigger
	addrc := make(chan net.Addr, 1)
	oldSignal, oldListening, oldNew, oldDrain := shutdownSignal, listening, newMCPServer, shutdownTimeout
	t.Cleanup(func() {
		trigger()
		shutdownSignal, listening, newMCPServer, shutdownTimeout = oldSignal, oldListening, oldNew, oldDrain
	})
	shutdownSignal = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }
	listening = func(a net.Addr) { addrc <- a }
	shutdownTimeout = drain
	newMCPServer = func(v string) *mcp.Server {
		s := mcpserver.New(v)
		mcp.AddTool(s, &mcp.Tool{Name: "slow"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			r.entered <- struct{}{}
			<-r.release
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow done"}}}, nil, nil
		})
		return s
	}

	kv := map[string]string{
		"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t),
		"PAPERCUTS_HTTP_ADDR":    fmt.Sprintf("127.0.0.1:%d", closedPort(t)),
	}
	go func() { r.exitCode <- run([]string{"serve"}, lookupOf(kv), io.Discard, r.stderr) }()
	select {
	case a := <-addrc:
		r.addr = a.String()
	case code := <-r.exitCode:
		t.Fatalf("serve exited %d before listening: %s", code, r.stderr.String())
	case <-time.After(time.Minute):
		t.Fatal("serve did not start listening")
	}
	return r
}

type callResult struct {
	status int
	body   string
	err    error
}

// callSlow starts a tools/call of slow and waits until the tool is running.
func (r *running) callSlow(t *testing.T) <-chan callResult {
	t.Helper()
	done := make(chan callResult, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, "http://"+r.addr+"/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow","arguments":{}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- callResult{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		done <- callResult{status: resp.StatusCode, body: string(b), err: err}
	}()
	select {
	case <-r.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the slow tool did not start")
	}
	return done
}

func (r *running) wait(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.exitCode:
		return code
	case <-time.After(time.Minute):
		t.Fatalf("serve did not exit: %s", r.stderr.String())
		return 0
	}
}

// refused waits until a new connection to addr fails.
func refused(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return
		}
		_ = c.Close()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("new connections to %s are still accepted after the signal", addr)
}

func TestServeGracefulShutdown(t *testing.T) {
	r := startServe(t, 30*time.Second)
	inFlight := r.callSlow(t)
	r.signal()
	refused(t, r.addr)
	if strings.Contains(r.stderr.String(), "database pool closed") {
		t.Fatal("the pool closed while a request was in flight")
	}
	r.finish()

	res := <-inFlight
	if res.err != nil || res.status != http.StatusOK || !strings.Contains(res.body, "slow done") {
		t.Errorf("in-flight request: status %d, body %q, err %v; want its normal response", res.status, res.body, res.err)
	}
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d, want 0: %s", code, r.stderr.String())
	}
	log := r.stderr.String()
	drained, closed := strings.Index(log, "HTTP server drained"), strings.Index(log, "database pool closed")
	if drained < 0 || closed < 0 || closed < drained {
		t.Errorf("want the drain logged before the pool close:\n%s", log)
	}
}

func TestServeShutdownTimeout(t *testing.T) {
	r := startServe(t, 200*time.Millisecond)
	inFlight := r.callSlow(t)
	start := time.Now()
	r.signal()
	code := r.wait(t)
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("serve took %s to exit after the drain timeout", elapsed)
	}
	if code == 0 {
		t.Errorf("serve exited 0 after abandoning a request, want non-zero")
	}
	log := r.stderr.String()
	if !strings.Contains(log, "requests still in flight") || !strings.Contains(log, "drain timeout") {
		t.Errorf("want the abandoned drain reported:\n%s", log)
	}
	if !strings.Contains(log, "database pool closed") {
		t.Errorf("want the pool closed after the timeout:\n%s", log)
	}
	if res := <-inFlight; res.err == nil && strings.Contains(res.body, "slow done") {
		t.Errorf("the abandoned request completed normally: %q", res.body)
	}
}

func TestServeBindFailureExits(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	addr := l.Addr().String()
	var stderr syncBuffer
	code := run([]string{"serve"}, lookupOf(map[string]string{
		"PAPERCUTS_DATABASE_URL": testdb.EmptyURL(t),
		"PAPERCUTS_HTTP_ADDR":    addr,
	}), io.Discard, &stderr)
	if code == 0 {
		t.Fatalf("serve on an occupied port exited 0")
	}
	if out := stderr.String(); !strings.Contains(out, "cannot listen on "+addr) {
		t.Errorf("stderr %q does not name the address %s", out, addr)
	}
}
