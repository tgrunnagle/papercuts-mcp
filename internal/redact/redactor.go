package redact

// Redactor is the service's entry point to redaction, built from the
// PAPERCUTS_REDACT setting. The service calls it first in every tool call,
// before validation, the duplicate check, embedding, logging, and the write
// (docs/design/mvp.md § 4.4, "Order").
//
// The zero Redactor redacts, so a Redactor that wiring forgot to build with
// New fails closed.
type Redactor struct {
	disabled bool
}

// New returns a Redactor; enabled is the PAPERCUTS_REDACT setting.
func New(enabled bool) Redactor { return Redactor{disabled: !enabled} }

// Text redacts one free-text field. When disabled it returns s unchanged and
// no kinds.
func (r Redactor) Text(s string, mode Mode) (string, []Kind) {
	if r.disabled {
		return s, []Kind{}
	}
	return Text(s, mode)
}

// Context redacts one context object. When disabled it returns obj itself and
// no kinds.
func (r Redactor) Context(obj map[string]any) (map[string]any, []Kind) {
	if r.disabled {
		return obj, []Kind{}
	}
	return Context(obj)
}

// KindSet accumulates the kinds replaced across the fields of one tool call,
// so the response carries one list. The zero value is ready to use.
type KindSet struct {
	set kindSet
}

// Add records kinds.
func (s *KindSet) Add(kinds ...Kind) {
	for _, k := range kinds {
		s.set.add(k)
	}
}

// List returns the recorded kinds, deduplicated and sorted, so a response's
// redacted field is stable. It is empty, not nil, when nothing was replaced.
func (s *KindSet) List() []Kind { return s.set.list() }
