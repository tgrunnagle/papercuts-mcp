//go:build integration

package papercuts_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

func TestNoteOnInactivePapercut(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "go test hangs without docker")
	e.resolve(t, id, papercuts.ResolutionFixed, "added a docker check")

	res, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: "post-mortem: the check runs first"})
	if err != nil {
		t.Fatalf("note on an inactive papercut: %v", err)
	}
	if res.Addendum.Kind != papercuts.AddendumNote || res.Addendum.PapercutID != id {
		t.Errorf("addendum = %+v", res.Addendum)
	}
	if n := len(e.addendums(t, id, papercuts.AddendumNote)); n != 1 {
		t.Errorf("%d notes stored, want 1", n)
	}
}

func TestWorkaroundOnInactiveRejected(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "lint fails on CRLF")
	e.resolve(t, id, papercuts.ResolutionWontFix, "windows only")
	before := len(e.addendums(t, id))

	_, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: "run gofmt"})
	requireState(t, err)
	if !strings.Contains(err.Error(), "reactivate it with papercuts_update") {
		t.Errorf("message %q does not say to reactivate with papercuts_update", err)
	}
	if after := len(e.addendums(t, id)); after != before {
		t.Errorf("addendums %d -> %d, want nothing written", before, after)
	}
}

func TestOccurrenceOnInactiveRejected(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "flaky port")
	e.resolve(t, id, papercuts.ResolutionFixed, "random port")
	before := len(e.addendums(t, id))

	_, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id})
	requireState(t, err)
	want := "papercut " + strconv.FormatInt(id, 10) + " is resolved (fixed); pass reopen: true to record a regression"
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err, want)
	}
	if after := len(e.addendums(t, id)); after != before {
		t.Errorf("addendums %d -> %d, want nothing written", before, after)
	}
	if rec := e.get(t, id); rec.Projection.OccurrenceCount != 1 || rec.Metadata.Active {
		t.Errorf("record changed: count %d active %v", rec.Projection.OccurrenceCount, rec.Metadata.Active)
	}
}

func TestReopenRecordsRegression(t *testing.T) {
	e := newEnv(t)
	dup := e.report(t, "root")
	id := e.report(t, "regressed")
	e.update(t, duplicateReq(id, dup))
	before := e.get(t, id)

	res, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Body: new("seen again"), Reopen: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	after := e.get(t, id)
	md := after.Metadata
	if !md.Active || md.Resolution != nil || md.ResolutionNote != nil || md.DuplicateOf != nil || md.ResolvedAt != nil {
		t.Errorf("metadata after reopen = %+v, want active with the resolution cleared", md)
	}
	if after.Projection.OccurrenceCount != before.Projection.OccurrenceCount+1 {
		t.Errorf("occurrence_count %d -> %d", before.Projection.OccurrenceCount, after.Projection.OccurrenceCount)
	}
	if got := len(after.Addendums) - len(before.Addendums); got != 2 {
		t.Fatalf("%d new addendums, want 2", got)
	}
	sc, occ := after.Addendums[1], after.Addendums[0] // newest first
	checkStateChange(t, sc, before.Metadata, md)
	if occ.Kind != papercuts.AddendumOccurrence || occ.ID <= sc.ID {
		t.Errorf("newest addendum %d is %s, want an occurrence with a higher id than state_change %d", occ.ID, occ.Kind, sc.ID)
	}
	if res.StateChange == nil || res.StateChange.ID != sc.ID || res.Occurrence.ID != occ.ID || !res.Metadata.Active {
		t.Errorf("result = %+v", res)
	}
}

func TestReopenOnActiveIsPlainOccurrence(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "active")
	res, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: true})
	if err != nil {
		t.Fatalf("reopen on active: %v", err)
	}
	if res.StateChange != nil {
		t.Errorf("state change %+v, want none", res.StateChange)
	}
	if n := len(e.addendums(t, id, papercuts.AddendumStateChange)); n != 0 {
		t.Errorf("%d state_change addendums, want 0", n)
	}
	if n := len(e.addendums(t, id, papercuts.AddendumOccurrence)); n != 1 {
		t.Errorf("%d occurrences, want 1", n)
	}
	if c := e.get(t, id).Projection.OccurrenceCount; c != 2 {
		t.Errorf("occurrence_count = %d, want 2", c)
	}
}

