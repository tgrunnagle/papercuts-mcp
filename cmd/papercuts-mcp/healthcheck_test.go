package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// healthzServer starts a loopback server whose /healthz runs h, and returns
// its port.
func healthzServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func okHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func TestHealthcheckExitsZeroOnOK(t *testing.T) {
	port := healthzServer(t, okHandler)
	code, stdout, stderr := runWith([]string{"healthcheck"}, map[string]string{"PAPERCUTS_HTTP_ADDR": "127.0.0.1:" + port})
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("healthcheck = %d, stdout %q, stderr %q; want exit 0 and no output", code, stdout, stderr)
	}
}

func TestHealthcheckDialsLoopbackForUnspecifiedHost(t *testing.T) {
	for addr, want := range map[string]string{
		"0.0.0.0:8080":     "http://127.0.0.1:8080/healthz",
		"[::]:8080":        "http://127.0.0.1:8080/healthz",
		":8080":            "http://127.0.0.1:8080/healthz",
		"127.0.0.1:9000":   "http://127.0.0.1:9000/healthz",
		"[::1]:9000":       "http://[::1]:9000/healthz",
		"localhost:9000":   "http://localhost:9000/healthz",
		"192.168.1.5:9000": "http://192.168.1.5:9000/healthz",
	} {
		if got := healthzURL(addr); got != want {
			t.Errorf("healthzURL(%q) = %q, want %q", addr, got, want)
		}
	}

	// The same through the command, against a server on 127.0.0.1 only.
	port := healthzServer(t, okHandler)
	for _, addr := range []string{"0.0.0.0:" + port, "[::]:" + port, ":" + port} {
		code, _, stderr := runWith([]string{"healthcheck"}, map[string]string{"PAPERCUTS_HTTP_ADDR": addr})
		if code != 0 {
			t.Errorf("healthcheck with %s = %d, stderr %q; want 0", addr, code, stderr)
		}
	}
}

func TestHealthcheckExitsNonZeroOnFailure(t *testing.T) {
	old := healthcheckTimeout
	healthcheckTimeout = 200 * time.Millisecond
	t.Cleanup(func() { healthcheckTimeout = old })

	// A port nothing listens on: listen, note the port, close.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closedPort, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()

	unavailable := healthzServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	release := make(chan struct{})
	slow := healthzServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })

	for _, tc := range []struct {
		name, port, cause string
	}{
		{"nothing listening", closedPort, "refused"},
		{"non-200", unavailable, "status 503, want 200"},
		{"no response", slow, "no response within 200ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			code, stdout, stderr := runWith([]string{"healthcheck"}, map[string]string{"PAPERCUTS_HTTP_ADDR": "127.0.0.1:" + tc.port})
			if code != 1 || stdout != "" {
				t.Errorf("exit %d, stdout %q; want exit 1 and no stdout", code, stdout)
			}
			url := "http://127.0.0.1:" + tc.port + "/healthz"
			if strings.Count(stderr, "\n") != 1 || !strings.HasSuffix(stderr, "\n") ||
				!strings.Contains(stderr, url) || !strings.Contains(stderr, tc.cause) {
				t.Errorf("stderr = %q; want one line naming %s and %q", stderr, url, tc.cause)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("took %s; the timeout is not enforced", d)
			}
		})
	}
}

func TestHealthcheckTimeoutIsThreeSeconds(t *testing.T) {
	if healthcheckTimeout != 3*time.Second {
		t.Errorf("healthcheckTimeout = %s, want 3s", healthcheckTimeout)
	}
}

func TestHealthcheckNeedsOnlyHTTPAddr(t *testing.T) {
	port := healthzServer(t, okHandler)
	// No database URL and invalid values for variables other subcommands
	// validate: healthcheck reads none of them.
	kv := map[string]string{
		"PAPERCUTS_HTTP_ADDR":  "127.0.0.1:" + port,
		"PAPERCUTS_LOG_LEVEL":  "loud",
		"EMBEDDING_DIMENSIONS": "abc",
		"EMBEDDING_ENABLED":    "maybe",
		"PAPERCUTS_REDACT":     "nope",
	}
	if code, stdout, stderr := runWith([]string{"healthcheck"}, kv); code != 0 || stdout != "" || stderr != "" {
		t.Errorf("healthcheck = %d, stdout %q, stderr %q; want exit 0 and no output", code, stdout, stderr)
	}

	for _, bad := range []string{"nope", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:99999", ""} {
		code, stdout, stderr := runWith([]string{"healthcheck"}, map[string]string{"PAPERCUTS_HTTP_ADDR": bad})
		if code != 1 || stdout != "" || !strings.Contains(stderr, "PAPERCUTS_HTTP_ADDR") || strings.Count(stderr, "\n") != 1 {
			t.Errorf("PAPERCUTS_HTTP_ADDR=%q: exit %d, stdout %q, stderr %q; want exit 1 and one line naming the variable", bad, code, stdout, stderr)
		}
	}
}

func TestHealthcheckUsageErrorsExitOne(t *testing.T) {
	for _, args := range [][]string{{"healthcheck", "extra"}, {"healthcheck", "-bogus"}} {
		code, stdout, stderr := runWith(args, map[string]string{"PAPERCUTS_HTTP_ADDR": "127.0.0.1:1"})
		if code != 1 || stdout != "" || stderr == "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 1 (never 2, which Docker reserves) and a message", args, code, stdout, stderr)
		}
	}
	if code, _, _ := runWith([]string{"healthcheck", "-h"}, nil); code != 0 {
		t.Errorf("healthcheck -h = %d, want 0", code)
	}
}

func TestHealthcheckDefaultAddr(t *testing.T) {
	old := healthcheckTimeout
	healthcheckTimeout = 200 * time.Millisecond
	t.Cleanup(func() { healthcheckTimeout = old })

	// With PAPERCUTS_HTTP_ADDR unset the probe goes to the default address.
	// Something may listen there on a developer's machine, so only a failure
	// is checked: it must name the default URL.
	code, _, stderr := runWith([]string{"healthcheck"}, nil)
	if code != 0 && !strings.Contains(stderr, "http://127.0.0.1:8080/healthz") {
		t.Errorf("healthcheck with PAPERCUTS_HTTP_ADDR unset: exit %d, stderr %q; want it to probe http://127.0.0.1:8080/healthz", code, stderr)
	}
	if got := healthzURL("127.0.0.1:8080"); got != "http://127.0.0.1:8080/healthz" {
		t.Errorf("healthzURL(default) = %q", got)
	}
}
