//go:build integration

package store_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

func TestCreateWritesThreeRows(t *testing.T) {
	s, pool := newStore(t)
	w := "pass --no-cache"
	rec, err := s.Create(ctx, store.NewPapercut{
		Title:       "go test caches a stale build",
		Description: "the cache key misses an env var",
		Workaround:  &w,
		Context:     map[string]any{"repo_name": "papercuts-mcp", "tool": "go"},
		Severity:    papercuts.SeverityHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Papercut.ID

	var title, desc, workaround, ctxJSON string
	if err := pool.QueryRow(ctx, "SELECT title, description, workaround, context::text FROM papercuts WHERE id = $1", id).
		Scan(&title, &desc, &workaround, &ctxJSON); err != nil {
		t.Fatalf("papercuts row: %v", err)
	}
	var gotCtx map[string]any
	if err := json.Unmarshal([]byte(ctxJSON), &gotCtx); err != nil {
		t.Fatal(err)
	}
	if title != "go test caches a stale build" || desc != "the cache key misses an env var" || workaround != w || gotCtx["tool"] != "go" {
		t.Errorf("papercuts row = %q, %q, %q, %s", title, desc, workaround, ctxJSON)
	}

	var sev string
	var active bool
	if err := pool.QueryRow(ctx, "SELECT severity::text, active FROM papercut_metadata WHERE papercut_id = $1", id).
		Scan(&sev, &active); err != nil {
		t.Fatalf("metadata row: %v", err)
	}
	if sev != "high" || !active {
		t.Errorf("metadata severity %q active %v, want high, true", sev, active)
	}

	p := projection(t, pool, id)
	var createdAt string
	if err := pool.QueryRow(ctx, "SELECT created_at::text FROM papercuts WHERE id = $1", id).Scan(&createdAt); err != nil {
		t.Fatal(err)
	}
	if p.CurrentWorkaround == nil || *p.CurrentWorkaround != w {
		t.Errorf("current_workaround = %v, want %q", p.CurrentWorkaround, w)
	}
	if p.OccurrenceCount != 1 || p.LastSeenAt != createdAt || p.EmbeddingVersion != 1 || p.EmbeddedVersion != nil {
		t.Errorf("projection = %+v; want occurrence_count 1, last_seen_at %s, embedding_version 1, embedded_version NULL", p, createdAt)
	}
	for _, word := range []string{"'stale':", "'cache':", "'no-cache':"} {
		if !strings.Contains(p.SearchTSV, word) {
			t.Errorf("search_tsv %s lacks %s", p.SearchTSV, word)
		}
	}

	if rec.Metadata.Severity != papercuts.SeverityHigh || rec.Projection.OccurrenceCount != 1 || rec.Papercut.CreatedAt.IsZero() {
		t.Errorf("returned record = %+v", rec)
	}
}

// TestCreateType: an empty type takes the column's default, and a set one is
// stored; an unknown one fails the create.
func TestCreateType(t *testing.T) {
	s, _ := newStore(t)
	for in, want := range map[papercuts.Type]papercuts.Type{
		"": papercuts.TypeFriction, papercuts.TypeFriction: papercuts.TypeFriction, papercuts.TypeBug: papercuts.TypeBug,
	} {
		rec, err := s.Create(ctx, store.NewPapercut{Title: "t", Description: "d", Type: in, Severity: papercuts.SeverityLow})
		if err != nil {
			t.Fatalf("type %q: %v", in, err)
		}
		if rec.Metadata.Type != want {
			t.Errorf("type %q stored as %q, want %q", in, rec.Metadata.Type, want)
		}
	}
	if _, err := s.Create(ctx, store.NewPapercut{Title: "t", Description: "d", Type: "chore", Severity: papercuts.SeverityLow}); err == nil {
		t.Error("create with an unknown type succeeded")
	}
}

func TestCreateIsAtomic(t *testing.T) {
	s, pool := newStore(t)
	_, err := s.Create(ctx, store.NewPapercut{
		Title:       strings.Repeat("x", 201),
		Description: "d",
		Severity:    papercuts.SeverityLow,
	})
	if err == nil {
		t.Fatal("create with a 201-character title succeeded")
	}
	for _, table := range []string{"papercuts", "papercut_metadata", "papercut_search"} {
		if n := count(t, pool, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("%s has %d rows after a failed create, want 0", table, n)
		}
	}

	// A failure on a later insert rolls back the earlier ones too.
	_, err = s.Create(ctx, store.NewPapercut{Title: "t", Description: "d", Severity: "severe"})
	if err == nil {
		t.Fatal("create with an invalid severity succeeded")
	}
	for _, table := range []string{"papercuts", "papercut_metadata", "papercut_search"} {
		if n := count(t, pool, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("%s has %d rows after a failed metadata insert, want 0", table, n)
		}
	}

	// A failure on the last insert, the projection row, rolls back both
	// earlier ones.
	exec(t, pool, `CREATE FUNCTION fail_insert() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'projection insert refused'; END $$`)
	exec(t, pool, `CREATE TRIGGER fail_insert BEFORE INSERT ON papercut_search
		FOR EACH ROW EXECUTE FUNCTION fail_insert()`)
	if _, err := s.Create(ctx, store.NewPapercut{Title: "t", Description: "d", Severity: papercuts.SeverityLow}); err == nil {
		t.Fatal("create with a failing projection insert succeeded")
	}
	for _, table := range []string{"papercuts", "papercut_metadata", "papercut_search"} {
		if n := count(t, pool, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("%s has %d rows after a failed projection insert, want 0", table, n)
		}
	}
}

func TestGetAddendumOrder(t *testing.T) {
	s, _ := newStore(t)
	id := create(t, s, "addendum order", nil).Papercut.ID
	other := create(t, s, "other papercut", nil).Papercut.ID
	kinds := []papercuts.AddendumKind{
		papercuts.AddendumNote, papercuts.AddendumOccurrence, papercuts.AddendumWorkaround,
		papercuts.AddendumStateChange, papercuts.AddendumNote,
	}
	var want []int64
	for i, k := range kinds {
		var body *string
		if k == papercuts.AddendumNote || k == papercuts.AddendumWorkaround {
			body = new("body " + string(k))
		}
		want = append(want, appendAddendum(t, s, id, k, body).ID)
		if i == 2 {
			appendAddendum(t, s, other, papercuts.AddendumNote, new("elsewhere"))
		}
	}
	slices.Reverse(want)

	found, missing, err := s.Get(ctx, store.GetQuery{IDs: []int64{id}, AddendumLimit: papercuts.MaxAddendumLimitOne})
	if err != nil || len(found) != 1 || len(missing) != 0 {
		t.Fatalf("get: %d found, missing %v, err %v", len(found), missing, err)
	}
	var got []int64
	gotKinds := map[papercuts.AddendumKind]bool{}
	for _, a := range found[0].Addendums {
		got = append(got, a.ID)
		gotKinds[a.Kind] = true
		if a.PapercutID != id {
			t.Errorf("addendum %d belongs to papercut %d", a.ID, a.PapercutID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("addendum ids %v, want %v (descending)", got, want)
	}
	if len(gotKinds) != 4 {
		t.Errorf("got kinds %v, want all four", gotKinds)
	}
}

func TestGetReportsMissingIDs(t *testing.T) {
	s, _ := newStore(t)
	a := create(t, s, "first", nil).Papercut.ID
	b := create(t, s, "second", new("restart it")).Papercut.ID
	const absent = 999999

	found, missing, err := s.Get(ctx, store.GetQuery{IDs: []int64{b, absent, a}})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || found[0].Papercut.ID != b || found[1].Papercut.ID != a {
		t.Errorf("found %d records, want papercuts %d and %d in request order", len(found), b, a)
	}
	if !slices.Equal(missing, []int64{absent}) {
		t.Errorf("missing = %v, want [%d]", missing, absent)
	}
	r := found[0]
	if r.Projection.CurrentWorkaround == nil || *r.Projection.CurrentWorkaround != "restart it" ||
		r.Metadata.PapercutID != b || !r.Metadata.Active || r.Papercut.Context["repo_name"] != "papercuts-mcp" {
		t.Errorf("record = %+v", r)
	}

	for _, ids := range [][]int64{nil, make([]int64, store.MaxGetIDs+1)} {
		if _, _, err := s.Get(ctx, store.GetQuery{IDs: ids}); err == nil {
			t.Errorf("get with %d ids succeeded", len(ids))
		}
	}
}

func TestGetWithoutMetadataRow(t *testing.T) {
	s, pool := newStore(t)
	ok := create(t, s, "intact", nil).Papercut.ID
	id := create(t, s, "metadata deleted by hand", nil).Papercut.ID
	appendAddendum(t, s, id, papercuts.AddendumNote, new("a note"))
	exec(t, pool, "DELETE FROM papercut_metadata WHERE papercut_id = $1", id)

	// The intact papercut makes Get read addendums, which include the
	// orphaned papercut's note.
	_, _, err := s.Get(ctx, store.GetQuery{IDs: []int64{ok, id}, AddendumLimit: 1})
	if err == nil || !strings.Contains(err.Error(), "no metadata row") {
		t.Errorf("get of a papercut with addendums and no metadata row: %v, want a no metadata row error", err)
	}
}

func TestRepoQueriesUseIndexes(t *testing.T) {
	s, pool := newStore(t)
	for i := range 5 {
		id := create(t, s, "repo query "+string(rune('a'+i)), nil).Papercut.ID
		appendAddendum(t, s, id, papercuts.AddendumOccurrence, nil)
	}
	exec(t, pool, "ANALYZE")

	// SET applies to the connection, so the session pins one connection.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, "RESET enable_seqscan") }()

	for query, index := range map[string]string{
		`SELECT id FROM papercuts WHERE context->>'repo_name' = 'papercuts-mcp' ORDER BY created_at DESC`:      "papercuts_repo_idx",
		`SELECT papercut_id FROM addendums WHERE context->>'repo_name' = 'papercuts-mcp' ORDER BY papercut_id`: "addendums_repo_idx",
	} {
		var plan string
		if err := conn.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+query).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan, `"Index Name": "`+index+`"`) {
			t.Errorf("plan for %s does not use %s:\n%s", query, index, plan)
		}
	}
}

func TestGetAddendumPage(t *testing.T) {
	s, _ := newStore(t)
	id := create(t, s, "paged", nil).Papercut.ID
	other := create(t, s, "other", nil).Papercut.ID
	n1 := appendAddendum(t, s, id, papercuts.AddendumNote, new("n1")).ID
	w1 := appendAddendum(t, s, id, papercuts.AddendumWorkaround, new("w1")).ID
	n2 := appendAddendum(t, s, id, papercuts.AddendumNote, new("n2")).ID
	onOther := appendAddendum(t, s, other, papercuts.AddendumNote, new("elsewhere")).ID

	page := func(q store.GetQuery) store.Record {
		t.Helper()
		found, _, err := s.Get(ctx, q)
		if err != nil || len(found) == 0 {
			t.Fatalf("get %+v: %d found, err %v", q, len(found), err)
		}
		return found[0]
	}
	addendumIDs := func(r store.Record) []int64 {
		var out []int64
		for _, a := range r.Addendums {
			out = append(out, a.ID)
		}
		return out
	}
	wantCounts := map[papercuts.AddendumKind]int{
		papercuts.AddendumNote: 2, papercuts.AddendumWorkaround: 1, papercuts.AddendumOccurrence: 0, papercuts.AddendumStateChange: 0,
		papercuts.AddendumRootCause: 0,
	}

	for _, tc := range []struct {
		name      string
		q         store.GetQuery
		want      []int64
		truncated bool
	}{
		{"every kind", store.GetQuery{IDs: []int64{id}, AddendumLimit: 10}, []int64{n2, w1, n1}, false},
		{"limit 2", store.GetQuery{IDs: []int64{id}, AddendumLimit: 2}, []int64{n2, w1}, true},
		{"limit 0", store.GetQuery{IDs: []int64{id}, AddendumLimit: 0}, nil, true},
		{"notes", store.GetQuery{IDs: []int64{id}, AddendumLimit: 10, AddendumKinds: []papercuts.AddendumKind{papercuts.AddendumNote}}, []int64{n2, n1}, false},
		{"notes, limit 1", store.GetQuery{IDs: []int64{id}, AddendumLimit: 1, AddendumKinds: []papercuts.AddendumKind{papercuts.AddendumNote}}, []int64{n2}, true},
		{"before n2", store.GetQuery{IDs: []int64{id}, AddendumLimit: 1, AddendumBefore: &n2}, []int64{w1}, true},
		{"before w1", store.GetQuery{IDs: []int64{id}, AddendumLimit: 1, AddendumBefore: &w1}, []int64{n1}, false},
		{"notes before n1", store.GetQuery{IDs: []int64{id}, AddendumLimit: 0, AddendumBefore: &n1,
			AddendumKinds: []papercuts.AddendumKind{papercuts.AddendumNote}}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := page(tc.q)
			if got := addendumIDs(r); !slices.Equal(got, tc.want) || r.AddendumsTruncated != tc.truncated {
				t.Errorf("addendums %v, truncated %v; want %v, %v", got, r.AddendumsTruncated, tc.want, tc.truncated)
			}
			if !maps.Equal(r.AddendumCounts, wantCounts) {
				t.Errorf("counts %v, want %v", r.AddendumCounts, wantCounts)
			}
		})
	}

	if _, _, err := s.Get(ctx, store.GetQuery{IDs: []int64{id}, AddendumBefore: &onOther}); !errors.Is(err, papercuts.ErrAddendumNotOwned) {
		t.Errorf("before an addendum of another papercut: %v, want ErrAddendumNotOwned", err)
	}
	// A missing papercut is reported missing, not as a bad addendum_before.
	if found, missing, err := s.Get(ctx, store.GetQuery{IDs: []int64{999999}, AddendumBefore: &n1}); err != nil || len(found) != 0 || len(missing) != 1 {
		t.Errorf("before on a missing papercut: %d found, missing %v, err %v", len(found), missing, err)
	}
	if _, _, err := s.Get(ctx, store.GetQuery{IDs: []int64{id, other}, AddendumBefore: &n1}); err == nil {
		t.Error("addendum_before with two ids succeeded")
	}
}
