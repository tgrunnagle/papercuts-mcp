//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

func TestReindexCommand(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	env := map[string]string{"PAPERCUTS_DATABASE_URL": pool.Config().ConnString()}

	code, stdout, stderr := runWith([]string{"reindex"}, env)
	if code != 0 {
		t.Fatalf("reindex exited %d: %s", code, stderr)
	}
	if n := strings.Count(stderr, "reindex finished"); n != 1 || stdout != "" {
		t.Errorf("stdout %q, stderr %q; want one summary line on stderr", stdout, stderr)
	}
	for _, field := range []string{`"updated":0`, `"inserted":0`, `"marked_stale":0`} {
		if !strings.Contains(stderr, field) {
			t.Errorf("summary %q lacks %s", stderr, field)
		}
	}

	// A running serve holds the serve key shared.
	conn, err := pgx.Connect(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(context.Background(), "SELECT pg_advisory_lock_shared($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runWith([]string{"reindex"}, env)
	if code != 1 || !strings.Contains(stderr, "server") || strings.Contains(stderr, "reindex finished") {
		t.Errorf("with serve running: exit %d, stderr %q; want 1 and a message that a server is running", code, stderr)
	}
}
