package papercuts_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// TestRedactionThenValidationOverLimit composes the service's first two
// steps (docs/design/mvp.md § 4.4, "Order"): redaction, then validation of
// the redacted text. A placeholder longer than the secret it replaces can
// push a field past its limit, which must give the usual actionable error.
// It lives in an external test package so neither production package
// imports the other.
func TestRedactionThenValidationOverLimit(t *testing.T) {
	title := strings.Repeat("x", 181) + " PGPASSWORD=ab"
	if n := utf8.RuneCountInString(title); n != 195 {
		t.Fatalf("setup: title is %d characters", n)
	}
	if err := papercuts.ValidateTitle(title); err != nil {
		t.Fatalf("unredacted title: %v", err)
	}
	redacted, kinds := redact.Text(title, redact.SingleLine)
	if n := utf8.RuneCountInString(redacted); n <= 200 {
		t.Fatalf("redacted title is %d characters, want more than 200 (kinds %v)", n, kinds)
	}
	err := papercuts.ValidateTitle(redacted)
	var ve *papercuts.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("ValidateTitle(redacted) = %v, want a *ValidationError", err)
	}
	if ve.Field != "title" || ve.Rule != papercuts.RuleLength || !strings.Contains(err.Error(), "1 to 200 characters") {
		t.Errorf("error = %q (field %q, rule %q)", err, ve.Field, ve.Rule)
	}
}
