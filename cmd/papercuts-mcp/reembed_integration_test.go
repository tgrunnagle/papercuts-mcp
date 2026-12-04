//go:build integration

package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// reembedWith runs reembed args against the database at url, configured
// with dims and model, with e as its embedder.
func reembedWith(t *testing.T, url string, dims int, model string, e embed.Embedder, args ...string) (code int, stderr string) {
	t.Helper()
	useEmbedder(t, e)
	code, _, stderr = runWith(append([]string{"reembed"}, args...), reembedEnv(url, dims, model))
	return code, stderr
}

// reembedEnv is the environment reembedWith runs reembed in.
func reembedEnv(url string, dims int, model string) map[string]string {
	return map[string]string{
		"PAPERCUTS_DATABASE_URL": url,
		"EMBEDDING_DIMENSIONS":   strconv.Itoa(dims),
		"EMBEDDING_MODEL":        model,
	}
}

// column returns the embedding column's dimension and whether its HNSW
// index exists.
func (s *seeded) column(t *testing.T) (dims int, indexed bool) {
	t.Helper()
	ctx := context.Background()
	dims, err := store.EmbeddingDimensions(ctx, s.pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE tablename = 'papercut_search' AND indexname = 'search_embedding_idx'
		               AND indexdef LIKE '%hnsw (embedding vector_cosine_ops)%')`).Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	return dims, indexed
}

// embeddedBy counts the rows that are not stale and carry model.
func embeddedBy(rows map[int64]rowState, model string) int {
	n := 0
	for _, r := range rows {
		if !r.Stale && r.Embedding != nil && r.Model != nil && *r.Model == model {
			n++
		}
	}
	return n
}

// lockReleased fails the test if any session holds the serve key.
func lockReleased(t *testing.T, url string) {
	t.Helper()
	if hs := serveLockHolders(t, url); len(hs) != 0 {
		t.Errorf("the serve key is still held: %+v", hs)
	}
}

// TestReembedChangesDimension covers AC3.1.
func TestReembedChangesDimension(t *testing.T) {
	s := seed(t, 768, 40, defaultModel)
	code, stderr := reembedWith(t, s.url, 1024, defaultModel, embed.NewFake(defaultModel, 1024), "--dims", "1024")
	if code != 0 {
		t.Fatalf("reembed exited %d: %s", code, stderr)
	}
	if dims, indexed := s.column(t); dims != 1024 || !indexed {
		t.Errorf("column vector(%d), HNSW index %v; want vector(1024) with the index", dims, indexed)
	}
	if n := embeddedBy(s.rows(t), defaultModel); n != 40 {
		t.Errorf("%d of 40 rows are embedded by %s and not stale", n, defaultModel)
	}
	if strings.Count(stderr, "reembed batch") != 2 || strings.Count(stderr, "reembed finished") != 1 {
		t.Errorf("want one line per batch of 32 and one summary line:\n%s", stderr)
	}
	lockReleased(t, s.url)
}

// TestReembedRefusesWhileServeRuns covers AC3.2.
func TestReembedRefusesWhileServeRuns(t *testing.T) {
	s := seed(t, 768, 3, defaultModel)
	before := s.rows(t)
	r := startServeEnv(t, 30*time.Second, map[string]string{"PAPERCUTS_DATABASE_URL": s.url, "EMBEDDING_ENABLED": "false"})
	f := embed.NewFake(defaultModel, 1024)
	code, stderr := reembedWith(t, s.url, 1024, defaultModel, f, "--dims", "1024")
	if code == 0 || !strings.Contains(stderr, "a papercuts-mcp server is running; stop it first") {
		t.Errorf("reembed while serve runs = %d, stderr %q; want non-zero and that a server is running", code, stderr)
	}
	if dims, indexed := s.column(t); dims != 768 || !indexed {
		t.Errorf("column vector(%d), HNSW index %v; want vector(768) unchanged", dims, indexed)
	}
	if after := s.rows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	if len(f.Calls()) != 0 {
		t.Errorf("the embedder was called %d times", len(f.Calls()))
	}
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d: %s", code, r.stderr.String())
	}
}

// TestReembedResumes covers AC3.3.
func TestReembedResumes(t *testing.T) {
	s := seed(t, 768, 40, defaultModel)
	sigCtx, interrupt := context.WithCancel(context.Background())
	defer interrupt()
	old := shutdownSignal
	t.Cleanup(func() { shutdownSignal = old })
	shutdownSignal = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }

	// The first batch goes through; the second call holds until the
	// interrupt cancels it.
	f1 := embed.NewFake(defaultModel, 1024)
	e1 := &holdAt{Fake: f1, n: 2, reached: make(chan struct{})}
	useEmbedder(t, e1)
	done := make(chan int, 1)
	var stderr1 string
	go func() {
		var code int
		code, _, stderr1 = runWith([]string{"reembed", "--dims", "1024"}, reembedEnv(s.url, 1024, defaultModel))
		done <- code
	}()
	select {
	case <-e1.reached:
	case code := <-done:
		t.Fatalf("reembed exited %d before its second embedder call: %s", code, stderr1)
	case <-time.After(time.Minute):
		t.Fatal("reembed did not make a second embedder call")
	}
	interrupt()
	select {
	case code := <-done:
		if code == 0 {
			t.Fatalf("interrupted reembed exited 0: %s", stderr1)
		}
	case <-time.After(time.Minute):
		t.Fatal("reembed did not stop after the interrupt")
	}
	first := f1.Calls()[0]
	mid := s.rows(t)
	if n := embeddedBy(mid, defaultModel); n != len(first) || n == 0 {
		t.Fatalf("%d rows embedded after the interrupt; want the first batch's %d", n, len(first))
	}
	lockReleased(t, s.url)

	shutdownSignal = old
	f2 := embed.NewFake(defaultModel, 1024)
	code, stderr2 := reembedWith(t, s.url, 1024, defaultModel, f2, "--dims", "1024")
	if code != 0 {
		t.Fatalf("rerun exited %d: %s", code, stderr2)
	}
	if strings.Contains(stderr2, "changed the embedding column's dimension") {
		t.Errorf("the rerun altered the column again:\n%s", stderr2)
	}
	second := f2.Texts()
	if len(second) != 40-len(first) {
		t.Errorf("the rerun embedded %d texts, want the %d left", len(second), 40-len(first))
	}
	for _, txt := range second {
		if slices.Contains(first, txt) {
			t.Errorf("the rerun sent an already embedded row to the embedder: %q", txt)
		}
	}
	after := s.rows(t)
	for id, r := range mid {
		if !r.Stale && !reflect.DeepEqual(after[id], r) {
			t.Errorf("papercut %d embedded before the interrupt changed: %v -> %v", id, r, after[id])
		}
	}
	if n := embeddedBy(after, defaultModel); n != 40 {
		t.Errorf("%d of 40 rows embedded after the rerun", n)
	}
}

// holdAt is an embedder whose nth call closes reached and then waits until
// its context is done, without reaching the fake. Every other call goes to
// the fake.
type holdAt struct {
	*embed.Fake
	n       int64
	calls   atomic.Int64
	reached chan struct{}
}

func (h *holdAt) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if h.calls.Add(1) == h.n {
		close(h.reached)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.Fake.EmbedDocuments(ctx, texts)
}

// TestReembedDimensionChangeIsOneTransaction covers AC3.4. A view on the
// embedding column makes the ALTER fail, after the NULL update and the index
// drop have run in the same transaction.
func TestReembedDimensionChangeIsOneTransaction(t *testing.T) {
	s := seed(t, 768, 3, defaultModel)
	if _, err := s.pool.Exec(context.Background(), "CREATE VIEW embedding_view AS SELECT embedding FROM papercut_search"); err != nil {
		t.Fatal(err)
	}
	before := s.rows(t)
	f := embed.NewFake(defaultModel, 1024)
	code, stderr := reembedWith(t, s.url, 1024, defaultModel, f, "--dims", "1024")
	if code == 0 || !strings.Contains(stderr, "change the embedding dimension to 1024") || !strings.Contains(stderr, "used by a view") {
		t.Fatalf("reembed = %d, stderr %q; want the ALTER's failure", code, stderr)
	}
	if dims, indexed := s.column(t); dims != 768 || !indexed {
		t.Errorf("column vector(%d), HNSW index %v; want vector(768) with the index", dims, indexed)
	}
	if after := s.rows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	if len(f.Calls()) != 0 {
		t.Errorf("the embedder was called %d times", len(f.Calls()))
	}
	lockReleased(t, s.url)
}

// TestReembedRejectsMismatchedDims covers AC3.5.
func TestReembedRejectsMismatchedDims(t *testing.T) {
	s := seed(t, 768, 3, defaultModel)
	before := s.rows(t)
	f := embed.NewFake(defaultModel, 768)
	code, stderr := reembedWith(t, s.url, 768, defaultModel, f, "--dims", "1024")
	if code == 0 || !strings.Contains(stderr, "EMBEDDING_DIMENSIONS=768") {
		t.Errorf("reembed --dims 1024 with EMBEDDING_DIMENSIONS=768 = %d, stderr %q; want non-zero naming the mismatch", code, stderr)
	}
	if dims, indexed := s.column(t); dims != 768 || !indexed {
		t.Errorf("column vector(%d), HNSW index %v; want vector(768) unchanged", dims, indexed)
	}
	if after := s.rows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	if len(f.Calls()) != 0 {
		t.Errorf("the embedder was called %d times", len(f.Calls()))
	}
}

// TestReembedRequiresDimsForMismatchedColumn: plain reembed against a
// column whose dimension differs from EMBEDDING_DIMENSIONS exits non-zero,
// points to --dims, and changes nothing.
func TestReembedRequiresDimsForMismatchedColumn(t *testing.T) {
	s := seed(t, 768, 3, defaultModel)
	before := s.rows(t)
	f := embed.NewFake(defaultModel, 1024)
	code, stderr := reembedWith(t, s.url, 1024, defaultModel, f)
	if code == 0 || !strings.Contains(stderr, "reembed --dims 1024") {
		t.Errorf("plain reembed against vector(768) with EMBEDDING_DIMENSIONS=1024 = %d, stderr %q; want non-zero naming reembed --dims 1024", code, stderr)
	}
	if dims, indexed := s.column(t); dims != 768 || !indexed {
		t.Errorf("column vector(%d), HNSW index %v; want vector(768) unchanged", dims, indexed)
	}
	if after := s.rows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	if len(f.Calls()) != 0 {
		t.Errorf("the embedder was called %d times", len(f.Calls()))
	}
	lockReleased(t, s.url)
}

// TestReembedModelChangeAndAll covers AC3.6.
func TestReembedModelChangeAndAll(t *testing.T) {
	s := seed(t, 768, 0, "")
	idsA := s.add(t, 768, 3, "model-a")
	idsB := s.add(t, 768, 2, "model-b")
	before := s.rows(t)
	textsOf := func(ids []int64) []string {
		var out []string
		for _, id := range ids {
			out = append(out, s.texts[id])
		}
		slices.Sort(out)
		return out
	}
	sorted := func(ts []string) []string { slices.Sort(ts); return ts }

	f := embed.NewFake("model-b", 768)
	if code, stderr := reembedWith(t, s.url, 768, "model-b", f); code != 0 {
		t.Fatalf("reembed exited %d: %s", code, stderr)
	}
	if got, want := sorted(f.Texts()), textsOf(idsA); !slices.Equal(got, want) {
		t.Errorf("plain reembed embedded %q, want the model-a rows %q", got, want)
	}
	after := s.rows(t)
	for _, id := range idsB {
		if !reflect.DeepEqual(after[id], before[id]) {
			t.Errorf("model-b papercut %d changed: %v -> %v", id, before[id], after[id])
		}
	}
	if n := embeddedBy(after, "model-b"); n != 5 {
		t.Errorf("%d of 5 rows embedded by model-b", n)
	}

	fAll := embed.NewFake("model-b", 768)
	if code, stderr := reembedWith(t, s.url, 768, "model-b", fAll, "--all"); code != 0 {
		t.Fatalf("reembed --all exited %d: %s", code, stderr)
	}
	if got, want := sorted(fAll.Texts()), textsOf(append(idsA, idsB...)); !slices.Equal(got, want) {
		t.Errorf("reembed --all embedded %q, want every row %q", got, want)
	}
}

// failAfter is an embedder whose calls fail after the first ok succeed.
type failAfter struct {
	*embed.Fake
	ok    int64
	calls atomic.Int64
}

var errEmbedderDown = errors.New("test: the embedder is down")

func (f *failAfter) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if f.calls.Add(1) > f.ok {
		return nil, errEmbedderDown
	}
	return f.Fake.EmbedDocuments(ctx, texts)
}

// TestReembedEmbedderFailure covers AC3.7.
func TestReembedEmbedderFailure(t *testing.T) {
	s := seed(t, 768, 40, "model-a")
	e := &failAfter{Fake: embed.NewFake("model-b", 768), ok: 1}
	code, stderr := reembedWith(t, s.url, 768, "model-b", e)
	if code == 0 || !strings.Contains(stderr, "8 rows are still stale") || !strings.Contains(stderr, errEmbedderDown.Error()) {
		t.Errorf("reembed with a failing embedder = %d, stderr %q; want non-zero naming 8 stale rows and the error", code, stderr)
	}
	if n := embeddedBy(s.rows(t), "model-b"); n != 32 {
		t.Errorf("%d rows embedded by model-b; want the first batch's 32 kept", n)
	}
	lockReleased(t, s.url)
}

// TestReembedTerminatesOnRejectedRows covers AC3.8.
func TestReembedTerminatesOnRejectedRows(t *testing.T) {
	s := seed(t, 768, 0, "")
	ids := s.add(t, 768, 40, "model-a")
	rejected := []string{s.texts[ids[4]], s.texts[ids[35]]}
	f := embed.NewFake("model-b", 768)
	f.Reject(rejected...)
	code, stderr := reembedWith(t, s.url, 768, "model-b", f)
	if code == 0 || !strings.Contains(stderr, "2 rows are still stale") {
		t.Errorf("reembed = %d, stderr %q; want non-zero naming 2 rows still stale", code, stderr)
	}
	if n := embeddedBy(s.rows(t), "model-b"); n != 38 {
		t.Errorf("%d rows embedded by model-b, want 38", n)
	}
	// Each pass offers a rejected row twice, in its batch and alone: the
	// pass that embeds 38 and the one further pass that embeds nothing.
	for _, txt := range rejected {
		count := 0
		for _, got := range f.Texts() {
			if got == txt {
				count++
			}
		}
		if count != 4 {
			t.Errorf("rejected text %q offered %d times, want 4 (two passes)", txt, count)
		}
	}
	if !strings.Contains(stderr, `"passes":2`) {
		t.Errorf("want the summary to count 2 passes:\n%s", stderr)
	}
	lockReleased(t, s.url)
}

// TestReembedResumesPastRejectedBatch: a pass that stops on a batch the
// embedder rejects row by row does not end reembed while rows behind that
// batch were never offered; the next pass resumes after it.
func TestReembedResumesPastRejectedBatch(t *testing.T) {
	s := seed(t, 768, 0, "")
	ids := s.add(t, 768, 40, "model-a")
	f := embed.NewFake("model-b", 768)
	// The whole first batch of 32 is rejected; the 8 rows after it are not.
	for _, id := range ids[:32] {
		f.Reject(s.texts[id])
	}
	code, stderr := reembedWith(t, s.url, 768, "model-b", f)
	if code == 0 || !strings.Contains(stderr, "32 rows are still stale") {
		t.Errorf("reembed = %d, stderr %q; want non-zero naming 32 rows still stale", code, stderr)
	}
	if n := embeddedBy(s.rows(t), "model-b"); n != 8 {
		t.Errorf("%d rows embedded by model-b; want the 8 behind the rejected batch", n)
	}
	lockReleased(t, s.url)
}

// TestReembedResumesPastLongRejectedRun: more than three batches of rows the
// embedder rejects, in id order, do not end reembed before the rows behind
// them are offered.
func TestReembedResumesPastLongRejectedRun(t *testing.T) {
	s := seed(t, 768, 0, "")
	ids := s.add(t, 768, 3*embed.BatchSize+4+8, "model-a")
	f := embed.NewFake("model-b", 768)
	rejected := ids[:3*embed.BatchSize+4]
	for _, id := range rejected {
		f.Reject(s.texts[id])
	}
	code, stderr := reembedWith(t, s.url, 768, "model-b", f)
	if want := strconv.Itoa(len(rejected)) + " rows are still stale"; code == 0 || !strings.Contains(stderr, want) {
		t.Errorf("reembed = %d, stderr %q; want non-zero and %q", code, stderr, want)
	}
	if n := embeddedBy(s.rows(t), "model-b"); n != 8 {
		t.Errorf("%d rows embedded by model-b; want the 8 behind the rejected rows", n)
	}
	lockReleased(t, s.url)
}

// TestReembedGivesUpOnDownEmbedder: when the embedder fails on every row of
// more than three batches, reembed stops once its passes have offered every
// stale row, exits non-zero, and releases the lock.
func TestReembedGivesUpOnDownEmbedder(t *testing.T) {
	s := seed(t, 768, 0, "")
	n := 3*embed.BatchSize + 4
	s.add(t, 768, n, "model-a")
	f := embed.NewFake("model-b", 768)
	f.RejectAll()
	code, stderr := reembedWith(t, s.url, 768, "model-b", f)
	if code == 0 || !strings.Contains(stderr, strconv.Itoa(n)+" rows are still stale") ||
		!strings.Contains(stderr, "passes in a row that together offered every stale row embedded none of them") {
		t.Errorf("reembed with a down embedder = %d, stderr %q; want non-zero, %d rows still stale, and the give-up reason", code, stderr, n)
	}
	// Each row is offered twice, in its batch and alone, in one walk.
	if got := len(f.Texts()); got != 2*n {
		t.Errorf("the embedder was offered %d texts, want %d (one walk)", got, 2*n)
	}
	lockReleased(t, s.url)
}
