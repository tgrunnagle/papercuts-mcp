package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// captured is one request the stub server received.
type captured struct {
	method, path string
	header       http.Header
	body         map[string]any
}

// stub is an httptest server standing in for an embeddings endpoint. Its
// handler, when set, writes the response; otherwise it answers with
// Vector of each input at dims dimensions, in input order, with indexes.
type stub struct {
	*httptest.Server
	mu       sync.Mutex
	requests []captured
	handler  func(w http.ResponseWriter, r *http.Request, inputs []string)
	dims     int
}

func newStub(t *testing.T, dims int) *stub {
	t.Helper()
	s := &stub{dims: dims}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		var inputs []string
		switch in := body["input"].(type) {
		case string:
			inputs = []string{in}
		case []any:
			for _, v := range in {
				inputs = append(inputs, fmt.Sprint(v))
			}
		}
		s.mu.Lock()
		s.requests = append(s.requests, captured{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body})
		h := s.handler
		s.mu.Unlock()
		if h != nil {
			h(w, r, inputs)
			return
		}
		writeVectors(w, inputs, s.dims, false)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *stub) setHandler(h func(w http.ResponseWriter, r *http.Request, inputs []string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = h
}

func (s *stub) reqs() []captured {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]captured(nil), s.requests...)
}

type item struct {
	Index     *int      `json:"index,omitempty"`
	Embedding []float32 `json:"embedding"`
}

