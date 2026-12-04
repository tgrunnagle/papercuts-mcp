package papercuts

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// DefaultEmbedTimeout is the EMBEDDING_TIMEOUT default, used when
// SearcherOptions.EmbedTimeout is not positive.
const DefaultEmbedTimeout = 5 * time.Second

// SearcherOptions configures a Searcher.
type SearcherOptions struct {
	// EmbedTimeout bounds the query embed (EMBEDDING_TIMEOUT).
	EmbedTimeout time.Duration
	// Logger receives the debug line of a search degraded by an embedder
	// failure; nil discards it.
	Logger *slog.Logger
}

// Searcher is the search entry point of the service layer
// (docs/design/mvp.md § 7.2, § 7.3): papercuts_search without its MCP
// encoding.
type Searcher struct {
	index    SearchIndex
	redactor redact.Redactor
	embedder QueryEmbedder
	timeout  time.Duration
	log      *slog.Logger
}

// NewSearcher returns a Searcher that searches idx, redacts queries with r,
// and embeds them with e. A nil e, or a disabled one (QueryEmbedder), is
// never called, and every search reports degraded vector.
func NewSearcher(idx SearchIndex, r redact.Redactor, e QueryEmbedder, opts SearcherOptions) *Searcher {
	if opts.EmbedTimeout <= 0 {
		opts.EmbedTimeout = DefaultEmbedTimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Searcher{index: idx, redactor: r, embedder: e, timeout: opts.EmbedTimeout, log: opts.Logger}
}

// Search runs a search. Its first step redacts the query (single-line mode,
// § 4.4) and every string value in context_filter and context_prefer, so no
// raw secret reaches validation, the embedder, the lists, the cursor
// binding, or the logs, and a filter on a sensitive key matches the stored
// placeholder. It then trims the query and checks every parameter before any
// embedder or database call.
//
// A non-empty query is query mode: the query is embedded under the embed
// timeout, the retrieval lists run and are fused, and one page of at most
// limit results comes back, never with a next cursor. When the embed fails
// the vector list is skipped and Degraded is ["vector"]. An empty query is
// browse mode: a filtered, sorted page, with NextCursor when more rows
// exist. With embeddings disabled every search reports Degraded ["vector"].
//
// Errors are *ValidationError for bad parameters; any database error from
// the index is returned as is and fails the search.
func (s *Searcher) Search(ctx context.Context, in SearchInput) (SearchOutput, error) {
	q, _ := s.redactor.Text(in.Query, redact.SingleLine)
	in.ContextFilter = s.redactContext(in.ContextFilter)
	in.ContextPrefer = s.redactContext(in.ContextPrefer)
	p, err := planSearch(strings.TrimSpace(q), in)
	if err != nil {
		return SearchOutput{}, err
	}
	var out SearchOutput
	model := ""
	if s.embedder != nil {
		model = s.embedder.Model()
	}
	if model == "" {
		out.Degraded = []string{DegradedVector}
	}
	if p.query == "" {
		return s.browse(ctx, p, out)
	}

	iq := IndexQuery{Text: p.query, Filter: p.filter, Prefer: p.prefer, Limit: p.limit}
	if model != "" {
		vec, err := s.embedQuery(ctx, p.query)
		if err != nil {
			// The error never holds the query: the embed client keeps the
			// provider's response body out of its errors.
			s.log.DebugContext(ctx, "search degraded: query embedding failed, searching without the vector list",
				slog.String("error", err.Error()))
			out.Degraded = []string{DegradedVector}
		} else {
			iq.Vector, iq.Model = vec, model
		}
	}
	res, err := s.index.Query(ctx, iq)
	if err != nil {
		return SearchOutput{}, err
	}
	if len(res) > p.limit {
		res = res[:p.limit]
	}
	if res == nil {
		res = []SearchResult{}
	}
	out.Results = res
	return out, nil
}

// redactContext redacts a context_filter or context_prefer that is a JSON
// object. Any other value is returned as is, for planSearch to reject.
func (s *Searcher) redactContext(v any) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	r, _ := s.redactor.Context(obj)
	return r
}

// embedQuery embeds the query under the embed timeout. A vector with no
// non-zero component, the empty vector included, counts as a failure: the
// vector list cannot rank by it (it has no direction), so the search
// degrades rather than fails.
func (s *Searcher) embedQuery(ctx context.Context, q string) ([]float32, error) {
	ectx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	vec, err := s.embedder.EmbedQuery(ectx, q)
	if err == nil && !slices.ContainsFunc(vec, func(x float32) bool { return x != 0 }) {
		err = errors.New("the embedder returned a zero vector")
	}
	return vec, err
}

// browse runs a browse-mode search: it reads one row more than the limit to
// learn whether a next page exists.
func (s *Searcher) browse(ctx context.Context, p searchPlan, out SearchOutput) (SearchOutput, error) {
	hits, err := s.index.Browse(ctx, IndexBrowse{
		Filter: p.filter, Prefer: p.prefer, Sort: p.sort, After: p.after, Limit: p.limit + 1,
	})
	if err != nil {
		return SearchOutput{}, err
	}
	more := len(hits) > p.limit
	if more {
		hits = hits[:p.limit]
	}
	out.Results = make([]SearchResult, len(hits))
	for i, h := range hits {
		out.Results[i] = SearchResult{Summary: h.Summary}
		if p.prefer != nil && h.Preferred {
			out.Results[i].Match = []MatchReason{MatchContext}
		}
	}
	if more {
		out.NextCursor = encodeCursor(p.binding, p.sort, p.prefer != nil, browseKey(p.sort, hits[len(hits)-1]))
	}
	return out, nil
}
