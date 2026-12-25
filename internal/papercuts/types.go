package papercuts

import (
	"strconv"
	"time"
)

// Papercut is the original report (docs/design/mvp.md § 4.1). It is
// insert-only.
type Papercut struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Workaround is the workaround known when the papercut was reported, or
	// nil when none was given.
	Workaround *string        `json:"workaround,omitempty"`
	Context    map[string]any `json:"context"`
	CreatedAt  time.Time      `json:"created_at"`
}

// Addendum is an immutable entry attached to a papercut (§ 4.2).
type Addendum struct {
	ID         int64        `json:"id"`
	PapercutID int64        `json:"papercut_id"`
	Kind       AddendumKind `json:"kind"`
	// Body is required for note, workaround, and root_cause, optional for
	// occurrence, and nil for state_change.
	Body      *string        `json:"body,omitempty"`
	Context   map[string]any `json:"context"`
	CreatedAt time.Time      `json:"created_at"`
}

// Metadata is the editable part of a papercut (§ 4.5).
type Metadata struct {
	PapercutID int64    `json:"papercut_id"`
	Type       Type     `json:"type"`
	Severity   Severity `json:"severity"`
	Active     bool     `json:"active"`
	// Resolution, ResolutionNote, and ResolvedAt are nil while active.
	Resolution     *Resolution `json:"resolution,omitempty"`
	ResolutionNote *string     `json:"resolution_note,omitempty"`
	// DuplicateOf is set when, and only when, Resolution is duplicate.
	DuplicateOf *int64         `json:"duplicate_of,omitempty"`
	ResolvedAt  *time.Time     `json:"resolved_at,omitempty"`
	Context     map[string]any `json:"context"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// Projection holds the values derived from the record (§ 4.6) that the tools
// return. The search vectors are internal to the store and not part of it.
type Projection struct {
	// CurrentWorkaround is the body of the latest workaround addendum, or else
	// the report's workaround, or nil when there is neither.
	CurrentWorkaround *string `json:"current_workaround,omitempty"`
	// CurrentRootCause is the body of the latest root_cause addendum, or nil
	// when there is none.
	CurrentRootCause *string `json:"current_root_cause,omitempty"`
	// OccurrenceCount is 1 (the report) plus the occurrence addendums.
	OccurrenceCount int `json:"occurrence_count"`
	// LastSeenAt is the latest created_at among the report and its
	// occurrence addendums.
	LastSeenAt time.Time `json:"last_seen_at"`
}

// Type is what a papercut records (§ 4.5).
type Type string

// Types.
const (
	// TypeFriction is a problem in the workflow around the work, such as a
	// misleading doc, a setup trap, or a flaky test.
	TypeFriction Type = "friction"
	// TypeBug is software that does not do what it is meant to do, whoever
	// ships it.
	TypeBug Type = "bug"
)

// DefaultType is the type of a report that omits one.
const DefaultType = TypeFriction

// Types lists every type.
var Types = []Type{TypeFriction, TypeBug}

// ParseType parses a type. The empty string stands for an omitted type and
// resolves to DefaultType. Matching is exact and case-sensitive.
func ParseType(s string) (Type, error) {
	if s == "" {
		return DefaultType, nil
	}
	return parseEnum("type", s, Types)
}

// Severity is how much a papercut costs (§ 4.5). Severities are ordered:
// SeverityLow < SeverityMedium < SeverityHigh.
type Severity string

// Severities, from lowest to highest.
const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// DefaultSeverity is the severity of a report that omits one.
const DefaultSeverity = SeverityMedium

// Severities lists every severity in ascending order.
var Severities = []Severity{SeverityLow, SeverityMedium, SeverityHigh}

// ParseSeverity parses a severity. The empty string stands for an omitted
// severity and resolves to DefaultSeverity. Matching is exact and
// case-sensitive.
func ParseSeverity(s string) (Severity, error) {
	if s == "" {
		return DefaultSeverity, nil
	}
	for _, v := range Severities {
		if s == string(v) {
			return v, nil
		}
	}
	return "", enumError("severity", s, Severities)
}

// Rank returns the severity's position in the ordering (low 1, medium 2,
// high 3), or 0 for a value that is not a severity.
func (s Severity) Rank() int {
	for i, v := range Severities {
		if s == v {
			return i + 1
		}
	}
	return 0
}

// Compare returns -1, 0, or +1 as s is lower than, equal to, or higher than o.
func (s Severity) Compare(o Severity) int {
	a, b := s.Rank(), o.Rank()
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Resolution is why an inactive papercut was closed (§ 2 D6, § 4.5).
type Resolution string

// Resolutions.
const (
	ResolutionFixed     Resolution = "fixed"
	ResolutionObsolete  Resolution = "obsolete"
	ResolutionDuplicate Resolution = "duplicate"
	ResolutionWontFix   Resolution = "wont_fix"
	ResolutionInvalid   Resolution = "invalid"
)

// Resolutions lists every resolution.
var Resolutions = []Resolution{
	ResolutionFixed, ResolutionObsolete, ResolutionDuplicate, ResolutionWontFix, ResolutionInvalid,
}

// ParseResolution parses a resolution. Matching is exact and case-sensitive;
// the empty string is rejected.
func ParseResolution(s string) (Resolution, error) {
	for _, v := range Resolutions {
		if s == string(v) {
			return v, nil
		}
	}
	return "", enumError("resolution", s, Resolutions)
}

// AddendumKind is the kind of an addendum (§ 4.2).
type AddendumKind string

// Addendum kinds.
const (
	AddendumNote        AddendumKind = "note"
	AddendumWorkaround  AddendumKind = "workaround"
	AddendumOccurrence  AddendumKind = "occurrence"
	AddendumStateChange AddendumKind = "state_change"
	AddendumRootCause   AddendumKind = "root_cause"
)

// AddendumKinds lists every addendum kind.
var AddendumKinds = []AddendumKind{
	AddendumNote, AddendumWorkaround, AddendumOccurrence, AddendumStateChange, AddendumRootCause,
}

// AgentWritableKinds lists the kinds an agent may pass to
// papercuts_add_addendum. Occurrences have their own tool, and state_change
// addendums are written only by the server.
var AgentWritableKinds = []AddendumKind{AddendumNote, AddendumWorkaround, AddendumRootCause}

// ParseAddendumKind parses an addendum kind. Matching is exact and
// case-sensitive; the empty string is rejected.
func ParseAddendumKind(s string) (AddendumKind, error) {
	for _, v := range AddendumKinds {
		if s == string(v) {
			return v, nil
		}
	}
	return "", enumError("kind", s, AddendumKinds)
}

// AgentWritable reports whether an agent may write this kind directly through
// papercuts_add_addendum.
func (k AddendumKind) AgentWritable() bool {
	for _, v := range AgentWritableKinds {
		if k == v {
			return true
		}
	}
	return false
}

// maxEchoLen bounds how much of a rejected enum value an error repeats.
const maxEchoLen = 40

func enumError[T ~string](field, got string, allowed []T) *ValidationError {
	names := make([]string, len(allowed))
	for i, v := range allowed {
		names[i] = string(v)
	}
	detail := "got an empty value"
	if got != "" {
		if r := []rune(got); len(r) > maxEchoLen {
			got = string(r[:maxEchoLen]) + "…"
		}
		detail = "got " + strconv.Quote(got)
	}
	return &ValidationError{Field: field, Rule: RuleEnum, Allowed: names, Detail: detail}
}
