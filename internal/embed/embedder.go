package embed

import (
	"context"
	"errors"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// Embedder turns text into vectors (docs/design/mvp.md § 6.1).
//
// EmbedDocuments embeds papercut texts and returns one vector per text, in
// input order. EmbedQuery embeds a search query. Every vector has exactly
// Dimensions components; any failure is returned as an error, never as a
// short or partial result.
type Embedder interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
	// Model is the configured model name, or "" when embeddings are
	// disabled.
	Model() string
	// Dimensions is the configured vector dimension.
	Dimensions() int
}

// ErrDisabled is returned by every embed call of the embedder New returns
// when EMBEDDING_ENABLED=false, so callers can tell a disabled embedder from
// a failing one.
var ErrDisabled = errors.New("embeddings are disabled (EMBEDDING_ENABLED=false)")

// New returns the embedder cfg configures: a Client, or, when cfg.Enabled is
// false, a noop whose embed calls return ErrDisabled.
func New(cfg config.Embedding) Embedder {
	if !cfg.Enabled {
		return noop{dims: cfg.Dimensions}
	}
	return NewClient(cfg)
}

// noop is the embedder for EMBEDDING_ENABLED=false.
type noop struct{ dims int }

func (noop) EmbedDocuments(context.Context, []string) ([][]float32, error) { return nil, ErrDisabled }
func (noop) EmbedQuery(context.Context, string) ([]float32, error)         { return nil, ErrDisabled }
func (noop) Model() string                                                 { return "" }
func (n noop) Dimensions() int                                             { return n.dims }
