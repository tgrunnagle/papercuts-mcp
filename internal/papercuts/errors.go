package papercuts

import (
	"strconv"
	"strings"
	"unicode"
)

// Rule names the validation rule a ValidationError reports.
type Rule string

// Validation rules.
const (
	// RuleRequired: the field is missing, empty, or whitespace-only.
	RuleRequired Rule = "required"
	// RuleLength: the field is longer (or shorter) than its limit allows.
	RuleLength Rule = "length"
	// RuleNUL: the value contains U+0000, which Postgres text and jsonb cannot store.
	RuleNUL Rule = "nul"
	// RuleEnum: the value is not one of the allowed values.
	RuleEnum Rule = "enum"
	// RuleObject: a context is not a JSON object.
	RuleObject Rule = "object"
	// RuleKeyPattern: a context key does not match ContextKeyPattern.
	RuleKeyPattern Rule = "key_pattern"
	// RuleValueType: a context value is not a string, number, boolean, array of
	// those, or object.
	RuleValueType Rule = "value_type"
	// RuleDepth: a context nests objects deeper than MaxContextDepth.
	RuleDepth Rule = "depth"
	// RuleSize: a context serializes to more than MaxContextBytes.
	RuleSize Rule = "size"
	// RuleNull: an update field is an explicit null. Null is only meaningful
	// inside context_patch, where it deletes a key.
	RuleNull Rule = "null"
	// RuleNoField: an update sets no field.
	RuleNoField Rule = "no_field"
	// RuleRange: a number is outside its range, given in Limit.
	RuleRange Rule = "range"
	// RuleFormat: a value is not in the form given in Limit, such as an
	// RFC 3339 timestamp.
	RuleFormat Rule = "format"
	// RuleConflict: parameters that cannot be combined. Detail is the whole
	// message and names every parameter involved.
	RuleConflict Rule = "conflict"
	// RuleCursor: a search cursor does not decode.
	RuleCursor Rule = "cursor"
)

// ValidationError reports one invalid input. Its message is written for an
// agent to act on: it names the field, the rule, and the limit or the allowed
// values. It never quotes a free-text value back.
type ValidationError struct {
	// Field is the input field, such as "title", "severity", or "context".
	Field string
	// Path is the dotted path inside a context to the offending key or value
	// (array elements as "[i]"). It is empty for other fields and for a
	// context-wide rule such as the size limit.
	Path string
	// Rule is the rule that failed.
	Rule Rule
	// Limit describes the limit that applies, such as "1 to 200 characters".
	Limit string
	// Allowed lists the allowed values for RuleEnum.
	Allowed []string
	// Detail says what was found, such as "got 201 characters".
	Detail string
}

func (e *ValidationError) Error() string {
	if e.Rule == RuleConflict {
		return e.Detail
	}
	var b strings.Builder
	b.WriteString(e.Field)
	if e.Path != "" {
		b.WriteString(" at ")
		b.WriteString(printablePath(e.Path))
	}
	b.WriteString(": ")
	switch e.Rule {
	case RuleRequired:
		b.WriteString("is required and must not be empty or whitespace-only")
	case RuleLength:
		b.WriteString("is too long")
	case RuleNUL:
		b.WriteString("must not contain the NUL character (U+0000)")
	case RuleEnum:
		b.WriteString("is not an allowed value")
	case RuleObject:
		b.WriteString("must be a JSON object")
	case RuleKeyPattern:
		b.WriteString("key must match " + ContextKeyPattern + " (letters, digits, _ and -; no dots, spaces, or non-ASCII letters)")
	case RuleValueType:
		b.WriteString("values must be strings, numbers, booleans, arrays of those, or objects")
	case RuleDepth:
		b.WriteString("nests objects too deeply")
	case RuleSize:
		b.WriteString("is too large")
	case RuleNull:
		b.WriteString("must not be null; omit the field to leave it unchanged (null is only meaningful inside context_patch, where it deletes a key)")
	case RuleNoField:
		b.WriteString("sets no field; pass at least one of severity, active, resolution, resolution_note, duplicate_of, or context_patch")
	case RuleRange:
		b.WriteString("is out of range")
	case RuleFormat:
		b.WriteString("must be " + e.Limit)
	case RuleCursor:
		b.WriteString("is not a valid cursor; pass the next_cursor of the previous page unchanged, or repeat the search without cursor")
	default:
		b.WriteString("is invalid")
	}
	if e.Limit != "" && e.Rule != RuleFormat {
		b.WriteString("; limit: ")
		b.WriteString(e.Limit)
	}
	if len(e.Allowed) > 0 {
		b.WriteString("; allowed values: ")
		b.WriteString(strings.Join(e.Allowed, ", "))
	}
	if e.Detail != "" {
		b.WriteString("; ")
		b.WriteString(e.Detail)
	}
	return b.String()
}

// StateError reports a call that is well formed but breaks a state rule
// (docs/design/mvp.md § 4.2, § 4.5), such as a workaround on an inactive
// papercut. Its message says what to do instead. The call wrote nothing.
type StateError struct {
	// ID is the papercut the call named.
	ID int64
	// Message is the actionable message the agent sees.
	Message string
}

func (e *StateError) Error() string { return e.Message }

// NotFoundError reports an id, or a list of ids, that names no papercut. The
// call wrote nothing.
type NotFoundError struct {
	// Field is the input that held the id: "id", "duplicate_of", or "ids".
	Field string
	// ID is the missing papercut's id, when one id is reported.
	ID int64
	// IDs are the missing papercuts' ids, when several are reported; it
	// takes precedence over ID when set.
	IDs []int64
}

func (e *NotFoundError) Error() string {
	var msg string
	switch len(e.IDs) {
	case 0:
		msg = "papercut " + strconv.FormatInt(e.ID, 10) + " not found"
	case 1:
		msg = "papercut " + strconv.FormatInt(e.IDs[0], 10) + " not found"
	default:
		ids := make([]string, len(e.IDs))
		for i, id := range e.IDs {
			ids[i] = strconv.FormatInt(id, 10)
		}
		msg = "papercuts " + strings.Join(ids, ", ") + " not found"
	}
	if e.Field != "" && e.Field != "id" {
		msg = e.Field + ": " + msg
	}
	if len(e.IDs) > 1 {
		return msg + "; check the ids (papercuts_search finds papercuts)"
	}
	return msg + "; check the id (papercuts_search finds papercuts)"
}

// printablePath quotes a path that holds a non-printable character, such as
// NUL, so the message stays readable.
func printablePath(p string) string {
	if strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(p)
	}
	return p
}