func TestAddendumRedactedBeforeValidation(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "secret in a note")

	res, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: "the token " + ghToken + " leaked"})
	if err != nil {
		t.Fatal(err)
	}
	notes := e.addendums(t, id, papercuts.AddendumNote)
	if len(notes) != 1 || strings.Contains(*notes[0].Body, ghToken) || !strings.Contains(*notes[0].Body, "[REDACTED:github_token]") {
		t.Errorf("stored notes = %v", notes)
	}
	if !reflect.DeepEqual(res.Redacted, []redact.Kind{redact.KindGitHubToken}) {
		t.Errorf("redacted = %v", res.Redacted)
	}

	body := strings.Repeat("x", 7985) + " PGPASSWORD=ab"
	if n := len([]rune(body)); n > papercuts.MaxAddendumBodyLen {
		t.Fatalf("setup: body is %d characters", n)
	}
	_, err = e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: body})
	ve := asValidation(t, err)
	if ve.Field != "body" || ve.Rule != papercuts.RuleLength {
		t.Errorf("error = %v, want a body length error", err)
	}
	if n := len(e.addendums(t, id)); n != 1 {
		t.Errorf("%d addendums, want 1", n)
	}
}

func TestUnknownIDNotFound(t *testing.T) {
	e := newEnv(t)
	e.report(t, "exists")
	const missing = 424242
	calls := map[string]func() error{
		"AddAddendum": func() error {
			_, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: missing, Kind: papercuts.AddendumNote, Body: "b"})
			return err
		},
		"RecordOccurrence": func() error {
			_, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: missing})
			return err
		},
		"Update": func() error {
			_, err := e.svc.Update(ctx, papercuts.UpdateRequest{ID: missing, Severity: papercuts.Some(papercuts.SeverityHigh)})
			return err
		},
		"DuplicateRoot": func() error {
			_, err := e.svc.DuplicateRoot(ctx, missing)
			return err
		},
	}
	for name, call := range calls {
		err := call()
		nf := asNotFound(t, err)
		if nf.ID != missing || !strings.Contains(err.Error(), "papercut 424242 not found") {
			t.Errorf("%s: error = %q", name, err)
		}
	}
	if n := count(t, e.pool, "SELECT count(*) FROM addendums"); n != 0 {
		t.Errorf("%d addendums written", n)
	}
}

func TestCreateDefaultsAndValidates(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "default severity")
	if sev := e.get(t, id).Metadata.Severity; sev != papercuts.SeverityMedium {
		t.Errorf("severity = %q, want medium", sev)
	}
	if typ := e.get(t, id).Metadata.Type; typ != papercuts.TypeFriction {
		t.Errorf("type = %q, want friction", typ)
	}
	tables := []string{"papercuts", "papercut_metadata", "papercut_search"}
	for _, table := range tables {
		if n := count(t, e.pool, "SELECT count(*) FROM "+table+" WHERE "+map[bool]string{true: "id", false: "papercut_id"}[table == "papercuts"]+" = $1", id); n != 1 {
			t.Errorf("%s has %d rows for the papercut, want 1", table, n)
		}
	}
	if n := count(t, e.pool, "SELECT count(*) FROM papercut_metadata WHERE severity = 'medium'"); n != 1 {
		t.Error("stored severity is not medium")
	}

	deep := map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": map[string]any{"e": map[string]any{"f": "x"}}}}}}
	for _, tc := range []struct {
		ctx  map[string]any
		rule papercuts.Rule
	}{
		{map[string]any{"github.pr_url": "x"}, papercuts.RuleKeyPattern},
		{deep, papercuts.RuleDepth},
		{map[string]any{"big": strings.Repeat("x", papercuts.MaxContextBytes)}, papercuts.RuleSize},
	} {
		_, err := e.svc.Create(ctx, papercuts.Report{Title: "t", Description: "d", Context: tc.ctx}, nil)
		ve := asValidation(t, err)
		if ve.Field != "context" || ve.Rule != tc.rule || !strings.Contains(err.Error(), "context") {
			t.Errorf("rule %s: error = %v (rule %s)", tc.rule, err, ve.Rule)
		}
	}
	for _, table := range tables {
		if n := count(t, e.pool, "SELECT count(*) FROM "+table); n != 1 {
			t.Errorf("%s has %d rows, want 1", table, n)
		}
	}
}

