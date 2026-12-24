//go:build integration

package migrations_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

func TestEmbeddingColumnDimension(t *testing.T) {
	// 1 and 2000 are the bounds 0002 accepts; 2000 is pgvector's HNSW limit.
	for _, dims := range []int{1, 768, 1536, 2000} {
		pool := testdb.New(t, migrations.Options{EmbeddingDimensions: dims})
		if got, want := columnType(t, pool, "papercut_search", "embedding"), fmt.Sprintf("vector(%d)", dims); got != want {
			t.Errorf("dimension %d: embedding is %q, want %q", dims, got, want)
		}
		if !tableExists(t, pool, "search_embedding_idx") {
			t.Errorf("dimension %d: search_embedding_idx is missing", dims)
		}
	}
}

// vectorLiteral is a pgvector text literal of dims components.
func vectorLiteral(dims int) string {
	parts := make([]string, dims)
	for i := range parts {
		parts[i] = "0.5"
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestEmbeddingDownUpLeavesRowsStale(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	const rows = 3
	for range rows {
		id := newPapercut(t, pool)
		mustExec(t, pool, `UPDATE papercut_search
			SET embedding = $2::vector, embedding_model = 'nomic-embed-text', embedded_version = embedding_version
			WHERE papercut_id = $1`, id, vectorLiteral(768))
	}

	// 0004 and 0003 are rolled back first; they need no dimension either.
	res, err := production(t, pool, 0).DownTo(ctx, 1)
	if got := versionsOf(res); err != nil || !slices.Equal(got, []int64{4, 3, 2}) {
		t.Fatalf("down to 1 = %v, %v; want versions 4, 3, and 2 rolled back", got, err)
	}
	if got := columnType(t, pool, "papercut_search", "embedding"); got != "" {
		t.Fatalf("embedding column survived down as %q", got)
	}
	if got := versionsOf(up(t, production(t, pool, 1024))); !slices.Equal(got, []int64{2, 3, 4}) {
		t.Fatalf("up applied %v, want [2 3 4]", got)
	}

	if got := columnType(t, pool, "papercut_search", "embedding"); got != "vector(1024)" {
		t.Errorf("embedding is %q after up at 1024", got)
	}
	var total, stale, cleared int
	if err := pool.QueryRow(ctx, `SELECT count(*),
			count(*) FILTER (WHERE embedded_version IS DISTINCT FROM embedding_version),
			count(*) FILTER (WHERE embedding_model IS NULL AND embedded_version IS NULL AND embedding IS NULL)
		FROM papercut_search`).Scan(&total, &stale, &cleared); err != nil {
		t.Fatal(err)
	}
	if total != rows || stale != rows || cleared != rows {
		t.Errorf("papercut_search: %d rows, %d stale, %d with model, version, and vector NULL; want %d of each",
			total, stale, cleared, rows)
	}
}

func TestEmbeddingDimensionOutOfRange(t *testing.T) {
	for _, dims := range []int{0, 2001} {
		pool := testdb.Empty(t)
		_, err := production(t, pool, dims).Up(context.Background())
		var me *migrations.MigrationError
		if !errors.As(err, &me) || me.Version != 2 {
			t.Errorf("dimension %d: up error = %v, want a MigrationError for version 2", dims, err)
		}
		if err != nil && !strings.Contains(err.Error(), "1 to 2000") {
			t.Errorf("dimension %d: error %q does not name the 1 to 2000 range", dims, err)
		}
		if got := columnType(t, pool, "papercut_search", "embedding"); got != "" {
			t.Errorf("dimension %d: embedding column created as %q", dims, got)
		}
		if got := appliedVersions(t, pool); !slices.Equal(got, []int64{1}) {
			t.Errorf("dimension %d: applied versions = %v, want [1]", dims, got)
		}
	}
}
