//go:build integration

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// TestCreateWithEmbedding: a report created with a vector is stored
// embedded; one without stays stale.
func TestCreateWithEmbedding(t *testing.T) {
	s, pool := newStore(t)
	rec, err := s.Create(ctx, store.NewPapercut{
		Title: "with vector", Description: "d", Severity: papercuts.SeverityMedium,
		Embedding: []float32{0.6, 0.8}, EmbeddingModel: "m1",
	})
	if err == nil {
		t.Fatalf("a 2-dimension vector was stored in a 768-dimension column (papercut %d)", rec.Papercut.ID)
	}

	vec := make([]float32, 768)
	vec[0] = 1
	rec, err = s.Create(ctx, store.NewPapercut{
		Title: "with vector", Description: "d", Severity: papercuts.SeverityMedium,
		Embedding: vec, EmbeddingModel: "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := projection(t, pool, rec.Papercut.ID)
	if p.EmbeddingModel == nil || *p.EmbeddingModel != "m1" || p.EmbeddingVersion != 1 || p.EmbeddedVersion == nil || *p.EmbeddedVersion != 1 {
		t.Errorf("projection = %+v; want model m1 and embedded_version = embedding_version = 1", p)
	}
	if n := count(t, pool, "SELECT count(*) FROM papercut_search WHERE papercut_id = $1 AND subvector(embedding, 1, 1) = '[1]'::vector", rec.Papercut.ID); n != 1 {
		t.Errorf("stored vector does not start with 1")
	}

	plain := create(t, s, "without vector", nil)
	p = projection(t, pool, plain.Papercut.ID)
	if p.EmbeddingModel != nil || p.EmbeddedVersion != nil {
		t.Errorf("projection without a vector = %+v; want stale, no model", p)
	}
}

// TestWriteEmbedding covers the version-conditional write-back and the
// serve lock.
func TestWriteEmbedding(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "stale", nil).Papercut.ID
	rows, err := s.StaleRows(ctx, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].PapercutID != id || rows[0].Version != 1 {
		t.Fatalf("StaleRows = %+v, %v", rows, err)
	}
	vec := make([]float32, 768)
	vec[1] = 1

	if ok, err := s.WriteEmbedding(ctx, store.EmbeddingWrite{PapercutID: id, Version: 2, Embedding: vec, Model: "m"}, true); ok || err != nil {
		t.Errorf("write at an old version: %v, %v; want false, nil", ok, err)
	}
	if n, _ := s.CountStale(ctx); n != 1 {
		t.Errorf("CountStale = %d after a mismatched write, want 1", n)
	}

	holdServeKey(t, pool, false)
	if _, err := s.WriteEmbedding(ctx, store.EmbeddingWrite{PapercutID: id, Version: 1, Embedding: vec, Model: "m"}, true); !errors.Is(err, store.ErrMaintenance) {
		t.Errorf("write under maintenance: %v, want ErrMaintenance", err)
	}
	if ok, err := s.WriteEmbedding(ctx, store.EmbeddingWrite{PapercutID: id, Version: 1, Embedding: vec, Model: "m"}, false); !ok || err != nil {
		t.Errorf("write without the serve lock: %v, %v; want true", ok, err)
	}
	p := projection(t, pool, id)
	if p.EmbeddedVersion == nil || *p.EmbeddedVersion != 1 || p.EmbeddingModel == nil || *p.EmbeddingModel != "m" {
		t.Errorf("projection = %+v; want embedded at version 1 by m", p)
	}
	if n, _ := s.CountStale(ctx); n != 0 {
		t.Errorf("CountStale = %d, want 0", n)
	}
}

// TestTryBackfillLock: a second taker is refused until the first releases.
func TestTryBackfillLock(t *testing.T) {
	s, _ := newStore(t)
	release, ok, err := s.TryBackfillLock(ctx)
	if err != nil || !ok {
		t.Fatalf("first take: %v, %v", ok, err)
	}
	if _, ok, err := s.TryBackfillLock(ctx); ok || err != nil {
		t.Errorf("second take while held: %v, %v; want false, nil", ok, err)
	}
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	release, ok, err = s.TryBackfillLock(ctx)
	if err != nil || !ok {
		t.Fatalf("take after release: %v, %v", ok, err)
	}
	_ = release(ctx)
}

// TestBackfillEmbedsRootCause covers #73 AC1.6: after a root_cause addendum
// the row is stale, and the backfill worker embeds text with
// "Root cause: <body>" right after the title, the same text EmbeddedText
// builds.
func TestBackfillEmbedsRootCause(t *testing.T) {
	s, pool := newStore(t)
	id := create(t, s, "test_multiple_episodes_with_reset fails", new("rerun it")).Papercut.ID
	exec(t, pool, "UPDATE papercut_search SET embedded_version = embedding_version, embedding_model = 'fake-model' WHERE papercut_id = $1", id)
	before := projection(t, pool, id)
	appendAddendum(t, s, id, papercuts.AddendumRootCause, new("the state endpoint returns NaN"))
	if after := projection(t, pool, id); after.EmbeddingVersion != before.EmbeddingVersion+1 {
		t.Fatalf("embedding_version %d -> %d, want +1", before.EmbeddingVersion, after.EmbeddingVersion)
	}

	fake := embed.NewFake("fake-model", 768)
	res, err := embed.NewBackfill(s, fake, embed.BackfillOptions{Interval: time.Hour}).Cycle(ctx)
	if err != nil || !res.Locked || res.Embedded != 1 {
		t.Fatalf("cycle = %+v, %v; want one row embedded", res, err)
	}
	texts := fake.Texts()
	want := "test_multiple_episodes_with_reset fails\n\nRoot cause: the state endpoint returns NaN\n\n" +
		"description of test_multiple_episodes_with_reset fails\n\nWorkaround: rerun it"
	if len(texts) != 1 || texts[0] != want {
		t.Fatalf("embedded texts = %q, want [%q]", texts, want)
	}
	rc, w := "the state endpoint returns NaN", "rerun it"
	if got := papercuts.EmbeddedText("test_multiple_episodes_with_reset fails",
		"description of test_multiple_episodes_with_reset fails", &rc, &w); got != want {
		t.Errorf("EmbeddedText = %q, want the backfill's text %q", got, want)
	}
	if p := projection(t, pool, id); p.EmbeddedVersion == nil || *p.EmbeddedVersion != p.EmbeddingVersion {
		t.Errorf("row still stale after the cycle: %+v", p)
	}
}
