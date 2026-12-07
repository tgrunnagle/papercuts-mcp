package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestNewClientRedirects: the default client follows a redirect to a
// loopback http URL and refuses one to plain http on another host before it
// dials, so the refusal is the redirect rule's and not a failed lookup.
func TestNewClientRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(target.Close)
	cases := map[string]struct {
		to      string
		refused bool
	}{
		"loopback http":        {target.URL + "/x", false},
		"plain http elsewhere": {"http://203.0.113.1/jwks", true},
		"https elsewhere":      {"https://keys.example.invalid/jwks", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			from := httptest.NewServer(http.RedirectHandler(tc.to, http.StatusFound))
			t.Cleanup(from.Close)
			resp, err := newClient().Get(from.URL)
			if err == nil {
				_ = resp.Body.Close()
			}
			refused := err != nil && strings.Contains(err.Error(), "refusing redirect")
			if refused != tc.refused {
				t.Errorf("redirect to %s: error %v; want refused %v", tc.to, err, tc.refused)
			}
		})
	}
}
