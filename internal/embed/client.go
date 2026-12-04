package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// BatchTimeout bounds an EmbedDocuments call with more than one text (a
// backfill or reembed batch). A single text, the synchronous embed on
// report, and EmbedQuery use EMBEDDING_TIMEOUT instead (docs/design/mvp.md
// § 6.3), so a slow batch on a local model is not counted as a failure.
const BatchTimeout = 60 * time.Second

// maxResponseBytes caps the response body the client reads. A full batch of
// 32 vectors of 2000 dimensions is about 1.5 MB of JSON.
const maxResponseBytes = 32 << 20

// Client is the OpenAI-compatible embeddings client (docs/design/mvp.md
// § 6.1, D8): POST {EMBEDDING_BASE_URL}/embeddings with {model, input}. It
// works with Ollama, OpenAI, vLLM, LM Studio, and other servers that
// implement that API. It does not retry; the backfill worker's backoff does.
//
// Its errors never contain the API key, the input texts, or any part of a
// response body, which providers use to echo both.
type Client struct {
	http           *http.Client
	endpoint       string
	model          string
	dims           int
	sendDims       bool
	apiKey         string
	documentPrefix string
	queryPrefix    string
	timeout        time.Duration
	// batchTimeout is BatchTimeout outside tests.
	batchTimeout time.Duration
}

var _ Embedder = (*Client)(nil)

// NewClient returns a client for cfg, whatever cfg.Enabled says.
func NewClient(cfg config.Embedding) *Client {
	return &Client{
		// An embeddings POST has no reason to redirect, and following one
		// would resend the papercut texts, and possibly the key, elsewhere: a
		// 3xx is returned as is and reported as an HTTP status error.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		endpoint:       endpoint(cfg.BaseURL),
		model:          cfg.Model,
		dims:           cfg.Dimensions,
		sendDims:       cfg.RequestDimensions,
		apiKey:         cfg.APIKey.Reveal(),
		documentPrefix: cfg.DocumentPrefix,
		queryPrefix:    cfg.QueryPrefix,
		timeout:        cfg.Timeout,
		batchTimeout:   BatchTimeout,
	}
}

// endpoint is base with one /embeddings path segment appended, whether or
// not base ends in a slash.
func endpoint(base *url.URL) string {
	if base == nil {
		return ""
	}
	u := *base
	u.Path = strings.TrimRight(u.Path, "/") + "/embeddings"
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/") + "/embeddings"
	}
	return u.String()
}

// Model returns EMBEDDING_MODEL.
func (c *Client) Model() string { return c.model }

// Dimensions returns EMBEDDING_DIMENSIONS.
func (c *Client) Dimensions() int { return c.dims }

// EmbedDocuments embeds texts, each with EMBEDDING_DOCUMENT_PREFIX, in one
// request. An empty texts sends nothing and returns an empty result.
func (c *Client) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return [][]float32{}, nil
	}
	input := make([]string, len(texts))
	for i, t := range texts {
		input[i] = c.documentPrefix + t
	}
	timeout := c.timeout
	if len(texts) > 1 {
		timeout = c.batchTimeout
	}
	return c.embed(ctx, input, timeout)
}

// EmbedQuery embeds a search query with EMBEDDING_QUERY_PREFIX.
func (c *Client) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	vs, err := c.embed(ctx, []string{c.queryPrefix + text}, c.timeout)
	if err != nil {
		return nil, err
	}
	return vs[0], nil
}

type request struct {
	Model      string `json:"model"`
	Input      any    `json:"input"`
	Dimensions int    `json:"dimensions,omitempty"`
}

type response struct {
	Data []datum `json:"data"`
}

type datum struct {
	Index     *int      `json:"index"`
	Embedding []float32 `json:"embedding"`
}

// embed sends input and returns one vector per input, in input order. A
// single input is sent as a string, several as an array.
func (c *Client) embed(ctx context.Context, input []string, timeout time.Duration) ([][]float32, error) {
	req := request{Model: c.model, Input: input}
	if len(input) == 1 {
		req.Input = input[0]
	}
	if c.sendDims {
		req.Dimensions = c.dims
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, errors.New("embedding request: cannot encode the request")
	}

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	vs, err := c.do(rctx, body, len(input))
	if err != nil {
		// A deadline or cancellation can surface as a transport or read
		// error that does not wrap the context's error; report the context's.
		if cerr := rctx.Err(); cerr != nil {
			return nil, fmt.Errorf("embedding request: %w", cerr)
		}
		return nil, err
	}
	return vs, nil
}

func (c *Client) do(ctx context.Context, body []byte, n int) ([][]float32, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("embedding request: cannot build the request from EMBEDDING_BASE_URL")
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(hreq)
	if err != nil {
		// *url.Error quotes the URL, which may carry credentials; keep only
		// the transport error.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("embedding request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// The body is never read into the error: providers echo the key and
		// the input in it.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
		return nil, fmt.Errorf("embedding request failed with HTTP status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("embedding response: read failed: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("embedding response is larger than %d bytes", maxResponseBytes)
	}
	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		// The decoder's message can quote part of the body.
		return nil, errors.New("embedding response is not a valid embeddings JSON object")
	}
	return c.order(r, n)
}

// order checks the response and returns its vectors in input order: by each
// item's index, or, when no item has one, in response order.
func (c *Client) order(r response, n int) ([][]float32, error) {
	if len(r.Data) != n {
		return nil, fmt.Errorf("embedding response has %d vectors for %d inputs", len(r.Data), n)
	}
	withIndex := 0
	for _, d := range r.Data {
		if d.Index != nil {
			withIndex++
		}
	}
	if withIndex != 0 && withIndex != n {
		return nil, errors.New("embedding response gives an index for some vectors but not others")
	}
	out := make([][]float32, n)
	for i, d := range r.Data {
		at := i
		if d.Index != nil {
			at = *d.Index
			if at < 0 || at >= n || out[at] != nil {
				return nil, fmt.Errorf("embedding response has an invalid or repeated index %d", at)
			}
		}
		if len(d.Embedding) != c.dims {
			return nil, fmt.Errorf("embedding response vector has %d dimensions, want %d (EMBEDDING_DIMENSIONS)",
				len(d.Embedding), c.dims)
		}
		for _, f := range d.Embedding {
			if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
				return nil, errors.New("embedding response vector has a NaN or infinite component")
			}
		}
		out[at] = d.Embedding
	}
	return out, nil
}
