//go:build integration

package store_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// afterFirstGetRead is a pgx query tracer that, once armed, calls fn once,
// right after Get's first statement (its papercuts read) ends: between the
// statements of one Get.
type afterFirstGetRead struct {
	mu    sync.Mutex
	armed bool
	fn    func()
}

// getReadKey marks the context of Get's papercuts read.
type getReadKey struct{}

func (a *afterFirstGetRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "JOIN papercut_metadata m ON m.papercut_id = p.id") {
		return context.WithValue(ctx, getReadKey{}, true)
	}
	return ctx
}

func (a *afterFirstGetRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(getReadKey{}) == nil {
		return
	}
	a.mu.Lock()
	fire := a.armed
	a.armed = false
	a.mu.Unlock()
	if fire {
		a.fn()
	}
}

// TestGetRecordedVersionsShareSnapshot covers #72 AC2.7: an occurrence that
// commits between the statements of a Get appears in none of
// occurrence_count, addendum_counts, and the recorded versions and commits,
// because Get reads one snapshot; the next Get sees it in all of them.
func TestGetRecordedVersionsShareSnapshot(t *testing.T) {
	writer, base := newStore(t)
	rec, err := writer.Create(ctx, store.NewPapercut{
		Title: "gh pr checks hangs", Description: "gh pr checks never returns",
		Context:  map[string]any{"repo_name": "org/a", "commit": "aaaaaaa", "versions": map[string]any{"gh": "2.80.0"}},
		Severity: papercuts.SeverityMedium,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Papercut.ID

	tracer := &afterFirstGetRead{}
	cfg, err := pgxpool.ParseConfig(base.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	reader := store.New(pool)

	committed := false
	tracer.fn = func() {
		err := writer.WriteTx(ctx, func(tx pgx.Tx) error {
			_, err := writer.AppendAddendum(ctx, tx, store.NewAddendum{
				PapercutID: id, Kind: papercuts.AddendumOccurrence,
				Context: map[string]any{"repo_name": "org/a", "commit": "bbbbbbb", "versions": map[string]any{"gh": "2.106.1"}},
			})
			return err
		})
		if err != nil {
			t.Errorf("concurrent occurrence: %v", err)
			return
		}
		committed = true
	}

	get := func() store.Record {
		t.Helper()
		found, _, err := reader.Get(ctx, store.GetQuery{IDs: []int64{id}, AddendumLimit: 20})
		if err != nil || len(found) != 1 {
			t.Fatalf("get %d: %v (found %d)", id, err, len(found))
		}
		return found[0]
	}
	check := func(when string, r store.Record, occurrences int, version, commit string) {
		t.Helper()
		if r.Projection.OccurrenceCount != occurrences || r.AddendumCounts[papercuts.AddendumOccurrence] != occurrences-1 ||
			r.RecordedVersions["gh"].Version != version || r.RecordedCommits["org/a"].Commit != commit {
			t.Errorf("%s: occurrence_count %d, occurrence addendums %d, gh %q, org/a commit %q; want %d, %d, %q, %q",
				when, r.Projection.OccurrenceCount, r.AddendumCounts[papercuts.AddendumOccurrence],
				r.RecordedVersions["gh"].Version, r.RecordedCommits["org/a"].Commit, occurrences, occurrences-1, version, commit)
		}
	}

	tracer.mu.Lock()
	tracer.armed = true
	tracer.mu.Unlock()
	during := get()
	if !committed {
		t.Fatal("the occurrence did not commit during the Get")
	}
	check("the Get the occurrence committed during", during, 1, "2.80.0", "aaaaaaa")
	check("the next Get", get(), 2, "2.106.1", "bbbbbbb")
}
