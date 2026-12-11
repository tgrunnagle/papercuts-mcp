//go:build integration

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// seeded is a migrated test database with embedded rows.
type seeded struct {
	pool *pgxpool.Pool
	url  string
	// texts maps each papercut id to the text the embedder is given for it.
	texts map[int64]string
}

// seed migrates a fresh database with a vector(dims) column and creates n
// papercuts, each embedded by model with the fake embedder's vector.
func seed(t *testing.T, dims, n int, model string) *seeded {
	t.Helper()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: dims})
	s := &seeded{pool: pool, url: pool.Config().ConnString(), texts: map[int64]string{}}
	s.add(t, dims, n, model)
	return s
}

// add creates n more papercuts, embedded by model with dims-long vectors.
func (s *seeded) add(t *testing.T, dims, n int, model string) []int64 {
	t.Helper()
	ctx := context.Background()
	st := store.New(s.pool)
	var ids []int64
	for range n {
		i := len(s.texts)
		rec, err := st.Create(ctx, store.NewPapercut{
			Title: fmt.Sprintf("papercut %d", i), Description: fmt.Sprintf("description %d", i), Severity: papercuts.SeverityMedium,
		})
		if err != nil {
			t.Fatal(err)
		}
		id := rec.Papercut.ID
		text := papercuts.EmbeddedText(rec.Papercut.Title, rec.Papercut.Description, nil, nil)
		ok, err := st.WriteEmbedding(ctx, store.EmbeddingWrite{PapercutID: id, Version: 1, Embedding: embed.Vector(text, dims), Model: model}, false)
		if err != nil || !ok {
			t.Fatalf("seed the embedding of papercut %d: written %v, err %v", id, ok, err)
		}
		s.texts[id] = text
		ids = append(ids, id)
	}
	return ids
}

// rowState is one projection row's embedding columns.
type rowState struct {
	Embedding       *string
	Model           *string
	EmbeddedVersion *int32
	Stale           bool
}

// rows returns every projection row's embedding columns, by papercut id.
func (s *seeded) rows(t *testing.T) map[int64]rowState {
	t.Helper()
	rs, err := s.pool.Query(context.Background(), `
		SELECT papercut_id, embedding::text, embedding_model, embedded_version,
		       embedded_version IS DISTINCT FROM embedding_version
		FROM papercut_search`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	out := map[int64]rowState{}
	for rs.Next() {
		var id int64
		var r rowState
		if err := rs.Scan(&id, &r.Embedding, &r.Model, &r.EmbeddedVersion, &r.Stale); err != nil {
			t.Fatal(err)
		}
		out[id] = r
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// useEmbedder makes serve and reembed use e for the rest of the test.
func useEmbedder(t *testing.T, e embed.Embedder) {
	t.Helper()
	old := newEmbedder
	newEmbedder = func(config.Embedding) embed.Embedder { return e }
	t.Cleanup(func() { newEmbedder = old })
}

// errListen is what serveUntilListen's listen seam returns.
var errListen = errors.New("test: serve reached its listener")

// serveUntilListen runs serve with kv and stops it at the listener, which
// fails with errListen. It returns serve's exit code, its stderr, and
// whether serve reached the listener.
func serveUntilListen(t *testing.T, kv map[string]string) (code int, stderr string, listened bool) {
	t.Helper()
	old := listen
	t.Cleanup(func() { listen = old })
	listen = func(string, string) (net.Listener, error) {
		listened = true
		return nil, errListen
	}
	var buf syncBuffer
	code = run([]string{"serve"}, lookupOf(kv), io.Discard, &buf)
	return code, buf.String(), listened
}
