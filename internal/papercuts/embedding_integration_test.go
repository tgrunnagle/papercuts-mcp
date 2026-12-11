//go:build integration

package papercuts_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// newEmbedEnv returns a service over a fresh database that embeds reports
// with e.
func newEmbedEnv(t *testing.T, e papercuts.Embedder) env {
	t.Helper()
	pool := testdb.New(t, migrations.Options{})
	st := store.New(pool)
	return env{svc: papercuts.NewService(st, redact.New(true), e, papercuts.ServiceOptions{}), st: st, pool: pool}
}

// embeddingRow is the embedding columns of a papercut_search row.
type embeddingRow struct {
	hasVector        bool
	model            *string
	embeddingVersion int
	embeddedVersion  *int
}

func (e env) embedding(t *testing.T, id int64) embeddingRow {
	t.Helper()
	var r embeddingRow
	if err := e.pool.QueryRow(ctx, `
		SELECT embedding IS NOT NULL, embedding_model, embedding_version, embedded_version
		FROM papercut_search WHERE papercut_id = $1`, id).
		Scan(&r.hasVector, &r.model, &r.embeddingVersion, &r.embeddedVersion); err != nil {
		t.Fatal(err)
	}
	return r
}

// vectorIs reports whether the stored vector of id equals v.
func (e env) vectorIs(t *testing.T, id int64, v []float32) bool {
	t.Helper()
	parts := make([]string, len(v))
	for i, f := range v {
		parts[i] = strconv.FormatFloat(float64(f), 'g', -1, 32)
	}
	return count(t, e.pool, "SELECT count(*) FROM papercut_search WHERE papercut_id = $1 AND embedding = $2::text::vector",
		id, "["+strings.Join(parts, ",")+"]") == 1
}

func (r embeddingRow) stale() bool {
	return !r.hasVector && r.model == nil && r.embeddedVersion == nil && r.embeddingVersion == 1
}

// TestCreateStoresEmbedding covers AC4.1: a report is embedded on create,
// from its redacted text.
func TestCreateStoresEmbedding(t *testing.T) {
	f := embed.NewFake("fake-model", 768)
	e := newEmbedEnv(t, f)
	w := "restart the daemon"
	res, err := e.svc.Create(ctx, papercuts.Report{
		Title: "Docker hangs", Description: "the build stalls; token " + ghToken, Workaround: &w,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Record.Papercut.ID
	r := e.embedding(t, id)
	if !r.hasVector || r.model == nil || *r.model != "fake-model" || r.embeddingVersion != 1 || r.embeddedVersion == nil || *r.embeddedVersion != 1 {
		t.Errorf("row = %+v; want a vector from fake-model with embedded_version = embedding_version = 1", r)
	}
	texts := f.Texts()
	if len(texts) != 1 {
		t.Fatalf("embedder got %d texts, want 1", len(texts))
	}
	rec := res.Record.Papercut
	if want := papercuts.EmbeddedText(rec.Title, rec.Description, nil, rec.Workaround); texts[0] != want {
		t.Errorf("embedded text = %q, want %q", texts[0], want)
	}
	if strings.Contains(texts[0], ghToken) {
		t.Errorf("the embedder received an unredacted secret: %q", texts[0])
	}
	if !e.vectorIs(t, id, embed.Vector(texts[0], 768)) {
		t.Error("the stored vector is not the embedder's")
	}
}

// TestCreateWithFailingEmbedderIsStale covers AC4.3: a failing embedder, and
// one that does not answer within EMBEDDING_TIMEOUT, leave the report
// created and stale.
func TestCreateWithFailingEmbedderIsStale(t *testing.T) {
	f := embed.NewFake("fake-model", 768)
	f.FailNext(1)
	e := newEmbedEnv(t, f)
	id := e.report(t, "failing embedder")
	if r := e.embedding(t, id); !r.stale() {
		t.Errorf("after a failed embed: row = %+v, want stale", r)
	}

	// A stub embeddings server that never answers, behind the real client
	// with a short EMBEDDING_TIMEOUT.
	// The handler reads the body first: net/http only notices that the
	// client hung up, and cancels r.Context(), once the body is consumed.
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) }) // runs before srv.Close
	u, _ := url.Parse(srv.URL + "/v1")
	c := embed.NewClient(config.Embedding{
		Enabled: true, BaseURL: u, Model: "nomic-embed-text", Dimensions: 768,
		Timeout: 200 * time.Millisecond,
	})
	e = env{svc: papercuts.NewService(e.st, redact.New(true), c, papercuts.ServiceOptions{}), st: e.st, pool: e.pool}
	start := time.Now()
	id = e.report(t, "blocking embedder")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("create took %s with a 200ms EMBEDDING_TIMEOUT", elapsed)
	}
	if r := e.embedding(t, id); !r.stale() {
		t.Errorf("after a timed-out embed: row = %+v, want stale", r)
	}
}

