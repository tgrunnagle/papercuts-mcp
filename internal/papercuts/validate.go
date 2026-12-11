package papercuts

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Field length limits, in characters (Unicode code points), matching the
// char_length CHECK constraints in docs/design/mvp.md § 5.
const (
	MaxTitleLen          = 200
	MaxDescriptionLen    = 8000
	MaxWorkaroundLen     = 8000
	MaxAddendumBodyLen   = 8000
	MaxResolutionNoteLen = 8000
	// MaxRootCauseLen bounds a root_cause addendum's body, which every
	// summary carries in full (docs/design/mvp.md § 4.2).
	MaxRootCauseLen = 300
)

// The validators below are pure. The service calls them after redaction
// (§ 4.4, "Order"), so lengths are measured on the redacted text. Accepted
// values are stored as given; nothing is trimmed.

// ValidateTitle checks a report title: required, 1 to 200 characters.
func ValidateTitle(s string) error {
	return checkText("title", s, true, 1, MaxTitleLen)
}

// ValidateDescription checks a report description: required, 1 to 8000
// characters.
func ValidateDescription(s string) error {
	return checkText("description", s, true, 1, MaxDescriptionLen)
}

// ValidateWorkaround checks a report's optional workaround: nil (omitted) is
// accepted; otherwise at most 8000 characters.
func ValidateWorkaround(s *string) error {
	if s == nil {
		return nil
	}
	return checkText("workaround", *s, false, 0, MaxWorkaroundLen)
}

// ValidateAddendumBody checks an addendum body for its kind: required for
// note, workaround, and root_cause, optional for occurrence and
// state_change; at most 300 characters for root_cause and 8000 for the
// others when given.
func ValidateAddendumBody(kind AddendumKind, body *string) error {
	if _, err := ParseAddendumKind(string(kind)); err != nil {
		return err
	}
	required := kind == AddendumNote || kind == AddendumWorkaround || kind == AddendumRootCause
	hi := MaxAddendumBodyLen
	if kind == AddendumRootCause {
		hi = MaxRootCauseLen
	}
	if body == nil {
		if required {
			return &ValidationError{
				Field:  "body",
				Rule:   RuleRequired,
				Limit:  lengthLimit(1, hi),
				Detail: "a " + string(kind) + " addendum needs a body",
			}
		}
		return nil
	}
	lo := 0
	if required {
		lo = 1
	}
	return checkText("body", *body, required, lo, hi)
}

// ValidateResolutionNote checks a resolution note's length: at most 8000
// characters. Whether a note is required depends on the state rules (§ 4.5),
// which the service enforces.
func ValidateResolutionNote(s string) error {
	return checkText("resolution_note", s, false, 0, MaxResolutionNoteLen)
}

// checkText applies the free-text rules in a fixed order: NUL, required
// (empty after trimming whitespace), then length in code points.
func checkText(field, s string, required bool, lo, hi int) error {
	limit := lengthLimit(lo, hi)
	if strings.IndexByte(s, 0) >= 0 {
		return &ValidationError{Field: field, Rule: RuleNUL}
	}
	if required && strings.TrimSpace(s) == "" {
		return &ValidationError{Field: field, Rule: RuleRequired, Limit: limit}
	}
	if n := utf8.RuneCountInString(s); n > hi || n < lo {
		return &ValidationError{
			Field:  field,
			Rule:   RuleLength,
			Limit:  limit,
			Detail: "got " + strconv.Itoa(n) + " characters",
		}
	}
	return nil
}

func lengthLimit(lo, hi int) string {
	if lo > 0 {
		return strconv.Itoa(lo) + " to " + strconv.Itoa(hi) + " characters"
	}
	return "at most " + strconv.Itoa(hi) + " characters"
}