// TestInputValidationWritesNothing: each write method rejects a bad input
// with a *ValidationError naming the field and rule, before writing.
func TestInputValidationWritesNothing(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "subject")
	dotted := map[string]any{"a.b": "x"}
	long := strings.Repeat("x", papercuts.MaxAddendumBodyLen+1)
	for _, tc := range []struct {
		name  string
		call  func() error
		field string
		rule  papercuts.Rule
	}{
		{"create: unknown severity", func() error {
			_, err := e.svc.Create(ctx, papercuts.Report{Title: "t", Description: "d", Severity: "urgent"}, nil)
			return err
		}, "severity", papercuts.RuleEnum},
		{"create: unknown type", func() error {
			_, err := e.svc.Create(ctx, papercuts.Report{Title: "t", Description: "d", Type: "chore"}, nil)
			return err
		}, "type", papercuts.RuleEnum},
		{"create: blank title", func() error {
			_, err := e.svc.Create(ctx, papercuts.Report{Title: "  ", Description: "d"}, nil)
			return err
		}, "title", papercuts.RuleRequired},
		{"create: empty description", func() error {
			_, err := e.svc.Create(ctx, papercuts.Report{Title: "t", Description: ""}, nil)
			return err
		}, "description", papercuts.RuleRequired},
		{"occurrence: body too long", func() error {
			_, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Body: &long})
			return err
		}, "body", papercuts.RuleLength},
		{"occurrence: bad context", func() error {
			_, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Context: dotted})
			return err
		}, "context", papercuts.RuleKeyPattern},
		{"addendum: bad context", func() error {
			_, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: "b", Context: dotted})
			return err
		}, "context", papercuts.RuleKeyPattern},
	} {
		ve := asValidation(t, tc.call())
		if ve.Field != tc.field || ve.Rule != tc.rule {
			t.Errorf("%s: field %q rule %q, want %q %q", tc.name, ve.Field, ve.Rule, tc.field, tc.rule)
		}
	}
	if n := count(t, e.pool, "SELECT count(*) FROM papercuts"); n != 1 {
		t.Errorf("%d papercuts, want 1", n)
	}
	if n := count(t, e.pool, "SELECT count(*) FROM addendums"); n != 0 {
		t.Errorf("%d addendums, want 0", n)
	}
}

