package papercuts

import (
	"context"
	"time"
)

// MatchReason names why a search result matched (docs/design/mvp.md § 7.2).
type MatchReason string

// Match reasons.
const (
	MatchFullText MatchReason = "fulltext"
	MatchTrigram  MatchReason = "trigram"
	MatchVector   MatchReason = "vector"
	// MatchContext marks a result that matches context_prefer.
	MatchContext MatchReason = "context"
)

// MatchReasons lists every match reason, in the order a result lists them.
var MatchReasons = []MatchReason{MatchFullText, MatchTrigram, MatchVector, MatchContext}

// DegradedVector is the degraded entry of a search that ran without the
// vector list (docs/design/mvp.md § 6.3).
const DegradedVector = "vector"

// SearchState selects papercuts by their active flag.
type SearchState string

// Search states.
const (
	SearchStateActive   SearchState = "active"
	SearchStateInactive SearchState = "inactive"
	SearchStateAny      SearchState = "any"
)

// SearchStates lists every search state.
var SearchStates = []SearchState{SearchStateActive, SearchStateInactive, SearchStateAny}

// SearchSort orders a browse-mode search (docs/design/mvp.md § 7.3). Every
// sort is descending and ends with id descending.
type SearchSort string

// Browse sorts.
const (
	// SortLastSeen orders by last_seen_at; it is the default.
	SortLastSeen SearchSort = "last_seen"
	// SortOccurrences orders by occurrence_count.
	SortOccurrences SearchSort = "occurrences"
	// SortSeverity orders by severity, then occurrence_count.
	SortSeverity SearchSort = "severity"
	// SortCreated orders by created_at.
	SortCreated SearchSort = "created"
	// SortResolved orders by resolved_at; it needs state inactive.
	SortResolved SearchSort = "resolved"
)

// SearchSorts lists every browse sort.
var SearchSorts = []SearchSort{SortLastSeen, SortOccurrences, SortSeverity, SortCreated, SortResolved}

// Search limits (docs/design/mvp.md § 8.3). MaxSearchQueryLen is in
// characters (Unicode code points) of the redacted, trimmed query.
const (
	DefaultSearchLimit = 10
	MaxSearchLimit     = 50
	MaxSearchQueryLen  = 1000
)

// SearchFilter is the validated, defaulted filter every retrieval list and
// the browse query apply (docs/design/mvp.md § 7.1). A nil field does not
// restrict.
type SearchFilter struct {
	State         SearchState
	Type          *Type
	Resolution    *Resolution
	ContextFilter map[string]any
	SeverityMin   *Severity
	SeenSince     *time.Time
	ResolvedSince *time.Time
}

// Summary is the summary of a papercut that search returns
// (docs/design/mvp.md § 8.3), with the full current workaround: the MCP
// layer applies the 300-character cut.
type Summary struct {
	ID       int64    `json:"id"`
	Title    string   `json:"title"`
	Type     Type     `json:"type"`
	Severity Severity `json:"severity"`
	Active   bool     `json:"active"`
	// Resolution and ResolvedAt are nil while active.
	Resolution *Resolution `json:"resolution,omitempty"`
	ResolvedAt *time.Time  `json:"resolved_at,omitempty"`
	// DuplicateOf is set when the resolution is duplicate.
	DuplicateOf       *int64  `json:"duplicate_of,omitempty"`
	CurrentWorkaround *string `json:"current_workaround"`
	// RootCause is the papercut's current root cause (Projection's
	// CurrentRootCause), or nil when it has none.
	RootCause       *string   `json:"root_cause,omitempty"`
	OccurrenceCount int       `json:"occurrence_count"`
	LastSeenAt      time.Time `json:"last_seen_at"`
	CreatedAt       time.Time `json:"created_at"`
	// RepoName is the report context's repo_name when it is a string.
	RepoName *string `json:"repo_name,omitempty"`
	// FixPRURL is the metadata context's github.pr_url while the papercut is
	// active and the value is a string matching FixPRURLPattern: the pull
	// request of a fix in flight (docs/design/mvp.md § 4.5).
	FixPRURL *string `json:"fix_pr_url,omitempty"`
}

