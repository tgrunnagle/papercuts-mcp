//go:build integration

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// TestServeRunsAndStopsWorker covers AC6.12: serve runs the backfill worker,
// which embeds a stale row within two intervals, and on shutdown stops it
// after the drain and before the pool closes.
func TestServeRunsAndStopsWorker(t *testing.T) {
	const interval = 2 * time.Second
	f := embed.NewFake("nomic-embed-text", 768)
	old := newEmbedder
	newEmbedder = func(config.Embedding) embed.Embedder { return f }
	t.Cleanup(func() { newEmbedder = old })

	r := startServeEnv(t, 30*time.Second, map[string]string{"EMBEDDING_BACKFILL_INTERVAL": interval.String()})
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, r.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	rec, err := st.Create(ctx, store.NewPapercut{Title: "stale at startup", Description: "d", Severity: papercuts.SeverityMedium})
	if err != nil {
		t.Fatal(err)
	}
	created := time.Now()
	var embedded bool
	for time.Since(created) < 2*interval {
		if err := pool.QueryRow(ctx, `SELECT embedded_version IS NOT DISTINCT FROM embedding_version AND embedding IS NOT NULL
			FROM papercut_search WHERE papercut_id = $1`, rec.Papercut.ID).Scan(&embedded); err != nil {
			t.Fatal(err)
		}
		if embedded {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !embedded {
		t.Fatalf("the stale row was not embedded within two backfill intervals (%s):\n%s", 2*interval, r.stderr.String())
	}

	inFlight := r.callSlow(t)
	r.signal()
	refused(t, r.addr)
	if strings.Contains(r.stderr.String(), "embedding backfill worker stopped") {
		t.Error("the worker stopped while a request was still in flight")
	}
	r.finish()
	if res := <-inFlight; res.err != nil || res.status != http.StatusOK {
		t.Errorf("in-flight request: status %d, err %v", res.status, res.err)
	}
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d: %s", code, r.stderr.String())
	}
	log := r.stderr.String()
	started := strings.Index(log, "embedding backfill worker started")
	serving := strings.Index(log, "serving MCP over streamable HTTP")
	drained := strings.Index(log, "HTTP server drained")
	stopped := strings.Index(log, "embedding backfill worker stopped")
	closed := strings.Index(log, "database pool closed")
	if started < 0 || serving < started {
		t.Errorf("want the worker started before serving:\n%s", log)
	}
	if drained < 0 || stopped < drained || closed < stopped {
		t.Errorf("want drained, then worker stopped, then pool closed:\n%s", log)
	}
}

// TestServeWithoutEmbeddings: with EMBEDDING_ENABLED=false no worker starts.
func TestServeWithoutEmbeddings(t *testing.T) {
	r := startServeEnv(t, 30*time.Second, map[string]string{"EMBEDDING_ENABLED": "false"})
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d: %s", code, r.stderr.String())
	}
	if log := r.stderr.String(); strings.Contains(log, "backfill worker") {
		t.Errorf("a backfill worker ran with embeddings disabled:\n%s", log)
	}
}