func TestCreatePreInsertStep(t *testing.T) {
	e := newEnv(t)
	report := papercuts.Report{Title: "a " + ghToken, Description: "d", Severity: papercuts.SeverityHigh}

	var seen papercuts.NewPapercut
	stop := func(_ context.Context, _ pgx.Tx, np papercuts.NewPapercut) (bool, any, error) {
		seen = np
		return true, "possible duplicates", nil
	}
	res, err := e.svc.Create(ctx, report, stop)
	if err != nil {
		t.Fatalf("stopped create: %v", err)
	}
	if !res.Stopped || res.StopResult != "possible duplicates" || res.Record.Papercut.ID != 0 {
		t.Errorf("result = %+v", res)
	}
	if strings.Contains(seen.Title, ghToken) || seen.Severity != papercuts.SeverityHigh {
		t.Errorf("step saw %+v, want the redacted, validated report", seen)
	}
	if !reflect.DeepEqual(res.Redacted, []redact.Kind{redact.KindGitHubToken}) {
		t.Errorf("redacted = %v", res.Redacted)
	}
	if n := count(t, e.pool, "SELECT count(*) FROM papercuts"); n != 0 {
		t.Errorf("%d papercuts written by a stopped create", n)
	}

	// The step passes with a typed nil result, which must not stop the
	// create: only stop decides.
	var stepTx string
	pass := func(ctx context.Context, tx pgx.Tx, _ papercuts.NewPapercut) (bool, any, error) {
		var none *papercuts.Record
		return false, none, tx.QueryRow(ctx, "SELECT pg_current_xact_id()::xid::text").Scan(&stepTx)
	}
	res, err = e.svc.Create(ctx, report, pass)
	if err != nil || res.Stopped || res.StopResult != nil {
		t.Fatalf("passing step: %v %+v", err, res)
	}
	id := res.Record.Papercut.ID
	for _, q := range []string{
		"SELECT xmin::text FROM papercuts WHERE id = $1",
		"SELECT xmin::text FROM papercut_metadata WHERE papercut_id = $1",
		"SELECT xmin::text FROM papercut_search WHERE papercut_id = $1",
	} {
		var xmin string
		if err := e.pool.QueryRow(ctx, q, id).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		if xmin != stepTx {
			t.Errorf("%s: row written by transaction %s, the step ran in %s", q, xmin, stepTx)
		}
	}

	boom := errors.New("step failed")
	_, err = e.svc.Create(ctx, report, func(context.Context, pgx.Tx, papercuts.NewPapercut) (bool, any, error) { return false, nil, boom })
	if !errors.Is(err, boom) {
		t.Errorf("failing step: %v", err)
	}
	if n := count(t, e.pool, "SELECT count(*) FROM papercuts"); n != 1 {
		t.Errorf("%d papercuts, want 1", n)
	}
}

func TestWritesReturnRedactedKinds(t *testing.T) {
	e := newEnv(t)
	want := []redact.Kind{redact.KindGitHubToken}
	check := func(name string, got []redact.Kind, secret bool) {
		t.Helper()
		if secret && !reflect.DeepEqual(got, want) {
			t.Errorf("%s with a token: redacted = %v, want %v", name, got, want)
		}
		if !secret && got != nil {
			t.Errorf("%s without a token: redacted = %#v, want nil", name, got)
		}
	}
	for _, secret := range []bool{false, true} {
		text := "plain text"
		if secret {
			text = "uses " + ghToken
		}
		cr, err := e.svc.Create(ctx, papercuts.Report{Title: text, Description: "d"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		check("Create", cr.Redacted, secret)
		id := cr.Record.Papercut.ID

		ar, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: text})
		if err != nil {
			t.Fatal(err)
		}
		check("AddAddendum", ar.Redacted, secret)

		or, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Body: &text})
		if err != nil {
			t.Fatal(err)
		}
		check("RecordOccurrence", or.Redacted, secret)

		ur, err := e.svc.Update(ctx, resolveReq(id, papercuts.ResolutionFixed, text))
		if err != nil {
			t.Fatal(err)
		}
		check("Update", ur.Redacted, secret)

		// The reopen copies the redacted note into the state_change; a
		// placeholder is not redacted again, so nothing is reported.
		or, err = e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: true})
		if err != nil {
			t.Fatal(err)
		}
		check("RecordOccurrence reopen", or.Redacted, false)
	}
}

