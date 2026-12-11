//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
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

// TestReindexCommandRootCause covers #73 AC1.8 through the command: on a
// database written with root causes and workarounds, reindex changes
// nothing; with one row's current_root_cause drifted, it repairs that row
// and marks only it stale.
func TestReindexCommandRootCause(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{})
	env := map[string]string{"PAPERCUTS_DATABASE_URL": pool.Config().ConnString()}
	s := store.New(pool)
	var ids []int64
	for _, title := range []string{"test_multiple_episodes_with_reset fails", "test_rollout_buffer fails"} {
		rec, err := s.Create(ctx, store.NewPapercut{Title: title, Description: "d", Severity: papercuts.SeverityMedium})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, rec.Papercut.ID)
	}
	for _, a := range []struct {
		id   int64
		kind papercuts.AddendumKind
		body string
	}{
		{ids[0], papercuts.AddendumRootCause, "a race in the reset handler"},
		{ids[0], papercuts.AddendumWorkaround, "rerun it"},
		{ids[0], papercuts.AddendumRootCause, "the state endpoint returns NaN"},
		{ids[1], papercuts.AddendumWorkaround, "use 4 workers"},
	} {
		err := s.WriteTx(ctx, func(tx pgx.Tx) error {
			_, err := s.AppendAddendum(ctx, tx, store.NewAddendum{PapercutID: a.id, Kind: a.kind, Body: &a.body})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reindexSummary := func(want ...string) {
		t.Helper()
		code, _, stderr := runWith([]string{"reindex"}, env)
		if code != 0 {
			t.Fatalf("reindex exited %d: %s", code, stderr)
		}
		for _, field := range want {
			if !strings.Contains(stderr, field) {
				t.Errorf("summary %q lacks %s", stderr, field)
			}
		}
	}
	reindexSummary(`"updated":0`, `"inserted":0`, `"marked_stale":0`)

	if _, err := pool.Exec(ctx, "UPDATE papercut_search SET current_root_cause = 'wrong' WHERE papercut_id = $1", ids[0]); err != nil {
		t.Fatal(err)
	}
	reindexSummary(`"updated":1`, `"inserted":0`, `"marked_stale":1`)
	var rc string
	if err := pool.QueryRow(ctx, "SELECT current_root_cause FROM papercut_search WHERE papercut_id = $1", ids[0]).Scan(&rc); err != nil {
		t.Fatal(err)
	}
	if rc != "the state endpoint returns NaN" {
		t.Errorf("current_root_cause after reindex = %q, want the latest root cause", rc)
	}
}
