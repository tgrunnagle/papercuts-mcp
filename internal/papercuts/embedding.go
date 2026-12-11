package papercuts

import "context"

// Embedder is what the service needs from an embedder (internal/embed
// implements it). An embedder whose Model is empty, as embed's noop for
// EMBEDDING_ENABLED=false is, is disabled: the service never calls it.
type Embedder interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
}

// EmbeddedText is the text embedded for a papercut (docs/design/mvp.md
// § 6.2): its title; when it has a current root cause, a blank line and
// "Root cause: " with that root cause; a blank line and its description;
// then, when it has a current workaround, a blank line and "Workaround: "
// with that workaround. A papercut with neither embeds title, blank line,
// description. The report path and the backfill worker both build it here.
func EmbeddedText(title, description string, rootCause, workaround *string) string {
	s := title
	if rootCause != nil && *rootCause != "" {
		s += "\n\nRoot cause: " + *rootCause
	}
	s += "\n\n" + description
	if workaround != nil && *workaround != "" {
		s += "\n\nWorkaround: " + *workaround
	}
	return s
}

// embedReport embeds np's text and returns its vector and the model that
// made it. It returns nil when embedding is disabled or fails: the report
// is then stored without a vector, stale, for the backfill worker
// (docs/design/mvp.md § 6.3). The embedder bounds the call by
// EMBEDDING_TIMEOUT.
func (s *Service) embedReport(ctx context.Context, np NewPapercut) (vec []float32, model string) {
	if s.embedder == nil {
		return nil, ""
	}
	model = s.embedder.Model()
	if model == "" {
		return nil, ""
	}
	vs, err := s.embedder.EmbedDocuments(ctx, []string{EmbeddedText(np.Title, np.Description, nil, np.Workaround)})
	if err != nil || len(vs) != 1 || len(vs[0]) == 0 {
		return nil, ""
	}
	return vs[0], model
}