func TestContextRedactedOnEveryWrite(t *testing.T) {
	e := newEnv(t)
	secretCtx := func() map[string]any {
		return map[string]any{"api_key": "abc", "evidence": map[string]any{"cmd": "curl -u admin:hunter2"}}
	}
	checkCtx := func(where string, c map[string]any) {
		t.Helper()
		if c["api_key"] != "[REDACTED:secret]" {
			t.Errorf("%s: api_key = %v", where, c["api_key"])
		}
		ev, _ := c["evidence"].(map[string]any)
		cmd, _ := ev["cmd"].(string)
		if cmd != "curl -u admin:[REDACTED:password]" {
			t.Errorf("%s: evidence.cmd = %q", where, cmd)
		}
	}

	cr, err := e.svc.Create(ctx, papercuts.Report{Title: "t", Description: "d", Context: secretCtx()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := cr.Record.Papercut.ID
	if _, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: "n", Context: secretCtx()}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Context: secretCtx()}); err != nil {
		t.Fatal(err)
	}
	ur, err := e.svc.Update(ctx, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](secretCtx())})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ur.Redacted, []redact.Kind{redact.KindPassword, redact.KindSecret}) {
		t.Errorf("update redacted = %v", ur.Redacted)
	}

	rec := e.get(t, id)
	checkCtx("report", rec.Papercut.Context)
	checkCtx("metadata (context_patch)", rec.Metadata.Context)
	for _, a := range rec.Addendums {
		checkCtx(string(a.Kind)+" addendum", a.Context)
	}
	if len(rec.Addendums) != 2 {
		t.Errorf("%d addendums, want 2", len(rec.Addendums))
	}
	var raw string
	if err := e.pool.QueryRow(ctx, `SELECT p.context::text || m.context::text || (SELECT string_agg(context::text, '') FROM addendums)
		FROM papercuts p JOIN papercut_metadata m ON m.papercut_id = p.id`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "hunter2") || strings.Contains(raw, `"abc"`) {
		t.Errorf("a secret reached the database: %s", raw)
	}
}

// TestMaintenancePassesThrough: the store's maintenance error is returned
// unchanged by every write.
func TestMaintenancePassesThrough(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "before maintenance")
	conn, err := pgx.Connect(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}
	_, errCreate := e.svc.Create(ctx, papercuts.Report{Title: "t", Description: "d"}, nil)
	_, errAdd := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: "b"})
	_, errOcc := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id})
	_, errUpd := e.svc.Update(ctx, papercuts.UpdateRequest{ID: id, Severity: papercuts.Some(papercuts.SeverityHigh)})
	for i, err := range []error{errCreate, errAdd, errOcc, errUpd} {
		if err != store.ErrMaintenance { // returned unchanged, so ==, not errors.Is
			t.Errorf("write %d: %v, want store.ErrMaintenance itself", i, err)
		}
	}
}

// TestWritesLockMetadataFirst: every write on an existing papercut calls
// LockMetadata before any other store call in its transaction.
func TestWritesLockMetadataFirst(t *testing.T) {
	e := newEnv(t)
	target := e.report(t, "target")
	id := e.report(t, "subject")
	var calls []string
	svc := papercuts.NewService(recordingStore{Store: e.st, calls: &calls}, redact.New(true), nil, papercuts.ServiceOptions{})
	steps := []struct {
		name string
		call func() error
	}{
		{"note", func() error {
			_, err := svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumNote, Body: "b"})
			return err
		}},
		{"workaround", func() error {
			_, err := svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: "b"})
			return err
		}},
		{"occurrence", func() error {
			_, err := svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id})
			return err
		}},
		{"severity", func() error {
			_, err := svc.Update(ctx, papercuts.UpdateRequest{ID: id, Severity: papercuts.Some(papercuts.SeverityLow)})
			return err
		}},
		{"duplicate", func() error {
			_, err := svc.Update(ctx, duplicateReq(id, target))
			return err
		}},
		{"reopen", func() error {
			_, err := svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: true})
			return err
		}},
	}
	for _, s := range steps {
		if err := s.call(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if len(calls) < 2 || calls[0] != "LockMetadata" || contains(calls[1:], "LockMetadata") {
			t.Errorf("%s: store calls %v, want LockMetadata first and once", s.name, calls)
		}
	}
	if want := []string{"LockMetadata", "UpdateMetadata", "AppendAddendum:state_change", "AppendAddendum:occurrence"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("reopen calls = %v, want %v", calls, want)
	}
}

