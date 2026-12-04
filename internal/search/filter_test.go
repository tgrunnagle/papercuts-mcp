package search

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

const hostile = "a'; DROP TABLE papercuts; --"

func TestFilterWhereBindsEveryValue(t *testing.T) {
	res := papercuts.ResolutionFixed
	sev := papercuts.SeverityMedium
	seen := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	resolved := seen.Add(time.Hour)
	ctxFilter := map[string]any{"repo_name": hostile, hostile: []any{hostile}}
	f := Filter{
		State: StateInactive, Resolution: &res, ContextFilter: ctxFilter,
		SeverityMin: &sev, SeenSince: &seen, ResolvedSince: &resolved,
	}
	a := args{"query"}
	sql, err := f.where(&a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sql, "DROP") || strings.Contains(sql, "repo_name") {
		t.Errorf("a filter value reached the SQL text: %s", sql)
	}
	want := args{"query", "fixed", ctxFilter, "medium", seen, resolved}
	if !reflect.DeepEqual(a, want) {
		t.Errorf("args = %#v, want %#v", a, want)
	}
	for _, frag := range []string{
		"NOT m.active",
		"m.resolution = $2::text::resolution",
		"p.context @> $3::jsonb",
		"m.context @> $3::jsonb",
		"a.kind <> 'state_change' AND a.context @> $3::jsonb",
		"m.severity >= $4::text::severity",
		"s.last_seen_at >= $5",
		"m.resolved_at >= $6",
	} {
		if !strings.Contains(sql, frag) {
			t.Errorf("where clause lacks %q:\n%s", frag, sql)
		}
	}
}

func TestFilterWhereState(t *testing.T) {
	for state, want := range map[State]string{
		StateActive:   "m.active",
		StateInactive: "NOT m.active",
		StateAny:      "true",
	} {
		var a args
		got, err := Filter{State: state}.where(&a)
		if err != nil || got != want || len(a) != 0 {
			t.Errorf("state %q: where = %q, %v, args %v; want %q", state, got, err, a, want)
		}
	}
}

func TestFilterWhereRejectsInvalidValues(t *testing.T) {
	badRes := papercuts.Resolution(hostile)
	badSev := papercuts.Severity(hostile)
	emptySev := papercuts.Severity("")
	for name, f := range map[string]Filter{
		"empty state":      {},
		"unknown state":    {State: State(hostile)},
		"resolution":       {State: StateAny, Resolution: &badRes},
		"severity_min":     {State: StateAny, SeverityMin: &badSev},
		"empty severity":   {State: StateAny, SeverityMin: &emptySev},
		"state is checked": {State: "Active"},
	} {
		var a args
		if sql, err := f.where(&a); err == nil {
			t.Errorf("%s: want an error, got %q", name, sql)
		}
	}
}

func TestNewTrigramThreshold(t *testing.T) {
	for _, v := range []float64{-0.1, 1.1, math.NaN()} {
		if _, err := New(nil, v); err == nil {
			t.Errorf("New(%v): want an error", v)
		}
	}
	l, err := New(nil, DefaultTrigramThreshold)
	if err != nil || l.trigramThreshold != "0.3" {
		t.Errorf("New(0.3) = %+v, %v; want threshold \"0.3\"", l, err)
	}
}