// FixPRURLPattern is the regular expression, in a syntax both Go and
// PostgreSQL accept, that a metadata context's github.pr_url must match for
// a summary to carry it as fix_pr_url (docs/design/mvp.md § 8.3). Metadata
// context is writable by any caller and the field reaches every search
// result, so only a GitHub pull request URL is lifted out.
const FixPRURLPattern = `^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+$`

// SearchResult is one search result: a summary, and in query mode its fused
// score. Match lists the reasons it matched: in query mode the lists that
// returned it, plus context when it matches context_prefer; in browse mode
// only context, for a preferred papercut.
type SearchResult struct {
	Summary
	Score *float64      `json:"score,omitempty"`
	Match []MatchReason `json:"match,omitempty"`
}

// SearchInput is a papercuts_search call. Every optional field is a pointer
// (or nil), so an omitted value is distinguishable from a zero one.
type SearchInput struct {
	// Query is the search text. Empty or whitespace-only, after redaction,
	// selects browse mode.
	Query      string
	State      *string
	Type       *string
	Resolution *string
	// ContextFilter and ContextPrefer are decoded JSON values; each must be
	// a JSON object when given.
	ContextFilter any
	ContextPrefer any
	SeverityMin   *string
	// SeenSince and ResolvedSince are RFC 3339 timestamps.
	SeenSince     *string
	ResolvedSince *string
	// Sort and Cursor are browse mode only. An empty Cursor is omitted.
	Sort   *string
	Limit  *int
	Cursor *string
}

// SearchOutput is the result of a search.
type SearchOutput struct {
	Results []SearchResult `json:"results"`
	// NextCursor is set in browse mode when more rows exist.
	NextCursor string `json:"next_cursor,omitempty"`
	// Degraded lists the retrieval signals the search ran without, or is
	// nil.
	Degraded []string `json:"degraded,omitempty"`
}

// IndexQuery is a query-mode search, as the Searcher hands it to the
// SearchIndex: validated, redacted, and embedded.
type IndexQuery struct {
	// Text is the redacted, trimmed query.
	Text string
	// Vector is the query's embedding, or nil to skip the vector list.
	Vector []float32
	// Model is the embedding model that made Vector.
	Model  string
	Filter SearchFilter
	// Prefer is context_prefer, or nil.
	Prefer map[string]any
	// Limit is the most results to return.
	Limit int
}

// BrowseKey is a browse row's position in its sort: the keyset a cursor
// carries (docs/design/mvp.md § 7.3). Only the fields the sort uses are
// meaningful: Time for last_seen, created, and resolved; Count for
// occurrences; Severity and Count for severity; Preferred when
// context_prefer is set.
type BrowseKey struct {
	Preferred bool
	Time      time.Time
	Severity  Severity
	Count     int
	ID        int64
}

// IndexBrowse is a browse-mode search, as the Searcher hands it to the
// SearchIndex.
type IndexBrowse struct {
	Filter SearchFilter
	// Prefer is context_prefer, or nil.
	Prefer map[string]any
	Sort   SearchSort
	// After is the cursor's position; only rows after it are returned. It is
	// nil on the first page.
	After *BrowseKey
	// Limit is the most rows to return.
	Limit int
}

// BrowseHit is one browse row.
type BrowseHit struct {
	Summary
	// Preferred is whether the papercut matches context_prefer; it is false
	// when none is set.
	Preferred bool
}

// SearchIndex runs searches over the database. internal/search implements
// it; this package declares it so that internal/search imports
// internal/papercuts for its types and never the reverse.
type SearchIndex interface {
	// Query runs the retrieval lists (the vector list only when Vector is
	// set) and fuses them, and returns at most Limit results in fused order,
	// each with its score and match reasons. Any list's error fails it.
	Query(ctx context.Context, q IndexQuery) ([]SearchResult, error)
	// Browse returns at most Limit filtered rows in the order of Sort,
	// preferred rows first when Prefer is set, after After when it is set.
	Browse(ctx context.Context, b IndexBrowse) ([]BrowseHit, error)
}

// QueryEmbedder embeds search queries (internal/embed implements it). An
// embedder whose Model is empty, as embed's noop for EMBEDDING_ENABLED=false
// is, is disabled: the Searcher never calls it.
type QueryEmbedder interface {
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
	Model() string
}
