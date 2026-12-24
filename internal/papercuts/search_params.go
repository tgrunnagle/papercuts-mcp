package papercuts

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// searchPlan is a search after its parameters have been checked and
// defaulted: everything the Searcher needs, and nothing that still has to be
// validated.
type searchPlan struct {
	// query is the redacted, trimmed query; empty selects browse mode.
	query  string
	filter SearchFilter
	// prefer is context_prefer, or nil.
	prefer map[string]any
	// sort is the browse sort; it is SortLastSeen in query mode.
	sort  SearchSort
	limit int
	// after is the decoded cursor's position, or nil.
	after *BrowseKey
	// binding is the hash the cursor is bound to (cursorBinding).
	binding string
}

// timestampForm is the accepted form of seen_since and resolved_since.
const timestampForm = "an RFC 3339 timestamp, such as 2026-01-02T15:04:05Z"

// planSearch checks a search's parameters (docs/design/mvp.md § 7.3) and
// returns its plan. query is the redacted, trimmed query. It is pure: it
// makes no embedder or database call, so a rejected search makes none.
//
// Checks run in this order, and the first failure is returned: the query's
// characters and length, each parameter's own form (enums, timestamps, limit, the
// context objects), the rules that combine parameters, and last the cursor.
func planSearch(query string, in SearchInput) (searchPlan, error) {
	p := searchPlan{query: query, limit: DefaultSearchLimit}
	if strings.IndexByte(query, 0) >= 0 {
		return searchPlan{}, &ValidationError{Field: "query", Rule: RuleNUL}
	}
	if n := utf8.RuneCountInString(query); n > MaxSearchQueryLen {
		return searchPlan{}, &ValidationError{
			Field: "query", Rule: RuleLength, Limit: lengthLimit(0, MaxSearchQueryLen),
			Detail: "got " + strconv.Itoa(n) + " characters",
		}
	}

	var state *SearchState
	if in.State != nil {
		v, err := parseEnum("state", *in.State, SearchStates)
		if err != nil {
			return searchPlan{}, err
		}
		state = &v
	}
	if in.Type != nil {
		v, err := parseEnum("type", *in.Type, Types)
		if err != nil {
			return searchPlan{}, err
		}
		p.filter.Type = &v
	}
	if in.Resolution != nil {
		v, err := parseEnum("resolution", *in.Resolution, Resolutions)
		if err != nil {
			return searchPlan{}, err
		}
		p.filter.Resolution = &v
	}
	if in.SeverityMin != nil {
		v, err := parseEnum("severity_min", *in.SeverityMin, Severities)
		if err != nil {
			return searchPlan{}, err
		}
		p.filter.SeverityMin = &v
	}
	var sort *SearchSort
	if in.Sort != nil {
		v, err := parseEnum("sort", *in.Sort, SearchSorts)
		if err != nil {
			return searchPlan{}, err
		}
		sort = &v
	}
	var err error
	if p.filter.SeenSince, err = parseTimestamp("seen_since", in.SeenSince); err != nil {
		return searchPlan{}, err
	}
	if p.filter.ResolvedSince, err = parseTimestamp("resolved_since", in.ResolvedSince); err != nil {
		return searchPlan{}, err
	}
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > MaxSearchLimit {
			return searchPlan{}, &ValidationError{
				Field: "limit", Rule: RuleRange, Limit: "1 to " + strconv.Itoa(MaxSearchLimit),
				Detail: "got " + strconv.Itoa(*in.Limit),
			}
		}
		p.limit = *in.Limit
	}
	if p.filter.ContextFilter, err = searchContext("context_filter", in.ContextFilter); err != nil {
		return searchPlan{}, err
	}
	if p.prefer, err = searchContext("context_prefer", in.ContextPrefer); err != nil {
		return searchPlan{}, err
	}
	cursor := ""
	if in.Cursor != nil {
		cursor = *in.Cursor
	}

	if query != "" {
		if sort != nil {
			return searchPlan{}, conflict("sort", "sort applies only to browse mode (an empty query); "+
				"a search with a query is ranked by relevance. Omit sort, or omit query to browse")
		}
		if cursor != "" {
			return searchPlan{}, conflict("cursor", "cursor applies only to browse mode (an empty query); "+
				"a search with a query returns a single page. Omit cursor")
		}
	}
	if err := applyState(&p.filter, state); err != nil {
		return searchPlan{}, err
	}
	p.sort = SortLastSeen
	if sort != nil {
		p.sort = *sort
	}
	if p.sort == SortResolved && p.filter.State != SearchStateInactive {
		return searchPlan{}, conflict("sort", "sort: resolved requires state: inactive, given or implied by "+
			"resolution or resolved_since, because active papercuts have no resolved_at; got state: "+
			string(p.filter.State))
	}

	p.binding = cursorBinding(p.filter, p.prefer, p.sort)
	if cursor != "" {
		k, err := decodeCursor(cursor, p.binding, p.sort, p.prefer != nil)
		if err != nil {
			return searchPlan{}, err
		}
		p.after = &k
	}
	return p, nil
}

// applyState sets f.State from the given state, defaulting it to active, or
// to inactive when resolution or resolved_since is set, and rejects those two
// with state active, which could never match.
func applyState(f *SearchFilter, state *SearchState) error {
	var implying []string
	if f.Resolution != nil {
		implying = append(implying, "resolution")
	}
	if f.ResolvedSince != nil {
		implying = append(implying, "resolved_since")
	}
	switch {
	case state == nil && len(implying) > 0:
		f.State = SearchStateInactive
	case state == nil:
		f.State = SearchStateActive
	default:
		f.State = *state
	}
	if f.State == SearchStateActive && len(implying) > 0 {
		names := strings.Join(implying, " and ")
		return conflict(implying[0], names+" cannot be combined with state: active, because only inactive "+
			"papercuts are resolved; omit state (then "+names+" imply state: inactive) or pass state: inactive")
	}
	return nil
}

func conflict(field, msg string) *ValidationError {
	return &ValidationError{Field: field, Rule: RuleConflict, Detail: msg}
}

// parseEnum parses a value of an enum parameter; the empty string is not a
// value.
func parseEnum[T ~string](field, s string, allowed []T) (T, error) {
	if slices.Contains(allowed, T(s)) {
		return T(s), nil
	}
	return "", enumError(field, s, allowed)
}

// parseTimestamp parses an optional RFC 3339 timestamp.
func parseTimestamp(field string, s *string) (*time.Time, error) {
	if s == nil {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		got := *s
		if r := []rune(got); len(r) > maxEchoLen {
			got = string(r[:maxEchoLen]) + "…"
		}
		return nil, &ValidationError{Field: field, Rule: RuleFormat, Limit: timestampForm, Detail: "got " + strconv.Quote(got)}
	}
	return &t, nil
}

// searchContext checks an optional context_filter or context_prefer: a JSON
// object under the § 4.3 rules for keys, value types, depth, and size.
func searchContext(field string, v any) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, &ValidationError{Field: field, Rule: RuleObject, Detail: "got " + jsonKind(v)}
	}
	if obj == nil {
		return nil, nil
	}
	if err := ValidateContext(obj); err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			ve.Field = field
		}
		return nil, err
	}
	return obj, nil
}
