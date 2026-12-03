// Package redact replaces likely secrets with [REDACTED:<kind>] in free text,
// context values, and search queries (docs/design/mvp.md § 4.4). It is a
// safety net, not a guarantee.
//
// It depends on nothing else in this module, emits no log lines, and never
// returns matched text in an error.
package redact
