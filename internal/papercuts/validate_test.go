package papercuts

import (
	"strings"
	"testing"
)

func ptr(s string) *string { return &s }

func TestValidateTitle(t *testing.T) {
	for _, n := range []int{1, 200} {
		if err := ValidateTitle(strings.Repeat("a", n)); err != nil {
			t.Errorf("title of %d: %v", n, err)
		}
	}
	for _, n := range []int{0, 201} {
		err := ValidateTitle(strings.Repeat("a", n))
		if err == nil {
			t.Errorf("title of %d accepted", n)
			continue
		}
		ve := asValidationError(t, err)
		if ve.Field != "title" {
			t.Errorf("title of %d: field %q", n, ve.Field)
		}
		if !strings.Contains(err.Error(), "title") || !strings.Contains(err.Error(), "1 to 200 characters") {
			t.Errorf("title of %d: message %q lacks the field or limit", n, err)
		}
	}
}

func TestValidateTextLimits(t *testing.T) {
	cases := []struct {
		field    string
		validate func(string) error
	}{
		{"description", ValidateDescription},
		{"workaround", func(s string) error { return ValidateWorkaround(&s) }},
		{"body", func(s string) error { return ValidateAddendumBody(AddendumNote, &s) }},
		{"body", func(s string) error { return ValidateAddendumBody(AddendumOccurrence, &s) }},
		{"resolution_note", ValidateResolutionNote},
	}
	for _, c := range cases {
		if err := c.validate(strings.Repeat("x", 8000)); err != nil {
			t.Errorf("%s of 8000: %v", c.field, err)
		}
		err := c.validate(strings.Repeat("x", 8001))
		if err == nil {
			t.Errorf("%s of 8001 accepted", c.field)
			continue
		}
		ve := asValidationError(t, err)
		if ve.Field != c.field || ve.Rule != RuleLength {
			t.Errorf("%s of 8001: field %q rule %q", c.field, ve.Field, ve.Rule)
		}
		if !strings.HasPrefix(err.Error(), c.field+":") || !strings.Contains(err.Error(), "8000 characters") {
			t.Errorf("%s of 8001: message %q", c.field, err)
		}
	}
}

func TestLengthCountsCharactersNotBytes(t *testing.T) {
	const ch = "\U0001F600" // 4 bytes in UTF-8
	title := strings.Repeat(ch, 200)
	if len(title) != 800 {
		t.Fatalf("setup: %d bytes", len(title))
	}
	if err := ValidateTitle(title); err != nil {
		t.Errorf("200 four-byte characters: %v", err)
	}
	if err := ValidateTitle(title + ch); err == nil {
		t.Error("201 four-byte characters accepted")
	}
}

func TestValidateOptionalAndRequiredBodies(t *testing.T) {
	if err := ValidateWorkaround(nil); err != nil {
		t.Errorf("omitted workaround: %v", err)
	}
	if err := ValidateAddendumBody(AddendumOccurrence, nil); err != nil {
		t.Errorf("omitted occurrence body: %v", err)
	}
	for _, k := range []AddendumKind{AddendumNote, AddendumWorkaround} {
		for _, body := range []*string{nil, ptr(""), ptr("  \t\n ")} {
			err := ValidateAddendumBody(k, body)
			if err == nil {
				t.Errorf("%s with body %v accepted", k, body)
				continue
			}
			if ve := asValidationError(t, err); ve.Field != "body" || ve.Rule != RuleRequired {
				t.Errorf("%s: field %q rule %q", k, ve.Field, ve.Rule)
			}
		}
		if err := ValidateAddendumBody(k, ptr("x")); err != nil {
			t.Errorf("%s with a body: %v", k, err)
		}
	}
	if err := ValidateAddendumBody("comment", ptr("x")); err == nil {
		t.Error("an unknown kind was accepted")
	}
}

// TestValidateRootCauseBody covers #73 AC1.3: a root_cause body is required
// and 1 to 300 characters, and every rejection names body and the limit.
func TestValidateRootCauseBody(t *testing.T) {
	for _, n := range []int{1, 300} {
		if err := ValidateAddendumBody(AddendumRootCause, ptr(strings.Repeat("r", n))); err != nil {
			t.Errorf("root cause of %d: %v", n, err)
		}
	}
	// 300 four-byte characters are 300 characters, not 1200.
	if err := ValidateAddendumBody(AddendumRootCause, ptr(strings.Repeat("\U0001F600", 300))); err != nil {
		t.Errorf("300 four-byte characters: %v", err)
	}
	for name, c := range map[string]struct {
		body *string
		rule Rule
	}{
		"missing":         {nil, RuleRequired},
		"empty":           {ptr(""), RuleRequired},
		"whitespace-only": {ptr(" \t\n "), RuleRequired},
		"301 characters":  {ptr(strings.Repeat("r", 301)), RuleLength},
	} {
		err := ValidateAddendumBody(AddendumRootCause, c.body)
		if err == nil {
			t.Errorf("%s root cause accepted", name)
			continue
		}
		ve := asValidationError(t, err)
		if ve.Field != "body" || ve.Rule != c.rule {
			t.Errorf("%s: field %q rule %q, want body %q", name, ve.Field, ve.Rule, c.rule)
		}
		if !strings.HasPrefix(err.Error(), "body:") || !strings.Contains(err.Error(), "1 to 300 characters") {
			t.Errorf("%s: message %q lacks body or the limit", name, err)
		}
	}
}

func TestValidateRejectsWhitespaceOnly(t *testing.T) {
	for name, validate := range map[string]func(string) error{
		"title": ValidateTitle, "description": ValidateDescription,
	} {
		empty := validate("")
		ws := validate(" \t\n ")
		if empty == nil || ws == nil {
			t.Fatalf("%s: empty %v, whitespace-only %v", name, empty, ws)
		}
		if empty.Error() != ws.Error() {
			t.Errorf("%s: empty gives %q, whitespace-only gives %q", name, empty, ws)
		}
	}
	// Accepted values are not trimmed: the validators never rewrite them, and
	// surrounding whitespace does not count against the rule.
	if err := ValidateTitle("  padded  "); err != nil {
		t.Errorf("padded title: %v", err)
	}
}

func TestValidateRejectsNUL(t *testing.T) {
	const s = "before\x00after"
	cases := map[string]error{
		"title":           ValidateTitle(s),
		"description":     ValidateDescription(s),
		"workaround":      ValidateWorkaround(ptr(s)),
		"body":            ValidateAddendumBody(AddendumOccurrence, ptr(s)),
		"resolution_note": ValidateResolutionNote(s),
	}
	for field, err := range cases {
		if err == nil {
			t.Errorf("%s with NUL accepted", field)
			continue
		}
		ve := asValidationError(t, err)
		if ve.Field != field || ve.Rule != RuleNUL {
			t.Errorf("%s: field %q rule %q", field, ve.Field, ve.Rule)
		}
		if !strings.HasPrefix(err.Error(), field+":") || !strings.Contains(err.Error(), "NUL") {
			t.Errorf("%s: message %q", field, err)
		}
	}
}