// writeVectors answers with Vector of each input; reversed lists the items
// last first, each still carrying its index.
func writeVectors(w http.ResponseWriter, inputs []string, dims int, reversed bool) {
	items := make([]item, len(inputs))
	for i, in := range inputs {
		items[i] = item{Index: new(i), Embedding: Vector(in, dims)}
	}
	if reversed {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": items})
}

// defaultConfig is the § 9 default embedding configuration, pointed at base.
func defaultConfig(t *testing.T, base string) config.Embedding {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	return config.Embedding{
		Enabled:          true,
		BaseURL:          u,
		Model:            "nomic-embed-text",
		Dimensions:       768,
		APIKey:           config.NewSecret(""),
		DocumentPrefix:   "search_document: ",
		QueryPrefix:      "search_query: ",
		Timeout:          5 * time.Second,
		BackfillInterval: 30 * time.Second,
	}
}

var ctx = context.Background()

func TestClientEmbedQuery(t *testing.T) {
	s := newStub(t, 768)
	c := NewClient(defaultConfig(t, s.URL+"/v1"))
	got, err := c.EmbedQuery(ctx, "docker hangs")
	if err != nil {
		t.Fatal(err)
	}
	if want := Vector("search_query: docker hangs", 768); !reflect.DeepEqual(got, want) {
		t.Errorf("vector is not the response's")
	}
	reqs := s.reqs()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.method != http.MethodPost || r.path != "/v1/embeddings" {
		t.Errorf("request %s %s, want POST /v1/embeddings", r.method, r.path)
	}
	if r.body["model"] != "nomic-embed-text" || r.body["input"] != "search_query: docker hangs" {
		t.Errorf("body = %v", r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestClientEndpointSlash(t *testing.T) {
	for _, base := range []string{"/v1", "/v1/", "/v1//", ""} {
		s := newStub(t, 4)
		cfg := defaultConfig(t, s.URL+base)
		cfg.Dimensions = 4
		if _, err := NewClient(cfg).EmbedQuery(ctx, "x"); err != nil {
			t.Fatalf("base %q: %v", base, err)
		}
		want := strings.TrimRight(base, "/") + "/embeddings"
		if got := s.reqs()[0].path; got != want {
			t.Errorf("base %q: path %q, want %q", base, got, want)
		}
	}
}

func TestClientEmbedDocumentsOrder(t *testing.T) {
	s := newStub(t, 768)
	s.setHandler(func(w http.ResponseWriter, _ *http.Request, inputs []string) { writeVectors(w, inputs, 768, true) })
	c := NewClient(defaultConfig(t, s.URL+"/v1"))
	texts := []string{"one", "two", "three"}
	got, err := c.EmbedDocuments(ctx, texts)
	if err != nil {
		t.Fatal(err)
	}
	reqs := s.reqs()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	want := []any{"search_document: one", "search_document: two", "search_document: three"}
	if !reflect.DeepEqual(reqs[0].body["input"], want) {
		t.Errorf("input = %v, want %v", reqs[0].body["input"], want)
	}
	if len(got) != 3 {
		t.Fatalf("%d vectors, want 3", len(got))
	}
	for i, txt := range texts {
		if !reflect.DeepEqual(got[i], Vector("search_document: "+txt, 768)) {
			t.Errorf("vector %d is not the one for %q", i, txt)
		}
	}
}

// TestClientResponseOrderWithoutIndex: with no index on any item, vectors
// are taken in response order.
func TestClientResponseOrderWithoutIndex(t *testing.T) {
	s := newStub(t, 3)
	s.setHandler(func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		items := make([]item, len(inputs))
		for i, in := range inputs {
			items[i] = item{Embedding: Vector(in, 3)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
	})
	cfg := defaultConfig(t, s.URL)
	cfg.Dimensions = 3
	got, err := NewClient(cfg).EmbedDocuments(ctx, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got[0], Vector("search_document: a", 3)) || !reflect.DeepEqual(got[1], Vector("search_document: b", 3)) {
		t.Errorf("vectors not in response order")
	}
}

func TestClientEmptyPrefixes(t *testing.T) {
	s := newStub(t, 768)
	cfg := defaultConfig(t, s.URL+"/v1")
	cfg.DocumentPrefix, cfg.QueryPrefix = "", ""
	c := NewClient(cfg)
	if _, err := c.EmbedQuery(ctx, "q text"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EmbedDocuments(ctx, []string{"d1", "d2"}); err != nil {
		t.Fatal(err)
	}
	reqs := s.reqs()
	if reqs[0].body["input"] != "q text" {
		t.Errorf("query input = %v", reqs[0].body["input"])
	}
	if !reflect.DeepEqual(reqs[1].body["input"], []any{"d1", "d2"}) {
		t.Errorf("document input = %v", reqs[1].body["input"])
	}
}

func TestClientAuthorizationHeader(t *testing.T) {
	s := newStub(t, 768)
	cfg := defaultConfig(t, s.URL+"/v1")
	cfg.APIKey = config.NewSecret("sk-test-123")
	if _, err := NewClient(cfg).EmbedQuery(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	cfg.APIKey = config.NewSecret("")
	if _, err := NewClient(cfg).EmbedQuery(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	reqs := s.reqs()
	if got := reqs[0].header.Get("Authorization"); got != "Bearer sk-test-123" {
		t.Errorf("with a key: Authorization = %q", got)
	}
	if _, ok := reqs[1].header["Authorization"]; ok {
		t.Errorf("without a key: Authorization header sent: %q", reqs[1].header.Get("Authorization"))
	}
}

func TestClientRequestDimensions(t *testing.T) {
	s := newStub(t, 256)
	cfg := defaultConfig(t, s.URL+"/v1")
	cfg.Dimensions, cfg.RequestDimensions = 256, true
	if _, err := NewClient(cfg).EmbedQuery(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	cfg.RequestDimensions = false
	if _, err := NewClient(cfg).EmbedQuery(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	reqs := s.reqs()
	if got := reqs[0].body["dimensions"]; got != float64(256) {
		t.Errorf("with EMBEDDING_REQUEST_DIMENSIONS=true: dimensions = %v, want 256", got)
	}
	if got, ok := reqs[1].body["dimensions"]; ok {
		t.Errorf("with EMBEDDING_REQUEST_DIMENSIONS=false: dimensions = %v, want no field", got)
	}
}

func TestClientModelAndDimensions(t *testing.T) {
	cfg := defaultConfig(t, "http://example.invalid/v1")
	cfg.Model, cfg.Dimensions = "text-embedding-3-large", 1536
	c := NewClient(cfg)
	if c.Model() != "text-embedding-3-large" || c.Dimensions() != 1536 {
		t.Errorf("Model() = %q, Dimensions() = %d", c.Model(), c.Dimensions())
	}
}

func TestClientTimeout(t *testing.T) {
	s := newStub(t, 768)
	s.setHandler(func(_ http.ResponseWriter, r *http.Request, _ []string) { <-r.Context().Done() })
	cfg := defaultConfig(t, s.URL+"/v1")
	cfg.Timeout = 100 * time.Millisecond
	c := NewClient(cfg)
	c.batchTimeout = time.Second

	start := time.Now()
	v, err := c.EmbedQuery(ctx, "x")
	if !errors.Is(err, context.DeadlineExceeded) || v != nil {
		t.Errorf("EmbedQuery: vector %v, error %v; want no vector and an error wrapping DeadlineExceeded", v, err)
	}
	vs, err := c.EmbedDocuments(ctx, []string{"x"})
	if !errors.Is(err, context.DeadlineExceeded) || vs != nil {
		t.Errorf("one-text EmbedDocuments: vectors %v, error %v; want none and DeadlineExceeded", vs, err)
	}
	if elapsed := time.Since(start); elapsed > 900*time.Millisecond {
		t.Errorf("the two single-text calls took %s, want each bounded by EMBEDDING_TIMEOUT", elapsed)
	}

	start = time.Now()
	vs, err = c.EmbedDocuments(ctx, []string{"x", "y"})
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || vs != nil {
		t.Errorf("two-text EmbedDocuments: vectors %v, error %v; want none and DeadlineExceeded", vs, err)
	}
	if elapsed < 900*time.Millisecond {
		t.Errorf("two-text EmbedDocuments failed after %s, before its batch timeout (1s); it used EMBEDDING_TIMEOUT", elapsed)
	}
}

func TestClientDefaultBatchTimeout(t *testing.T) {
	c := NewClient(defaultConfig(t, "http://example.invalid/v1"))
	if c.batchTimeout != 60*time.Second {
		t.Errorf("batch timeout = %s, want 60s", c.batchTimeout)
	}
}

func TestClientContextCancel(t *testing.T) {
	s := newStub(t, 768)
	entered := make(chan struct{}, 1)
	s.setHandler(func(_ http.ResponseWriter, r *http.Request, _ []string) {
		entered <- struct{}{}
		<-r.Context().Done()
	})
	c := NewClient(defaultConfig(t, s.URL+"/v1"))
	cctx, cancel := context.WithCancel(ctx)
	go func() { <-entered; cancel() }()
	start := time.Now()
	_, err := c.EmbedQuery(cctx, "x")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want one wrapping context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("returned %s after the cancel", elapsed)
	}
}

func TestClientHTTPErrorOmitsSecrets(t *testing.T) {
	const key, input = "sk-live-SECRETKEY0123456789", "my private papercut text"
	s := newStub(t, 768)
	for _, status := range []int{500, 401, 400} {
		s.setHandler(func(w http.ResponseWriter, r *http.Request, inputs []string) {
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"bad request from %s for input %q","code":"provider_body_marker"}}`,
				r.Header.Get("Authorization"), inputs)
		})
		cfg := defaultConfig(t, s.URL+"/v1")
		cfg.APIKey = config.NewSecret(key)
		_, err := NewClient(cfg).EmbedQuery(ctx, input)
		if err == nil {
			t.Fatalf("status %d: no error", status)
		}
		msg := err.Error()
		if !strings.Contains(msg, fmt.Sprint(status)) {
			t.Errorf("status %d: error %q does not name the status", status, msg)
		}
		for _, leak := range []string{key, "SECRETKEY", input, "private", "provider_body_marker", "bad request from"} {
			if strings.Contains(msg, leak) {
				t.Errorf("status %d: error %q contains %q", status, msg, leak)
			}
		}
	}
}

// TestClientTransportErrorOmitsURLCredentials: a transport failure does not
// quote a base URL that carries credentials.
func TestClientTransportErrorOmitsURLCredentials(t *testing.T) {
	s := newStub(t, 768)
	s.Close()
	cfg := defaultConfig(t, strings.Replace(s.URL, "http://", "http://user:hunter2@", 1)+"/v1?api-key=topsecret")
	_, err := NewClient(cfg).EmbedQuery(ctx, "x")
	if err == nil {
		t.Fatal("no error from a closed server")
	}
	for _, leak := range []string{"hunter2", "topsecret"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error %q contains %q", err, leak)
		}
	}
}

func TestClientInvalidJSON(t *testing.T) {
	s := newStub(t, 768)
	s.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []string) {
		_, _ = io.WriteString(w, `{"data": [ "not json from provider_body_marker`)
	})
	_, err := NewClient(defaultConfig(t, s.URL)).EmbedQuery(ctx, "x")
	if err == nil || strings.Contains(err.Error(), "provider_body_marker") {
		t.Errorf("error = %v, want one that quotes nothing from the body", err)
	}
}

func TestClientDimensionMismatch(t *testing.T) {
	s := newStub(t, 512)
	v, err := NewClient(defaultConfig(t, s.URL+"/v1")).EmbedQuery(ctx, "x")
	if err == nil || v != nil {
		t.Fatalf("vector %v, error %v; want no vector and an error", v, err)
	}
	if !strings.Contains(err.Error(), "512") || !strings.Contains(err.Error(), "768") {
		t.Errorf("error %q does not name both lengths", err)
	}
}

func TestClientCountMismatch(t *testing.T) {
	s := newStub(t, 768)
	for _, n := range []int{1, 3} {
		s.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []string) {
			ins := make([]string, n)
			for i := range ins {
				ins[i] = fmt.Sprint(i)
			}
			writeVectors(w, ins, 768, false)
		})
		vs, err := NewClient(defaultConfig(t, s.URL)).EmbedDocuments(ctx, []string{"a", "b"})
		if err == nil || vs != nil {
			t.Errorf("%d vectors for 2 inputs: got %d vectors, error %v; want an error", n, len(vs), err)
		}
	}
}

func TestClientEmptyInput(t *testing.T) {
	s := newStub(t, 768)
	vs, err := NewClient(defaultConfig(t, s.URL)).EmbedDocuments(ctx, nil)
	if err != nil || vs == nil || len(vs) != 0 {
		t.Errorf("EmbedDocuments(nil) = %v, %v; want an empty result", vs, err)
	}
	if n := len(s.reqs()); n != 0 {
		t.Errorf("%d requests sent, want 0", n)
	}
}

func TestClientResponseTooLarge(t *testing.T) {
	s := newStub(t, 768)
	s.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []string) {
		_, _ = io.WriteString(w, `{"data":"`)
		chunk := strings.Repeat("a", 1<<20)
		for range maxResponseBytes>>20 + 1 {
			_, _ = io.WriteString(w, chunk)
		}
	})
	if _, err := NewClient(defaultConfig(t, s.URL)).EmbedQuery(ctx, "x"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("error = %v, want the size cap", err)
	}
}

// TestClientDoesNotFollowRedirects: a redirect is an error, and the target
// receives neither the texts nor the key.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	target := newStub(t, 768)
	s := newStub(t, 768)
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		s.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []string) {
			w.Header().Set("Location", target.URL+"/v1/embeddings")
			w.WriteHeader(status)
		})
		cfg := defaultConfig(t, s.URL+"/v1")
		cfg.APIKey = config.NewSecret("sk-redirect-key")
		_, err := NewClient(cfg).EmbedDocuments(ctx, []string{"a", "b"})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
			t.Errorf("status %d: error %v; want one naming the status", status, err)
		}
	}
	if n := len(target.reqs()); n != 0 {
		t.Errorf("the redirect target got %d requests, want 0", n)
	}
}

// TestClientOrderRejectsBadResponses covers the response checks in order,
// including NaN and infinite components, which a JSON body cannot carry.
func TestClientOrderRejectsBadResponses(t *testing.T) {
	c := &Client{dims: 2}
	vec := []float32{0.6, 0.8}
	tests := []struct {
		name string
		data []datum
	}{
		{"an index on some vectors only", []datum{{Index: new(0), Embedding: vec}, {Embedding: vec}}},
		{"a repeated index", []datum{{Index: new(0), Embedding: vec}, {Index: new(0), Embedding: vec}}},
		{"an index past the end", []datum{{Index: new(0), Embedding: vec}, {Index: new(2), Embedding: vec}}},
		{"a negative index", []datum{{Index: new(-1), Embedding: vec}, {Index: new(1), Embedding: vec}}},
		{"a short second vector", []datum{{Index: new(0), Embedding: vec}, {Index: new(1), Embedding: []float32{1}}}},
		{"a NaN component", []datum{{Embedding: vec}, {Embedding: []float32{float32(math.NaN()), 0}}}},
		{"an infinite component", []datum{{Embedding: []float32{float32(math.Inf(-1)), 0}}, {Embedding: vec}}},
	}
	for _, tt := range tests {
		if out, err := c.order(response{Data: tt.data}, 2); err == nil {
			t.Errorf("%s: order = %v, want an error", tt.name, out)
		}
	}
	out, err := c.order(response{Data: []datum{{Index: new(1), Embedding: []float32{1, 0}}, {Index: new(0), Embedding: vec}}}, 2)
	if err != nil || !reflect.DeepEqual(out, [][]float32{vec, {1, 0}}) {
		t.Errorf("a valid reversed response: order = %v, %v", out, err)
	}
}
