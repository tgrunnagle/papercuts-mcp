package search

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// State selects papercuts by their metadata's active flag.
type State string

// States.
const (
	StateActive   State = "active"
	StateInactive State = "inactive"
	StateAny      State = "any"
)

// Filter restricts every retrieval list (docs/design/mvp.md § 7.1, § 8.3).
// State is required; every other field is optional, and a nil field does not
// restrict. Defaulting State and the rules that combine fields (for example
// that Resolution implies StateInactive) belong to the search entry point,
// not here: a Filter is applied as given.
type Filter struct {
	State State
	// Resolution keeps papercuts resolved this way.
	Resolution *papercuts.Resolution
	// ContextFilter keeps papercuts whose report, metadata, or non
	// state_change addendum context contains it (JSONB @>, § 4.3).
	ContextFilter map[string]any
	// SeverityMin keeps papercuts at this severity or higher.
	SeverityMin *papercuts.Severity
	// SeenSince keeps papercuts whose last_seen_at is at or after it.
	SeenSince *time.Time
	// ResolvedSince keeps papercuts whose resolved_at is at or after it.
	ResolvedSince *time.Time
}

// fromClause joins the three tables the filter reads. Every list selects
// from it, with p, m, and s as the aliases the filter's SQL uses.
const fromClause = `papercuts p
		JOIN papercut_metadata m ON m.papercut_id = p.id
		JOIN papercut_search s ON s.papercut_id = p.id`

// args collects a query's bound parameters and hands out their placeholders.
type args []any

// add binds v and returns its placeholder, such as $3.
func (a *args) add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}

// where returns f as a boolean SQL expression over fromClause, binding every
// value in a. It is the only filter builder: every list calls it, so the
// lists cannot drift apart. No value is written into the SQL text; only the
// fixed fragments below are.
func (f Filter) where(a *args) (string, error) {
	var conds []string
	switch f.State {
	case StateActive:
		conds = append(conds, "m.active")
	case StateInactive:
		conds = append(conds, "NOT m.active")
	case StateAny:
	default:
		return "", fmt.Errorf("search filter: state must be %q, %q, or %q, got %q",
			StateActive, StateInactive, StateAny, f.State)
	}
	if f.Resolution != nil {
		if _, err := papercuts.ParseResolution(string(*f.Resolution)); err != nil {
			return "", fmt.Errorf("search filter: %w", err)
		}
		conds = append(conds, "m.resolution = "+a.add(string(*f.Resolution))+"::text::resolution")
	}
	if f.ContextFilter != nil {
		p := a.add(f.ContextFilter) + "::jsonb"
		// A state_change addendum's context records the server's own state
		// bookkeeping (§ 4.2), never where the papercut was seen, so it
		// never matches.
		conds = append(conds, "(p.context @> "+p+
			" OR m.context @> "+p+
			" OR EXISTS (SELECT 1 FROM addendums a WHERE a.papercut_id = p.id"+
			" AND a.kind <> 'state_change' AND a.context @> "+p+"))")
	}
	if f.SeverityMin != nil {
		if f.SeverityMin.Rank() == 0 {
			return "", fmt.Errorf("search filter: severity_min must be one of %v, got %q",
				papercuts.Severities, string(*f.SeverityMin))
		}
		// The severity enum is declared low, medium, high, so >= follows
		// that order.
		conds = append(conds, "m.severity >= "+a.add(string(*f.SeverityMin))+"::text::severity")
	}
	if f.SeenSince != nil {
		conds = append(conds, "s.last_seen_at >= "+a.add(*f.SeenSince))
	}
	if f.ResolvedSince != nil {
		conds = append(conds, "m.resolved_at >= "+a.add(*f.ResolvedSince))
	}
	if len(conds) == 0 {
		return "true", nil
	}
	return strings.Join(conds, " AND "), nil
}
