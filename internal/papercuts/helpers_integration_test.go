//go:build integration

package papercuts_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

var ctx = context.Background()

// ghToken matches the GitHub token pattern (redaction kind github_token).
const ghToken = "ghp_1234567890abcdefghijklmnopqrstuvwxyzAB"

type env struct {
	svc  *papercuts.Service
	st   *store.Store
	pool *pgxpool.Pool
}

// newEnv returns a service over a fresh migrated database, with redaction on.
func newEnv(t *testing.T) env {
	t.Helper()
	pool := testdb.New(t, migrations.Options{})
	st := store.New(pool)
	return env{svc: papercuts.NewService(st, redact.New(true), nil, papercuts.ServiceOptions{}), st: st, pool: pool}
}

// report creates a papercut and returns its id.
func (e env) report(t *testing.T, title string) int64 {
	t.Helper()
	res, err := e.svc.Create(ctx, papercuts.Report{
		Title: title, Description: "description of " + title,
		Context: map[string]any{"repo_name": "tgrunnagle/papercuts-mcp"},
	}, nil)
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return res.Record.Papercut.ID
}

func (e env) update(t *testing.T, r papercuts.UpdateRequest) papercuts.UpdateResult {
	t.Helper()
	res, err := e.svc.Update(ctx, r)
	if err != nil {
		t.Fatalf("update %d: %v", r.ID, err)
	}
	return res
}

func resolveReq(id int64, res papercuts.Resolution, note string) papercuts.UpdateRequest {
	return papercuts.UpdateRequest{
		ID: id, Active: papercuts.Some(false),
		Resolution: papercuts.Some(res), ResolutionNote: papercuts.Some(note),
	}
}

func duplicateReq(id, of int64) papercuts.UpdateRequest {
	r := resolveReq(id, papercuts.ResolutionDuplicate, "same friction")
	r.DuplicateOf = papercuts.Some(of)
	return r
}

func reactivateReq(id int64) papercuts.UpdateRequest {
	return papercuts.UpdateRequest{ID: id, Active: papercuts.Some(true)}
}

func (e env) resolve(t *testing.T, id int64, res papercuts.Resolution, note string) {
	t.Helper()
	e.update(t, resolveReq(id, res, note))
}

func (e env) get(t *testing.T, id int64) papercuts.Record {
	t.Helper()
	res, err := e.svc.Get(ctx, papercuts.GetInput{IDs: []int64{id}, AddendumLimit: new(papercuts.MaxAddendumLimitOne)})
	if err != nil || len(res.Records) != 1 {
		t.Fatalf("get %d: %v (found %d)", id, err, len(res.Records))
	}
	return res.Records[0]
}

// addendums returns a papercut's addendums of the given kinds (all when
// none are given) in ascending id order.
func (e env) addendums(t *testing.T, id int64, kinds ...papercuts.AddendumKind) []papercuts.Addendum {
	t.Helper()
	rec := e.get(t, id)
	var out []papercuts.Addendum
	for i := len(rec.Addendums) - 1; i >= 0; i-- {
		a := rec.Addendums[i]
		if len(kinds) == 0 || contains(kinds, a.Kind) {
			out = append(out, a)
		}
	}
	return out
}

func contains[T comparable](s []T, v T) bool {
	for _, e := range s {
		if e == v {
			return true
		}
	}
	return false
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// norm round-trips v through JSON, so a value built in Go compares equal to
// the same value read back from jsonb.
func norm(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// fromView and toView are the from and to objects a state_change addendum
// holds for a metadata row, as read back from jsonb.
func fromView(md papercuts.Metadata) any {
	return norm(papercuts.StateChangeContext(md, md, nil)["from"])
}

func toView(md papercuts.Metadata) any {
	return norm(papercuts.StateChangeContext(md, md, nil)["to"])
}

// checkStateChange checks that a state_change addendum records the change
// from before to after.
func checkStateChange(t *testing.T, a papercuts.Addendum, before, after papercuts.Metadata) {
	t.Helper()
	if a.Kind != papercuts.AddendumStateChange || a.Body != nil {
		t.Fatalf("addendum %d is %s with body %v, want a state_change with no body", a.ID, a.Kind, a.Body)
	}
	if got, want := norm(a.Context["from"]), fromView(before); !reflect.DeepEqual(got, want) {
		t.Errorf("from = %v, want %v", got, want)
	}
	if got, want := norm(a.Context["to"]), toView(after); !reflect.DeepEqual(got, want) {
		t.Errorf("to = %v, want %v", got, want)
	}
}

func asValidation(t *testing.T, err error) *papercuts.ValidationError {
	t.Helper()
	var ve *papercuts.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error = %v (%T), want a *ValidationError", err, err)
	}
	return ve
}

func asState(t *testing.T, err error) *papercuts.StateError {
	t.Helper()
	var se *papercuts.StateError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v (%T), want a *StateError", err, err)
	}
	return se
}

func requireState(t *testing.T, err error) {
	t.Helper()
	_ = asState(t, err)
}

func asNotFound(t *testing.T, err error) *papercuts.NotFoundError {
	t.Helper()
	var nf *papercuts.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("error = %v (%T), want a *NotFoundError", err, err)
	}
	return nf
}

// recordingStore records the store calls made inside each write
// transaction.
type recordingStore struct {
	*store.Store
	calls *[]string
}

func (r recordingStore) note(name string) { *r.calls = append(*r.calls, name) }

func (r recordingStore) WriteTx(ctx context.Context, fn func(pgx.Tx) error) error {
	*r.calls = nil
	return r.Store.WriteTx(ctx, fn)
}

func (r recordingStore) InsertPapercut(ctx context.Context, tx pgx.Tx, np papercuts.NewPapercut) (papercuts.Record, error) {
	r.note("InsertPapercut")
	return r.Store.InsertPapercut(ctx, tx, np)
}

func (r recordingStore) LockMetadata(ctx context.Context, tx pgx.Tx, ids ...int64) ([]papercuts.Metadata, error) {
	r.note("LockMetadata")
	return r.Store.LockMetadata(ctx, tx, ids...)
}

func (r recordingStore) AppendAddendum(ctx context.Context, tx pgx.Tx, na papercuts.NewAddendum) (papercuts.Addendum, error) {
	r.note("AppendAddendum:" + string(na.Kind))
	return r.Store.AppendAddendum(ctx, tx, na)
}

func (r recordingStore) UpdateMetadata(ctx context.Context, tx pgx.Tx, md papercuts.Metadata) (papercuts.Metadata, error) {
	r.note("UpdateMetadata")
	return r.Store.UpdateMetadata(ctx, tx, md)
}

func (r recordingStore) DuplicateRootTx(ctx context.Context, tx pgx.Tx, id int64) (int64, bool, error) {
	r.note("DuplicateRootTx")
	return r.Store.DuplicateRootTx(ctx, tx, id)
}