// countingEmbedder counts EmbedDocuments calls to the embedder it wraps.
type countingEmbedder struct {
	embed.Embedder
	calls atomic.Int32
}

func (c *countingEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	c.calls.Add(1)
	return c.Embedder.EmbedDocuments(ctx, texts)
}

// TestCreateWithEmbeddingDisabled covers AC4.4.
func TestCreateWithEmbeddingDisabled(t *testing.T) {
	c := &countingEmbedder{Embedder: embed.New(config.Embedding{Enabled: false, Dimensions: 768})}
	e := newEmbedEnv(t, c)
	id := e.report(t, "embeddings disabled")
	if r := e.embedding(t, id); !r.stale() {
		t.Errorf("row = %+v, want no vector", r)
	}
	if n := c.calls.Load(); n != 0 {
		t.Errorf("the disabled embedder was called %d times", n)
	}
}

// TestRootCauseSecretRedacted: a root cause holding a secret is accepted with
// the secret replaced, and only the placeholder reaches the stored addendum,
// current_root_cause and the summary, search_tsv, and the text the backfill
// worker embeds.
func TestRootCauseSecretRedacted(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "release job prints a credential")
	res, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{
		ID: id, Kind: papercuts.AddendumRootCause, Body: "the publish step echoes " + ghToken + " on failure",
	})
	if err != nil {
		t.Fatal(err)
	}
	const placeholder = "[REDACTED:github_token]"
	if len(res.Redacted) != 1 || res.Redacted[0] != redact.KindGitHubToken {
		t.Errorf("redacted = %v, want github_token", res.Redacted)
	}
	for what, got := range map[string]*string{
		"addendum body": res.Addendum.Body, "summary root_cause": res.Summary.RootCause,
		"current_root_cause": e.get(t, id).Projection.CurrentRootCause,
	} {
		if got == nil || strings.Contains(*got, ghToken) || !strings.Contains(*got, placeholder) {
			t.Errorf("%s = %v, want the placeholder and not the token", what, got)
		}
	}
	// The simple parser splits the token at the underscore; its long tail
	// is a lexeme of its own.
	if n := count(t, e.pool, "SELECT count(*) FROM papercut_search WHERE papercut_id = $1 AND position($2 IN search_tsv::text) > 0",
		id, "abcdefghijklmnop"); n != 0 {
		t.Error("search_tsv holds the token")
	}

	f := embed.NewFake("fake-model", 768)
	cyc, err := embed.NewBackfill(e.st, f, embed.BackfillOptions{Interval: time.Hour}).Cycle(ctx)
	if err != nil || cyc.Embedded != 1 {
		t.Fatalf("cycle = %+v, %v; want one row embedded", cyc, err)
	}
	texts := f.Texts()
	if len(texts) != 1 || strings.Contains(texts[0], ghToken) ||
		!strings.Contains(texts[0], "\n\nRoot cause: the publish step echoes "+placeholder) {
		t.Errorf("embedded texts = %q, want the root cause with the placeholder and not the token", texts)
	}
}
