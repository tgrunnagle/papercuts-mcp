package mcpserver

import (
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// MaxSummaryWorkaround is the most characters (Unicode code points) of
// current_workaround a summary carries (docs/design/mvp.md § 8.3).
const MaxSummaryWorkaround = 300

// summary is the § 8.3 summary that search and the write tools return. It
// stays small, so a search is cheap in the agent's context window: it never
// holds a context or a description, and its current_workaround is cut.
type summary struct {
	ID       int64              `json:"id"`
	Title    string             `json:"title"`
	Type     papercuts.Type     `json:"type"`
	Severity papercuts.Severity `json:"severity"`
	Active   bool               `json:"active"`
	// Resolution and ResolvedAt are present only while inactive.
	Resolution *papercuts.Resolution `json:"resolution,omitempty"`
	ResolvedAt *time.Time            `json:"resolved_at,omitempty"`
	// DuplicateOf is present when the resolution is duplicate.
	DuplicateOf *int64 `json:"duplicate_of,omitempty"`
	// CurrentWorkaround is null when the papercut has no workaround.
	CurrentWorkaround   *string `json:"current_workaround"`
	WorkaroundTruncated bool    `json:"workaround_truncated"`
	// RootCause is the papercut's current root cause, present when it has
	// one. It is at most 300 characters, so it is never cut.
	RootCause       *string   `json:"root_cause,omitempty"`
	OccurrenceCount int       `json:"occurrence_count"`
	LastSeenAt      time.Time `json:"last_seen_at"`
	CreatedAt       time.Time `json:"created_at"`
	// RepoName is the report context's repo_name, when it has one.
	RepoName *string `json:"repo_name,omitempty"`
	// FixPRURL is the pull request of a fix in flight: the metadata context's
	// github.pr_url while the papercut is active, when it is a GitHub pull
	// request URL.
	FixPRURL *string `json:"fix_pr_url,omitempty"`
	// Score and Match are set on search results: Score only in query mode.
	Score *float64                `json:"score,omitempty"`
	Match []papercuts.MatchReason `json:"match,omitempty"`
}

// newSummary encodes a service-level summary as the § 8.3 summary. It is the
// only place that cuts current_workaround to MaxSummaryWorkaround characters
// and sets workaround_truncated; the service layer returns the full text.
func newSummary(s papercuts.Summary) summary {
	out := summary{
		ID:              s.ID,
		Title:           s.Title,
		Type:            s.Type,
		Severity:        s.Severity,
		Active:          s.Active,
		Resolution:      s.Resolution,
		ResolvedAt:      s.ResolvedAt,
		DuplicateOf:     s.DuplicateOf,
		RootCause:       s.RootCause,
		OccurrenceCount: s.OccurrenceCount,
		LastSeenAt:      s.LastSeenAt,
		CreatedAt:       s.CreatedAt,
		RepoName:        s.RepoName,
		FixPRURL:        s.FixPRURL,
	}
	if w := s.CurrentWorkaround; w != nil {
		cut, truncated := truncate(*w, MaxSummaryWorkaround)
		out.CurrentWorkaround, out.WorkaroundTruncated = &cut, truncated
	}
	return out
}

// newSearchSummary encodes a search result: its summary, plus its score and
// match reasons.
func newSearchSummary(r papercuts.SearchResult) summary {
	out := newSummary(r.Summary)
	out.Score, out.Match = r.Score, r.Match
	return out
}

// truncate cuts s to at most n characters, and reports whether it cut.
func truncate(s string, n int) (string, bool) {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos], true
		}
		i++
	}
	return s, false
}