// TestRootCauseLatestWins covers #73 AC1.2: with two root_cause addendums,
// the summary and get show the body of the higher id, get lists both, and
// AddendumCounts[root_cause] is 2.
func TestRootCauseLatestWins(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "test_multiple_episodes_with_reset fails")
	first, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumRootCause, Body: "a race in the reset handler"})
	if err != nil {
		t.Fatal(err)
	}
	if got := first.Summary.RootCause; got == nil || *got != "a race in the reset handler" {
		t.Errorf("summary root cause after the first = %v, want the first body", got)
	}
	second, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumRootCause, Body: "the state endpoint returns NaN"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Addendum.ID <= first.Addendum.ID {
		t.Fatalf("second root cause id %d not above the first's %d", second.Addendum.ID, first.Addendum.ID)
	}
	if got := second.Summary.RootCause; got == nil || *got != "the state endpoint returns NaN" {
		t.Errorf("summary root cause = %v, want the higher id's body", got)
	}
	rec := e.get(t, id)
	if got := rec.Projection.CurrentRootCause; got == nil || *got != "the state endpoint returns NaN" {
		t.Errorf("get current root cause = %v, want the higher id's body", got)
	}
	if n := rec.AddendumCounts[papercuts.AddendumRootCause]; n != 2 {
		t.Errorf("addendum counts root_cause = %d, want 2", n)
	}
	var ids []int64
	for _, a := range rec.Addendums {
		if a.Kind == papercuts.AddendumRootCause {
			ids = append(ids, a.ID)
		}
	}
	if !reflect.DeepEqual(ids, []int64{second.Addendum.ID, first.Addendum.ID}) {
		t.Errorf("get's root_cause addendums %v, want both, newest first", ids)
	}
	// A later note or workaround keeps the current root cause.
	res, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: "skip the reset"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Summary.RootCause; got == nil || *got != "the state endpoint returns NaN" {
		t.Errorf("summary root cause after a workaround = %v, want it kept", got)
	}
}

// TestRootCauseOnInactivePapercut covers #73 AC1.4: a root cause is accepted
// on an inactive papercut and leaves it inactive, while a workaround on it
// is still refused.
func TestRootCauseOnInactivePapercut(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "go test hangs without docker")
	e.resolve(t, id, papercuts.ResolutionFixed, "added a docker check")

	res, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumRootCause, Body: "the testcontainers reaper waits forever"})
	if err != nil {
		t.Fatalf("root cause on an inactive papercut: %v", err)
	}
	if res.Addendum.Kind != papercuts.AddendumRootCause || res.Summary.Active {
		t.Errorf("addendum %+v, summary active %v; want a root_cause on an inactive papercut", res.Addendum, res.Summary.Active)
	}
	rec := e.get(t, id)
	if rec.Metadata.Active || rec.Metadata.Resolution == nil || *rec.Metadata.Resolution != papercuts.ResolutionFixed {
		t.Errorf("metadata = %+v, want still resolved as fixed", rec.Metadata)
	}
	if n := rec.AddendumCounts[papercuts.AddendumStateChange]; n != 1 {
		t.Errorf("%d state_change addendums, want only the resolve's", n)
	}

	_, err = e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: "run gofmt"})
	requireState(t, err)
	if !strings.Contains(err.Error(), "reactivate it with papercuts_update") {
		t.Errorf("message %q does not say to reactivate with papercuts_update", err)
	}
}

// TestRootCauseRedactedBeforeValidation covers #73 AC1.3: the 300-character
// limit is measured after redaction, and a refused root cause writes
// nothing.
func TestRootCauseRedactedBeforeValidation(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "secret in a root cause")
	body := strings.Repeat("x", 285) + " PGPASSWORD=ab"
	if n := len([]rune(body)); n > papercuts.MaxRootCauseLen {
		t.Fatalf("setup: body is %d characters", n)
	}
	_, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumRootCause, Body: body})
	ve := asValidation(t, err)
	if ve.Field != "body" || ve.Rule != papercuts.RuleLength || !strings.Contains(err.Error(), "1 to 300 characters") {
		t.Errorf("error = %v, want a body length error naming the limit", err)
	}
	if n := len(e.addendums(t, id)); n != 0 {
		t.Errorf("%d addendums, want none", n)
	}
	if rec := e.get(t, id); rec.Projection.CurrentRootCause != nil {
		t.Errorf("current root cause = %q, want none", *rec.Projection.CurrentRootCause)
	}
}
