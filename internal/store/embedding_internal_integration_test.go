//go:build integration

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// TestStaleRowsUsesIndex: the stale-row query is served by search_stale_idx.
func TestStaleRowsUsesIndex(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{})
	s := New(pool)
	for _, title := range []string{"a", "b", "c"} {
		if _, err := s.Create(ctx, NewPapercut{Title: title, Description: "d", Severity: "medium"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, "RESET enable_seqscan") }()
	var plan string
	if err := conn.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+staleRowsSQL, int64(0), 32).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, `"Index Name": "search_stale_idx"`) {
		t.Errorf("the stale-row query does not use search_stale_idx:\n%s", plan)
	}
}

func TestVectorLiteral(t *testing.T) {
	if got := vectorLiteral([]float32{0.5, -1, 1e-7, 0.1}); got != "[0.5,-1,1e-07,0.1]" {
		t.Errorf("vectorLiteral = %s", got)
	}
}
