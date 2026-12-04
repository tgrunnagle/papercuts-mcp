//go:build integration

package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
)

// defaultModel is EMBEDDING_MODEL's default.
const defaultModel = "nomic-embed-text"

// TestServeRefusesDimensionMismatch covers AC1.1.
func TestServeRefusesDimensionMismatch(t *testing.T) {
	s := seed(t, 768, 1, defaultModel)
	code, stderr, listened := serveUntilListen(t, map[string]string{
		"PAPERCUTS_DATABASE_URL": s.url,
		"EMBEDDING_DIMENSIONS":   "1024",
	})
	if code == 0 || listened {
		t.Fatalf("serve exited %d, reached the listener %v; want a non-zero exit before listening: %s", code, listened, stderr)
	}
	if !strings.Contains(stderr, "papercuts-mcp reembed --dims 1024") {
		t.Errorf("stderr %q does not name `papercuts-mcp reembed --dims 1024`", stderr)
	}
}

// TestServeMarksOtherModelStale covers AC1.2.
func TestServeMarksOtherModelStale(t *testing.T) {
	s := seed(t, 768, 3, "model-a")
	f := embed.NewFake("model-b", 768)
	// The worker's first cycle starts with serve and waits here, so the
	// rows can be seen as startup left them.
	release := f.Block()
	t.Cleanup(release)
	useEmbedder(t, f)
	r := startServeEnv(t, 30*time.Second, map[string]string{
		"PAPERCUTS_DATABASE_URL":      s.url,
		"EMBEDDING_MODEL":             "model-b",
		"EMBEDDING_BACKFILL_INTERVAL": "1h",
	})
	for id, row := range s.rows(t) {
		if row.EmbeddedVersion != nil || !row.Stale {
			t.Errorf("papercut %d after startup: embedded_version %v, stale %v; want NULL and stale", id, row.EmbeddedVersion, row.Stale)
		}
	}
	if log := r.stderr.String(); !strings.Contains(log, "marked rows embedded by another model stale") || !strings.Contains(log, `"rows":3`) {
		t.Errorf("want one info line counting 3 rows marked stale:\n%s", log)
	}

	release()
	deadline := time.Now().Add(30 * time.Second)
	for {
		done := true
		for _, row := range s.rows(t) {
			done = done && !row.Stale && row.Model != nil && *row.Model == "model-b"
		}
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after one backfill cycle the rows are %v; want model-b and not stale:\n%s", s.rows(t), r.stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d: %s", code, r.stderr.String())
	}
}

// TestServeKeepsSameModelRows covers AC1.3.
func TestServeKeepsSameModelRows(t *testing.T) {
	s := seed(t, 768, 3, defaultModel)
	before := s.rows(t)
	f := embed.NewFake(defaultModel, 768)
	useEmbedder(t, f)
	for i := range 2 {
		r := startServeEnv(t, 30*time.Second, map[string]string{"PAPERCUTS_DATABASE_URL": s.url})
		r.signal()
		if code := r.wait(t); code != 0 {
			t.Fatalf("serve run %d exited %d: %s", i+1, code, r.stderr.String())
		}
		if log := r.stderr.String(); strings.Contains(log, "marked rows embedded by another model stale") {
			t.Errorf("serve run %d marked rows stale:\n%s", i+1, log)
		}
	}
	if after := s.rows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed across a restart with the same model:\nbefore %v\nafter  %v", before, after)
	}
	// Re-embedding would write the same vectors, so the embedder's calls
	// are what show the rows were left alone.
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("the embedder was called across the restarts: %q", calls)
	}
}

// TestServeDisabledMarksNothingStale covers AC1.4.
func TestServeDisabledMarksNothingStale(t *testing.T) {
	s := seed(t, 768, 3, "model-a")
	before := s.rows(t)
	r := startServeEnv(t, 30*time.Second, map[string]string{
		"PAPERCUTS_DATABASE_URL": s.url,
		"EMBEDDING_ENABLED":      "false",
	})
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Fatalf("serve exited %d: %s", code, r.stderr.String())
	}
	if after := s.rows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed with embeddings disabled:\nbefore %v\nafter  %v", before, after)
	}
}
