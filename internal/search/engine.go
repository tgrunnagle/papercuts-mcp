package search

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// Engine is the search index of the service layer: it runs the retrieval
// lists concurrently and fuses them, and runs browse-mode reads
// (docs/design/mvp.md § 7.2, § 7.3).
type Engine struct {
	lists *Lists
	// dims is EMBEDDING_DIMENSIONS, which the vector list checks a query
	// vector against.
	dims int
}

var _ papercuts.SearchIndex = (*Engine)(nil)

// NewEngine returns an Engine over lists. dims is the configured
// EMBEDDING_DIMENSIONS.
func NewEngine(lists *Lists, dims int) *Engine {
	return &Engine{lists: lists, dims: dims}
}

// toFilter converts the service's filter to the lists' filter.
func toFilter(f papercuts.SearchFilter) Filter {
	return Filter{
		State:         State(f.State),
		Type:          f.Type,
		Resolution:    f.Resolution,
		ContextFilter: f.ContextFilter,
		SeverityMin:   f.SeverityMin,
		SeenSince:     f.SeenSince,
		ResolvedSince: f.ResolvedSince,
	}
}

// Query runs the full-text and trigram lists, and the vector list when
// q.Vector is set, concurrently. The first list to fail cancels the others
// and fails the query. It then finds which candidates match q.Prefer, fuses
// the lists (Fuse), and returns the top q.Limit results with their
// summaries.
func (e *Engine) Query(ctx context.Context, q papercuts.IndexQuery) ([]papercuts.SearchResult, error) {
	f := toFilter(q.Filter)
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type job struct {
		match papercuts.MatchReason
		run   func(context.Context) ([]int64, error)
	}
	jobs := []job{
		{papercuts.MatchFullText, func(c context.Context) ([]int64, error) { return e.lists.FullText(c, q.Text, f) }},
		{papercuts.MatchTrigram, func(c context.Context) ([]int64, error) { return e.lists.Trigram(c, q.Text, f) }},
	}
	if q.Vector != nil {
		jobs = append(jobs, job{papercuts.MatchVector, func(c context.Context) ([]int64, error) {
			hits, err := e.lists.Vector(c, q.Vector, q.Model, e.dims, f)
			ids := make([]int64, len(hits))
			for i, h := range hits {
				ids[i] = h.ID
			}
			return ids, err
		}})
	}
	lists := make([]RankedList, len(jobs))
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for i, j := range jobs {
		wg.Go(func() {
			ids, err := j.run(lctx)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			lists[i] = RankedList{Match: j.match, IDs: ids}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	var preferred map[int64]bool
	if q.Prefer != nil {
		var err error
		if preferred, err = e.preferred(ctx, candidates(lists), q.Prefer); err != nil {
			return nil, err
		}
	}
	fused := Fuse(lists, preferred)
	if len(fused) > q.Limit {
		fused = fused[:q.Limit]
	}
	ids := make([]int64, len(fused))
	for i, r := range fused {
		ids[i] = r.ID
	}
	sums, err := e.summaries(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]papercuts.SearchResult, 0, len(fused))
	for _, r := range fused {
		s, ok := sums[r.ID]
		if !ok {
			// Hard deletes are not exposed; only an operator's manual
			// cleanup between the lists and this read gets here.
			continue
		}
		score := r.Score
		out = append(out, papercuts.SearchResult{Summary: s, Score: &score, Match: r.Match})
	}
	return out, nil
}

// candidates returns the distinct ids of lists.
func candidates(lists []RankedList) []int64 {
	seen := map[int64]bool{}
	var ids []int64
	for _, l := range lists {
		for _, id := range l.IDs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// preferred returns which of ids match prefer, by the containment rule
// context_filter uses (contextContains).
func (e *Engine) preferred(ctx context.Context, ids []int64, prefer map[string]any) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	var a args
	idp := a.add(ids)
	pp := a.add(prefer) + "::jsonb"
	got, err := collectIDs(e.lists.pool.Query(ctx, `SELECT p.id
		FROM `+fromClause+`
		WHERE p.id = ANY(`+idp+`) AND `+contextContains(pp), a...))
	if err != nil {
		return nil, fmt.Errorf("search context preference: %w", err)
	}
	for _, id := range got {
		out[id] = true
	}
	return out, nil
}

// summaryColumns are the columns scanSummary reads, over fromClause.
// root_cause is the projection's current_root_cause. repo_name is read only
// when it is a string; fix_pr_url only while the papercut is active and its
// metadata context's github.pr_url is a string matching
// papercuts.FixPRURLPattern.
const summaryColumns = `p.id, p.title, m.type::text, m.severity::text, m.active, m.resolution::text, m.resolved_at,
		m.duplicate_of, s.current_workaround, s.current_root_cause, s.occurrence_count, s.last_seen_at, p.created_at,
		CASE WHEN jsonb_typeof(p.context->'repo_name') = 'string' THEN p.context->>'repo_name' END,
		CASE WHEN m.active AND jsonb_typeof(m.context->'github'->'pr_url') = 'string'
			AND m.context->'github'->>'pr_url' ~ '` + papercuts.FixPRURLPattern + `'
			THEN m.context->'github'->>'pr_url' END`

// scanSummary scans summaryColumns, then extra.
func scanSummary(row pgx.CollectableRow, extra ...any) (papercuts.Summary, error) {
	var (
		s          papercuts.Summary
		typ        string
		severity   string
		resolution *string
	)
	dest := append([]any{&s.ID, &s.Title, &typ, &severity, &s.Active, &resolution, &s.ResolvedAt,
		&s.DuplicateOf, &s.CurrentWorkaround, &s.RootCause, &s.OccurrenceCount, &s.LastSeenAt, &s.CreatedAt, &s.RepoName, &s.FixPRURL}, extra...)
	if err := row.Scan(dest...); err != nil {
		return papercuts.Summary{}, err
	}
	s.Type, s.Severity = papercuts.Type(typ), papercuts.Severity(severity)
	if resolution != nil {
		r := papercuts.Resolution(*resolution)
		s.Resolution = &r
	}
	return s, nil
}

// summaries reads the summaries of ids, by id.
func (e *Engine) summaries(ctx context.Context, ids []int64) (map[int64]papercuts.Summary, error) {
	out := map[int64]papercuts.Summary{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := e.lists.pool.Query(ctx, `SELECT `+summaryColumns+`
		FROM `+fromClause+`
		WHERE p.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("search summaries: %w", err)
	}
	sums, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (papercuts.Summary, error) { return scanSummary(r) })
	if err != nil {
		return nil, fmt.Errorf("search summaries: %w", err)
	}
	for _, s := range sums {
		out[s.ID] = s
	}
	return out, nil
}

// sortKeys returns the SQL expressions, over fromClause, that a browse sort
// orders by, before the id tie-break. Every one is non-null for the rows its
// sort applies to: sort=resolved requires state inactive, whose rows all
// have a resolved_at.
func sortKeys(sort papercuts.SearchSort) ([]string, error) {
	switch sort {
	case papercuts.SortLastSeen:
		return []string{"s.last_seen_at"}, nil
	case papercuts.SortOccurrences:
		return []string{"s.occurrence_count"}, nil
	case papercuts.SortSeverity:
		return []string{"m.severity", "s.occurrence_count"}, nil
	case papercuts.SortCreated:
		return []string{"p.created_at"}, nil
	case papercuts.SortResolved:
		return []string{"m.resolved_at"}, nil
	}
	return nil, enumError("sort", string(sort), papercuts.SearchSorts)
}

// keyValues binds k's values for sort's keys, in sortKeys order.
func keyValues(a *args, sort papercuts.SearchSort, k papercuts.BrowseKey) []string {
	switch sort {
	case papercuts.SortOccurrences:
		return []string{a.add(int32(k.Count))}
	case papercuts.SortSeverity:
		return []string{a.add(string(k.Severity)) + "::text::severity", a.add(int32(k.Count))}
	default:
		return []string{a.add(k.Time) + "::timestamptz"}
	}
}

// Browse returns up to b.Limit filtered rows ordered by b.Sort, every key
// descending, then id descending; with b.Prefer set, preferred rows come
// first. With b.After set, only rows after that keyset are returned: the
// row comparison (preferred, sort keys, id) < (after's values) follows the
// all-descending order.
func (e *Engine) Browse(ctx context.Context, b papercuts.IndexBrowse) ([]papercuts.BrowseHit, error) {
	keys, err := sortKeys(b.Sort)
	if err != nil {
		return nil, err
	}
	var a args
	where, err := toFilter(b.Filter).where(&a)
	if err != nil {
		return nil, err
	}
	pref := "false"
	if b.Prefer != nil {
		pref = contextContains(a.add(b.Prefer) + "::jsonb")
	}
	if b.After != nil {
		var lhs, rhs []string
		if b.Prefer != nil {
			lhs, rhs = append(lhs, pref), append(rhs, a.add(b.After.Preferred))
		}
		lhs, rhs = append(lhs, keys...), append(rhs, keyValues(&a, b.Sort, *b.After)...)
		lhs, rhs = append(lhs, "p.id"), append(rhs, a.add(b.After.ID))
		where += " AND (" + strings.Join(lhs, ", ") + ") < (" + strings.Join(rhs, ", ") + ")"
	}
	var order []string
	if b.Prefer != nil {
		order = append(order, "preferred DESC")
	}
	for _, k := range keys {
		order = append(order, k+" DESC")
	}
	order = append(order, "p.id DESC")
	sql := `SELECT ` + summaryColumns + `, ` + pref + ` AS preferred
		FROM ` + fromClause + `
		WHERE ` + where + `
		ORDER BY ` + strings.Join(order, ", ") + `
		LIMIT ` + a.add(b.Limit)
	rows, err := e.lists.pool.Query(ctx, sql, a...)
	if err != nil {
		return nil, fmt.Errorf("search browse: %w", err)
	}
	hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (papercuts.BrowseHit, error) {
		var h papercuts.BrowseHit
		s, err := scanSummary(r, &h.Preferred)
		h.Summary = s
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("search browse: %w", err)
	}
	return hits, nil
}
