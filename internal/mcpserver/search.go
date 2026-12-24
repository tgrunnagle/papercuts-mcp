package mcpserver

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// SearchToolName is the name of the search tool.
const SearchToolName = "papercuts_search"

const searchDescription = "Search known papercuts (gotchas, workarounds, known issues, flaky tools, bugs) before non-trivial work and before reporting one. " +
	"With a query, results are ranked by relevance (full-text, fuzzy title, and semantic matching) in one page; " +
	"each result has a score and the match reasons. " +
	"Without a query, it browses: a filtered list in sort order, paged with next_cursor. " +
	"Pass your context in context_prefer (e.g. {\"repo_name\": \"org/repo\"}) to rank matching papercuts first, " +
	"or in context_filter to return only those. " +
	"Each result has a type, friction or bug; pass type to return only one of them, or omit it for both. " +
	"Results are summaries with current_workaround cut to 300 characters; call papercuts_get for the full papercut. " +
	"A result's root_cause, when present, is what an agent found actually causes it: a papercut whose root_cause matches your problem " +
	"is probably the same papercut, even when its title names another symptom; read it with papercuts_get to confirm. " +
	"A result with fix_pr_url is an active papercut with a fix in flight: check that pull request's state before starting another fix. " +
	"degraded: [\"vector\"] means semantic matching was unavailable for this search."

// searchIn is the papercuts_search input (docs/design/mvp.md § 8.3,
// § 7.3). Optional values are pointers, so the service can tell omitted
// from zero.
type searchIn struct {
	Query         string         `json:"query,omitempty" jsonschema:"What to search for, in words (at most 1000 characters). Omit, or leave empty, to browse instead."`
	State         *string        `json:"state,omitempty" jsonschema:"Which papercuts to return by state: active (the default), inactive (resolved), or any. resolution and resolved_since imply inactive."`
	Type          *string        `json:"type,omitempty" jsonschema:"Only papercuts of this type: friction or bug. Omit it for both."`
	Resolution    *string        `json:"resolution,omitempty" jsonschema:"Only inactive papercuts resolved this way."`
	ContextFilter map[string]any `json:"context_filter,omitempty" jsonschema:"A JSON object: return only papercuts whose report, metadata, or an addendum has a context containing these key-value pairs, e.g. {\"repo_name\": \"org/repo\"}."`
	ContextPrefer map[string]any `json:"context_prefer,omitempty" jsonschema:"A JSON object: rank papercuts whose context contains these key-value pairs first, without excluding others; such results have \"context\" in match."`
	SeverityMin   *string        `json:"severity_min,omitempty" jsonschema:"Only papercuts at least this severe."`
	SeenSince     *string        `json:"seen_since,omitempty" jsonschema:"Only papercuts last seen at or after this RFC 3339 timestamp, e.g. 2026-11-01T00:00:00Z."`
	ResolvedSince *string        `json:"resolved_since,omitempty" jsonschema:"Only papercuts resolved at or after this RFC 3339 timestamp; implies state inactive."`
	Sort          *string        `json:"sort,omitempty" jsonschema:"Browse order, always descending: last_seen (the default), occurrences, severity, created, or resolved (needs state inactive). Browse mode only: not allowed with query."`
	Limit         *int           `json:"limit,omitempty" jsonschema:"The most results to return, 1 to 50 (default 10)."`
	Cursor        *string        `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous page, passed unchanged with the same filters, context_prefer, and sort. Browse mode only: not allowed with query."`
}

// searchOut is the papercuts_search output.
type searchOut struct {
	Results []summary `json:"results"`
	// NextCursor is present in browse mode when more results exist.
	NextCursor string `json:"next_cursor,omitempty"`
	// Degraded lists the retrieval signals the search ran without.
	Degraded []string `json:"degraded,omitempty"`
}

var searchInputSchema = inputSchema[searchIn](func(p map[string]*jsonschema.Schema) {
	p["state"].Enum = enum(papercuts.SearchStates)
	p["type"].Enum = enum(papercuts.Types)
	p["resolution"].Enum = enum(papercuts.Resolutions)
	p["severity_min"].Enum = enum(papercuts.Severities)
	p["sort"].Enum = enum(papercuts.SearchSorts)
	p["seen_since"].Format = "date-time"
	p["resolved_since"].Format = "date-time"
})

func addSearchTool(s *mcp.Server, opts Options) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        SearchToolName,
		Description: searchDescription,
		InputSchema: searchInputSchema,
		Annotations: readOnly("Search papercuts"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, searchOut, error) {
		res, err := opts.Searcher.Search(ctx, in.service())
		if err != nil {
			return toolError[searchOut](ctx, opts.Logger, SearchToolName, err)
		}
		out := searchOut{Results: make([]summary, len(res.Results)), NextCursor: res.NextCursor, Degraded: res.Degraded}
		for i, r := range res.Results {
			out.Results[i] = newSearchSummary(r)
		}
		return result(out)
	})
}

// service converts the input to the service's search input.
func (in searchIn) service() papercuts.SearchInput {
	out := papercuts.SearchInput{
		Query:         in.Query,
		State:         in.State,
		Type:          in.Type,
		Resolution:    in.Resolution,
		SeverityMin:   in.SeverityMin,
		SeenSince:     in.SeenSince,
		ResolvedSince: in.ResolvedSince,
		Sort:          in.Sort,
		Limit:         in.Limit,
		Cursor:        in.Cursor,
	}
	// A nil map is an omitted object: keep the interface nil, so the
	// service does not see a typed nil.
	if in.ContextFilter != nil {
		out.ContextFilter = in.ContextFilter
	}
	if in.ContextPrefer != nil {
		out.ContextPrefer = in.ContextPrefer
	}
	return out
}
