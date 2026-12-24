package papercuts

import (
	"errors"
	"strings"
	"testing"
)

func asValidationError(t *testing.T, err error) *ValidationError {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error %v (%T) is not a *ValidationError", err, err)
	}
	return ve
}

func TestParseEnums(t *testing.T) {
	for _, v := range []string{"low", "medium", "high"} {
		got, err := ParseSeverity(v)
		if err != nil || string(got) != v {
			t.Errorf("ParseSeverity(%q) = %q, %v", v, got, err)
		}
	}
	if got, err := ParseSeverity(""); err != nil || got != SeverityMedium {
		t.Errorf("ParseSeverity(omitted) = %q, %v; want medium", got, err)
	}
	for _, v := range []string{"friction", "bug"} {
		got, err := ParseType(v)
		if err != nil || string(got) != v {
			t.Errorf("ParseType(%q) = %q, %v", v, got, err)
		}
	}
	if got, err := ParseType(""); err != nil || got != TypeFriction {
		t.Errorf("ParseType(omitted) = %q, %v; want friction", got, err)
	}
	for _, v := range []string{"fixed", "obsolete", "duplicate", "wont_fix", "invalid"} {
		got, err := ParseResolution(v)
		if err != nil || string(got) != v {
			t.Errorf("ParseResolution(%q) = %q, %v", v, got, err)
		}
	}
	for _, v := range []string{"note", "workaround", "occurrence", "state_change"} {
		got, err := ParseAddendumKind(v)
		if err != nil || string(got) != v {
			t.Errorf("ParseAddendumKind(%q) = %q, %v", v, got, err)
		}
	}
}

func TestParseEnumsRejectsUnknown(t *testing.T) {
	parsers := []struct {
		name    string
		parse   func(string) error
		allowed string
		inputs  []string
	}{
		{"severity", func(s string) error { _, err := ParseSeverity(s); return err },
			"low, medium, high", []string{"High", "critical", "MEDIUM"}},
		{"type", func(s string) error { _, err := ParseType(s); return err },
			"friction, bug", []string{"Bug", "feature", "FRICTION"}},
		{"resolution", func(s string) error { _, err := ParseResolution(s); return err },
			"fixed, obsolete, duplicate, wont_fix, invalid", []string{"Fixed", "wontfix", "closed", ""}},
		{"kind", func(s string) error { _, err := ParseAddendumKind(s); return err },
			"note, workaround, occurrence, state_change", []string{"Note", "comment", ""}},
	}
	for _, p := range parsers {
		for _, in := range p.inputs {
			err := p.parse(in)
			if err == nil {
				t.Errorf("%s %q: accepted", p.name, in)
				continue
			}
			ve := asValidationError(t, err)
			if ve.Field != p.name || ve.Rule != RuleEnum {
				t.Errorf("%s %q: field %q rule %q", p.name, in, ve.Field, ve.Rule)
			}
			if !strings.Contains(err.Error(), p.allowed) {
				t.Errorf("%s %q: message %q does not list %q", p.name, in, err, p.allowed)
			}
		}
	}
}

func TestSeverityOrder(t *testing.T) {
	order := []Severity{SeverityLow, SeverityMedium, SeverityHigh}
	for i, a := range order {
		for j, b := range order {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := a.Compare(b); got != want {
				t.Errorf("%s.Compare(%s) = %d, want %d", a, b, got, want)
			}
		}
	}
	if SeverityLow.Rank() >= SeverityMedium.Rank() || SeverityMedium.Rank() >= SeverityHigh.Rank() {
		t.Errorf("ranks not ascending: %d %d %d", SeverityLow.Rank(), SeverityMedium.Rank(), SeverityHigh.Rank())
	}
	if Severity("bogus").Rank() != 0 {
		t.Error("an unknown severity has a nonzero rank")
	}
}

func TestAgentWritableKinds(t *testing.T) {
	want := map[AddendumKind]bool{
		AddendumNote: true, AddendumWorkaround: true, AddendumRootCause: true,
		AddendumOccurrence: false, AddendumStateChange: false,
	}
	for k, w := range want {
		if got := k.AgentWritable(); got != w {
			t.Errorf("%s.AgentWritable() = %v, want %v", k, got, w)
		}
	}
	if len(AgentWritableKinds) != 3 {
		t.Errorf("AgentWritableKinds = %v, want exactly note, workaround, and root_cause", AgentWritableKinds)
	}
}
