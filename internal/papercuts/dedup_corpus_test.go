package papercuts_test

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// corpusEntry is one papercut of the dedup fixture corpus.
type corpusEntry struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

// corpusPair is an existing papercut and a new report, known to be a
// duplicate of it or distinct from it.
type corpusPair struct {
	Kind     string      `json:"kind"`
	Existing corpusEntry `json:"existing"`
	Report   corpusEntry `json:"report"`
}

// loadCorpus reads testdata/dedup_corpus.json and checks that it holds at
// least 10 pairs of each kind.
func loadCorpus(t *testing.T) []corpusPair {
	t.Helper()
	b, err := os.ReadFile("testdata/dedup_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Pairs []corpusPair `json:"pairs"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, p := range c.Pairs {
		n[p.Kind]++
	}
	if n["duplicate"] < 10 || n["distinct"] < 10 || len(n) != 2 {
		t.Fatalf("corpus kinds %v, want at least 10 duplicate and 10 distinct pairs and no other kind", n)
	}
	return c.Pairs
}

// TestDedupCorpusShape keeps the corpus loadable and large enough in the
// unit tier.
func TestDedupCorpusShape(t *testing.T) {
	loadCorpus(t)
}

// TestDedupVectorCalibration calibrates DEDUP_VECTOR_THRESHOLD
// (docs/design/mvp.md § 7.4, § 11). It is opt-in: it runs only when
// PAPERCUTS_CALIBRATION_EMBEDDING_URL names an OpenAI-compatible embeddings
// base URL serving nomic-embed-text (a local Ollama:
// http://localhost:11434/v1), and never in CI, because the fake embedder's
// hash vectors carry no meaning. It prints the cosine similarity of each
// corpus pair's embedded texts (papercuts.EmbeddedText, with the
// nomic-embed-text document prefix the report path uses) against the
// threshold. Run it with:
//
//	PAPERCUTS_CALIBRATION_EMBEDDING_URL=http://localhost:11434/v1 go test -run TestDedupVectorCalibration -v ./internal/papercuts/
//
// PAPERCUTS_CALIBRATION_EMBEDDING_MODEL overrides the model name, for a tag
// such as nomic-embed-text:v1.5.
func TestDedupVectorCalibration(t *testing.T) {
	raw := os.Getenv("PAPERCUTS_CALIBRATION_EMBEDDING_URL")
	if raw == "" {
		t.Skip("set PAPERCUTS_CALIBRATION_EMBEDDING_URL to calibrate the vector threshold against a real model")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	model := os.Getenv("PAPERCUTS_CALIBRATION_EMBEDDING_MODEL")
	if model == "" {
		model = "nomic-embed-text"
	}
	c := embed.NewClient(config.Embedding{
		Enabled: true, BaseURL: u, Model: model, Dimensions: 768,
		DocumentPrefix: "search_document: ", QueryPrefix: "search_query: ", Timeout: time.Minute,
	})
	pairs := loadCorpus(t)
	texts := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		texts = append(texts,
			papercuts.EmbeddedText(p.Existing.Title, p.Existing.Description, nil, nil),
			papercuts.EmbeddedText(p.Report.Title, p.Report.Description, nil, nil))
	}
	vecs, err := c.EmbedDocuments(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	th := papercuts.DefaultDedupVectorThreshold
	t.Logf("model %s, DEDUP_VECTOR_THRESHOLD %.2f, floor %.2f", model, th, papercuts.DedupVectorFloor)
	t.Logf("%-9s  %-6s  %-8s  %s", "kind", "cosine", "outright", "report title (existing title)")
	minDup, maxDistinct := 1.0, -1.0
	for i, p := range pairs {
		cos := cosine(vecs[2*i], vecs[2*i+1])
		t.Logf("%-9s  %.4f  %-8v  %s (%s)", p.Kind, cos, cos >= th, p.Report.Title, p.Existing.Title)
		if p.Kind == "duplicate" {
			minDup = min(minDup, cos)
		} else {
			maxDistinct = max(maxDistinct, cos)
		}
	}
	t.Logf("lowest duplicate cosine %.4f, highest distinct cosine %.4f", minDup, maxDistinct)
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	return dot / math.Sqrt(na*nb)
}
