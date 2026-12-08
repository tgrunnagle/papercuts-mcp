//go:build e2e || e2e_vector || e2e_kind

package harness

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// authRecorder serves an MCP server and records the Authorization header of
// every request.
type authRecorder struct {
	mu   sync.Mutex
	seen []string
}

func (a *authRecorder) handler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "bearer-test", Version: "1"}, nil)
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.seen = append(a.seen, r.Header.Get("Authorization"))
		a.mu.Unlock()
		if r.URL.Path == "/mcp" {
			mcpHandler.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func (a *authRecorder) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.seen
	a.seen = nil
	return s
}

func TestBearerOption(t *testing.T) {
	rec := &authRecorder{}
	srv := httptest.NewServer(rec.handler())
	t.Cleanup(srv.Close)
	t.Setenv("PAPERCUTS_E2E_URL", srv.URL)
	tr := Tier{Target: "test"}

	tr.Status(t, http.MethodGet, "/readyz", nil)
	if got := rec.take(); !slices.Equal(got, []string{""}) {
		t.Errorf("Status without a bearer token sent Authorization %q, want none", got)
	}
	tr.WithBearer("tok").Status(t, http.MethodGet, "/readyz", nil)
	if got := rec.take(); !slices.Equal(got, []string{"Bearer tok"}) {
		t.Errorf("Status with a bearer token sent Authorization %q, want %q", got, "Bearer tok")
	}
	tr.WithBearer("tok").Status(t, http.MethodGet, "/readyz", http.Header{"Authorization": {"Bearer other"}})
	if got := rec.take(); !slices.Equal(got, []string{"Bearer other"}) {
		t.Errorf("Status with a bearer token and an Authorization header sent %q, want the header's", got)
	}

	for _, c := range []struct {
		name, bearer, want string
	}{
		{"no bearer", "", ""},
		{"bearer", "tok", "Bearer tok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, err := ConnectSessionBearer(context.Background(), srv.URL, c.bearer)
			if err != nil {
				t.Fatal(err)
			}
			_ = cs.Close()
			got := rec.take()
			if len(got) == 0 {
				t.Fatal("the session sent no request")
			}
			for _, h := range got {
				if h != c.want {
					t.Errorf("session request sent Authorization %q, want %q", h, c.want)
				}
			}
		})
	}
	// Connect uses the tier's token.
	tr.WithBearer("tok").Connect(t)
	if got := rec.take(); len(got) == 0 || got[0] != "Bearer tok" {
		t.Errorf("Connect with a bearer token sent Authorization %q, want %q", got, "Bearer tok")
	}
}
