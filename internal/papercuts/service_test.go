package papercuts_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// noStore fails the test on any write; its other methods panic through the
// nil embedded interface.
type noStore struct {
	papercuts.Store
	t *testing.T
}

func (s noStore) WriteTx(context.Context, func(pgx.Tx) error) error {
	s.t.Helper()
	s.t.Fatal("the store was called")
	return nil
}

// TestAddAddendumRejectsServerKinds covers AC1.6: the kind check runs before
// any store call.
func TestAddAddendumRejectsServerKinds(t *testing.T) {
	svc := papercuts.NewService(noStore{t: t}, redact.New(true), nil, papercuts.ServiceOptions{})
	for _, kind := range []papercuts.AddendumKind{papercuts.AddendumOccurrence, papercuts.AddendumStateChange, "bogus"} {
		_, err := svc.AddAddendum(context.Background(), papercuts.AddendumInput{ID: 1, Kind: kind, Body: "b"})
		var ve *papercuts.ValidationError
		if !errors.As(err, &ve) || ve.Field != "kind" || ve.Rule != papercuts.RuleEnum {
			t.Errorf("kind %q: error = %v (%T), want a kind *ValidationError", kind, err, err)
			continue
		}
		if !strings.Contains(err.Error(), "allowed values: note, workaround, root_cause;") {
			t.Errorf("kind %q: message %q does not list exactly the allowed kinds", kind, err)
		}
	}
}

// TestAddAddendumRootCauseBodyRules covers #73 AC1.3: a root_cause body that
// is empty, whitespace-only, or over 300 characters is refused with an error
// naming body and the limit, before any store call, so nothing is written.
func TestAddAddendumRootCauseBodyRules(t *testing.T) {
	svc := papercuts.NewService(noStore{t: t}, redact.New(true), nil, papercuts.ServiceOptions{})
	for _, body := range []string{"", " \t\n ", strings.Repeat("r", 301)} {
		_, err := svc.AddAddendum(context.Background(), papercuts.AddendumInput{ID: 1, Kind: papercuts.AddendumRootCause, Body: body})
		var ve *papercuts.ValidationError
		if !errors.As(err, &ve) || ve.Field != "body" {
			t.Errorf("body of %d characters: error = %v (%T), want a body *ValidationError", len(body), err, err)
			continue
		}
		if !strings.Contains(err.Error(), "1 to 300 characters") {
			t.Errorf("body of %d characters: message %q does not name the limit", len(body), err)
		}
	}
}

// TestMalformedUpdateTakesNoLock: an update that fails the request checks
// returns before the transaction.
func TestMalformedUpdateTakesNoLock(t *testing.T) {
	svc := papercuts.NewService(noStore{t: t}, redact.New(true), nil, papercuts.ServiceOptions{})
	for _, r := range []papercuts.UpdateRequest{
		{ID: 1},
		{ID: 1, Active: papercuts.Null[bool]()},
		{ID: 1, ContextPatch: papercuts.Some[any]([]any{})},
		{ID: 1, Severity: papercuts.Some(papercuts.Severity("urgent"))},
		{ID: 1, Type: papercuts.Some(papercuts.Type("chore"))},
	} {
		var ve *papercuts.ValidationError
		if _, err := svc.Update(context.Background(), r); !errors.As(err, &ve) {
			t.Errorf("%+v: error = %v, want a *ValidationError", r, err)
		}
	}
}
