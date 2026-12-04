//go:build integration

package httpserver

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// dbServer serves NewHandler with readiness checks on pool, the way serve
// wires them, and returns its base URL.
func dbServer(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })
	runner, err := migrations.New(db, migrations.Embedded(), migrations.Options{EmbeddingDimensions: 768})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(Options{
		MCP:            mcpserver.New("test", mcpserver.Options{}),
		AllowedOrigins: defaultOrigins,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Ping:           pool.Ping,
		Migrations:     runner.State,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts.URL
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func TestHealthzIgnoresDatabase(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	base := dbServer(t, pool)
	if code, body := get(t, base+"/healthz"); code != http.StatusOK {
		t.Errorf("/healthz with the database up: %d %q, want 200", code, body)
	}
	pool.Close()
	if code, body := get(t, base+"/healthz"); code != http.StatusOK {
		t.Errorf("/healthz with the pool closed: %d %q, want 200", code, body)
	}
}

func TestReadyzReady(t *testing.T) {
	base := dbServer(t, testdb.New(t, migrations.Options{}))
	if code, body := get(t, base+"/readyz"); code != http.StatusOK {
		t.Errorf("/readyz on a migrated database: %d %q, want 200", code, body)
	}
}

func TestReadyzNotReady(t *testing.T) {
	t.Run("closed pool", func(t *testing.T) {
		pool := testdb.New(t, migrations.Options{})
		base := dbServer(t, pool)
		pool.Close()
		code, body := get(t, base+"/readyz")
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "ping") {
			t.Errorf("/readyz with the pool closed: %d %q, want 503 naming the ping", code, body)
		}
	})
	t.Run("unmigrated", func(t *testing.T) {
		base := dbServer(t, testdb.Empty(t))
		code, body := get(t, base+"/readyz")
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "pending") {
			t.Errorf("/readyz on an unmigrated database: %d %q, want 503 naming pending migrations", code, body)
		}
	})
}
