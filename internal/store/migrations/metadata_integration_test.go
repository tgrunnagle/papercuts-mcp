//go:build integration

package migrations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// meta is a papercut_metadata row; nil fields are inserted as NULL.
type meta struct {
	active      bool
	resolution  any
	note        any
	duplicateOf any
	resolvedAt  any // a SQL expression such as "now()", or nil
}

// insertMeta inserts m for a new papercut and returns the error.
func insertMeta(t *testing.T, pool *pgxpool.Pool, m meta) error {
	t.Helper()
	return insertMetaFor(t, pool, newRecord(t, pool), m)
}

func insertMetaFor(t *testing.T, pool *pgxpool.Pool, id int64, m meta) error {
	t.Helper()
	resolvedAt := "NULL"
	if m.resolvedAt != nil {
		resolvedAt = m.resolvedAt.(string)
	}
	return exec(t, pool, `INSERT INTO papercut_metadata (papercut_id, active, resolution, resolution_note, duplicate_of, resolved_at)
		VALUES ($1, $2, $3, $4, $5, `+resolvedAt+`)`, id, m.active, m.resolution, m.note, m.duplicateOf)
}

// updateMeta inserts a valid active row, then updates it to m.
func updateMeta(t *testing.T, pool *pgxpool.Pool, m meta) error {
	t.Helper()
	id := newRecord(t, pool)
	if err := insertMetaFor(t, pool, id, meta{active: true}); err != nil {
		t.Fatal(err)
	}
	resolvedAt := "NULL"
	if m.resolvedAt != nil {
		resolvedAt = m.resolvedAt.(string)
	}
	return exec(t, pool, `UPDATE papercut_metadata
		SET active = $2, resolution = $3, resolution_note = $4, duplicate_of = $5, resolved_at = `+resolvedAt+`
		WHERE papercut_id = $1`, id, m.active, m.resolution, m.note, m.duplicateOf)
}

func TestMetadataActiveChecks(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	for _, tc := range []struct {
		name string
		m    meta
	}{
		{"active with a resolution", meta{active: true, resolution: "fixed", note: "n"}},
		{"active with resolved_at", meta{active: true, resolvedAt: "now()"}},
		{"inactive without a resolution", meta{active: false, note: "n", resolvedAt: "now()"}},
		{"inactive without resolved_at", meta{active: false, resolution: "fixed", note: "n"}},
	} {
		wantCode(t, "insert "+tc.name, insertMeta(t, pool, tc.m), codeCheck)
		wantCode(t, "update to "+tc.name, updateMeta(t, pool, tc.m), codeCheck)
	}
}

func TestMetadataNoteChecks(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	for _, tc := range []struct {
		name string
		m    meta
	}{
		{"inactive with a NULL note", meta{active: false, resolution: "fixed", resolvedAt: "now()"}},
		{"an 8001-character note", meta{active: false, resolution: "fixed", note: strings.Repeat("x", 8001), resolvedAt: "now()"}},
		{"an 8001-character note on an active row", meta{active: true, note: strings.Repeat("x", 8001)}},
	} {
		wantCode(t, "insert "+tc.name, insertMeta(t, pool, tc.m), codeCheck)
		wantCode(t, "update to "+tc.name, updateMeta(t, pool, tc.m), codeCheck)
	}
	if err := insertMeta(t, pool, meta{active: false, resolution: "fixed", note: strings.Repeat("x", 8000), resolvedAt: "now()"}); err != nil {
		t.Errorf("an 8000-character note: %v", err)
	}
}

func TestMetadataDuplicateChecks(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	target := newRecord(t, pool)
	for _, tc := range []struct {
		name string
		m    meta
	}{
		{"duplicate_of with resolution fixed", meta{active: false, resolution: "fixed", note: "n", duplicateOf: target, resolvedAt: "now()"}},
		{"duplicate_of on an active row", meta{active: true, duplicateOf: target}},
		{"resolution duplicate without duplicate_of", meta{active: false, resolution: "duplicate", note: "n", resolvedAt: "now()"}},
	} {
		wantCode(t, "insert "+tc.name, insertMeta(t, pool, tc.m), codeCheck)
		wantCode(t, "update to "+tc.name, updateMeta(t, pool, tc.m), codeCheck)
	}

	self := newRecord(t, pool)
	wantCode(t, "duplicate_of itself", insertMetaFor(t, pool, self,
		meta{active: false, resolution: "duplicate", note: "n", duplicateOf: self, resolvedAt: "now()"}), codeCheck)
}

func TestMetadataValidStates(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{})
	target := newRecord(t, pool)
	for _, res := range []string{"fixed", "obsolete", "duplicate", "wont_fix", "invalid"} {
		m := meta{active: false, resolution: res, note: "why", resolvedAt: "now()"}
		if res == "duplicate" {
			m.duplicateOf = target
		}
		if err := insertMeta(t, pool, m); err != nil {
			t.Errorf("inactive %s: %v", res, err)
		}
	}

	id := newRecord(t, pool)
	mustExec(t, pool, "INSERT INTO papercut_metadata (papercut_id) VALUES ($1)", id)
	var severity string
	var active bool
	if err := pool.QueryRow(ctx, "SELECT severity, active FROM papercut_metadata WHERE papercut_id = $1", id).Scan(&severity, &active); err != nil {
		t.Fatal(err)
	}
	if severity != "medium" || !active {
		t.Errorf("default row: severity %q, active %v; want medium, true", severity, active)
	}
}

func TestSearchOccurrenceCheck(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	id := newRecord(t, pool)
	wantCode(t, "occurrence_count 0", exec(t, pool,
		"INSERT INTO papercut_search (papercut_id, occurrence_count, last_seen_at, search_tsv) VALUES ($1, 0, now(), ''::tsvector)", id), codeCheck)
	if err := exec(t, pool,
		"INSERT INTO papercut_search (papercut_id, occurrence_count, last_seen_at, search_tsv) VALUES ($1, 1, now(), ''::tsvector)", id); err != nil {
		t.Errorf("occurrence_count 1: %v", err)
	}
}
