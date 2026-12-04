package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// defaultOrigins is the PAPERCUTS_ALLOWED_ORIGINS default.
var defaultOrigins = []string{"http://localhost:*", "http://127.0.0.1:*"}

// originStatus POSTs to a checkOrigin-wrapped handler with the given Origin
// header ("" sends none) and reports the status and whether the wrapped
// handler ran.
func originStatus(t *testing.T, allowed []string, origin string) (status int, invoked bool) {
	t.Helper()
	var values []string
	if origin != "" {
		values = []string{origin}
	}
	return originHeaders(t, allowed, values)
}

// originHeaders is originStatus with one Origin header per value; nil sends
// none, and []string{""} sends one that is empty.
func originHeaders(t *testing.T, allowed, values []string) (status int, invoked bool) {
	t.Helper()
	p, err := newOriginPolicy(allowed)
	if err != nil {
		t.Fatal(err)
	}
	h := checkOrigin(p, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { invoked = true }))
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
	for _, v := range values {
		req.Header.Add("Origin", v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, invoked
}

func TestOriginMalformedHeaders(t *testing.T) {
	for _, values := range [][]string{
		{""},
		{"http://localhost:5173", "http://localhost:5173"},
		{"http://localhost:5173", "https://evil.example"},
		{"https://evil.example", "http://localhost:5173"},
		{"", "http://localhost:5173"},
	} {
		if status, invoked := originHeaders(t, defaultOrigins, values); status != http.StatusForbidden || invoked {
			t.Errorf("Origin headers %q: status %d, handler invoked %v; want 403 and not invoked", values, status, invoked)
		}
	}
}

func TestOriginAllowedDefaults(t *testing.T) {
	for _, o := range []string{"http://localhost:5173", "http://127.0.0.1:3000", "http://localhost", "http://LOCALHOST:8080", ""} {
		if status, invoked := originStatus(t, defaultOrigins, o); status != http.StatusOK || !invoked {
			t.Errorf("Origin %q: status %d, handler invoked %v; want served", o, status, invoked)
		}
	}
}

func TestOriginRejected(t *testing.T) {
	for _, o := range []string{
		"https://evil.example",
		"http://localhost.evil.example",
		"https://localhost:5173",
		"null",
		"http://localhost:5173/path",
		"http://user@localhost:5173",
		"http://localhost:*",
		"http://[::1]:5173",
		"localhost:5173",
	} {
		if status, invoked := originStatus(t, defaultOrigins, o); status != http.StatusForbidden || invoked {
			t.Errorf("Origin %q: status %d, handler invoked %v; want 403 and not invoked", o, status, invoked)
		}
	}
}

func TestOriginCustomList(t *testing.T) {
	allowed := []string{"https://tools.example"}
	for o, want := range map[string]int{
		"https://tools.example":      http.StatusOK,
		"https://tools.example:443":  http.StatusOK,
		"https://tools.example:8443": http.StatusForbidden,
		"http://localhost:5173":      http.StatusForbidden,
		"http://tools.example":       http.StatusForbidden,
	} {
		if status, _ := originStatus(t, allowed, o); status != want {
			t.Errorf("Origin %q: status %d, want %d", o, status, want)
		}
	}
}

func TestOriginPolicyMatching(t *testing.T) {
	cases := []struct {
		entry, origin string
		want          bool
	}{
		{"http://tools.example", "http://tools.example:80", true},
		{"http://tools.example:80", "http://tools.example", true},
		{"https://tools.example:8443", "https://tools.example:8443", true},
		{"https://tools.example:8443", "https://tools.example", false},
		{"http://localhost:*", "http://localhost", true},
		{"http://[::1]:*", "http://[::1]:5173", true},
		{"http://[::1]", "http://[::1]", true},
		{"http://[::1]", "http://[::1]:8080", false},
		{"chrome-extension://abc", "chrome-extension://abc", true},
		{"chrome-extension://abc", "chrome-extension://abc:1", false},
		{"HTTPS://Tools.Example", "https://tools.example", true},
	}
	for _, tc := range cases {
		p, err := newOriginPolicy([]string{tc.entry})
		if err != nil {
			t.Fatalf("entry %q: %v", tc.entry, err)
		}
		if got := p.allows(tc.origin); got != tc.want {
			t.Errorf("entry %q allows %q = %v, want %v", tc.entry, tc.origin, got, tc.want)
		}
	}
}

func TestOriginPolicyRejectsBadEntries(t *testing.T) {
	for _, e := range []string{"http://*:8080", "http://localhost:abc", "tools.example", "https://tools.example/", "http://*.example"} {
		if _, err := newOriginPolicy([]string{e}); err == nil {
			t.Errorf("entry %q accepted, want an error", e)
		}
	}
}
