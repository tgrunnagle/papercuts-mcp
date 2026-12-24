package search

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

const hostile = "a'; DROP TABLE papercuts; --"

func TestFilterWhereBindsEveryValue(t *testing.T) {
	typ := papercuts.TypeBug
	res := papercuts.ResolutionFixed
	sev := papercuts.SeverityMedium
	seen := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	resolved := seen.Add(time.Hour)
	ctxFilter := map[string]any{"repo_name": hostile, hostile: []any{hostile}}
	f := Filter{
		State: StateInactive, Type: &typ, Resolution: &res, ContextFilter: ctxFilter,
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
	want := args{"query", "bug", "fixed", ctxFilter, "medium", seen, resolved}
	if !reflect.DeepEqual(a, want) {
		t.Errorf("args = %#v, want %#v", a, want)
	}
	for _, frag := range []string{
		"NOT m.active",
		"m.type = $2::text::papercut_type",
		"m.resolution = $3::text::resolution",
		"p.context @> $4::jsonb",
		"m.context @> $4::jsonb",
		"a.kind <> 'state_change' AND a.context @> $4::jsonb",
		"m.severity >= $5::text::severity",
		"s.last_seen_at >= $6",
		"m.resolved_at >= $7",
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
	badType := papercuts.Type(hostile)
	emptyType := papercuts.Type("")
	badRes := papercuts.Resolution(hostile)
	badSev := papercuts.Severity(hostile)
	emptySev := papercuts.Severity("")
	for name, tc := range map[string]struct {
		f     Filter
		field string
	}{
		"empty state":      {Filter{}, "state"},
		"unknown state":    {Filter{State: State(hostile)}, "state"},
		"type":             {Filter{State: StateAny, Type: &badType}, "type"},
		"empty type":       {Filter{State: StateAny, Type: &emptyType}, "type"},
		"resolution":       {Filter{State: StateAny, Resolution: &badRes}, "resolution"},
		"severity_min":     {Filter{State: StateAny, SeverityMin: &badSev}, "severity_min"},
		"empty severity":   {Filter{State: StateAny, SeverityMin: &emptySev}, "severity_min"},
		"state is checked": {Filter{State: "Active"}, "state"},
	} {
		var a args
		sql, err := tc.f.where(&a)
		var ve *papercuts.ValidationError
		if !errors.As(err, &ve) || ve.Field != tc.field || ve.Rule != papercuts.RuleEnum {
			t.Errorf("%s: where = %q, %v; want a %s enum *papercuts.ValidationError", name, sql, err, tc.field)
		}
	}
}
