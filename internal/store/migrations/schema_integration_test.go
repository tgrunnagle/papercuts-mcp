//go:build integration

package migrations_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// The column and constraint lines of docs/design/mvp.md § 5, as snapshot
// prints them, with the embedding column at the default dimension.
var wantColumns = []string{
	"column addendums.body text",
	"column addendums.context jsonb not null default '{}'::jsonb",
	"column addendums.created_at timestamp with time zone not null default now()",
	"column addendums.id bigint not null identity a",
	"column addendums.kind addendum_kind not null",
	"column addendums.papercut_id bigint not null",
	"column papercut_metadata.active boolean not null default true",
	"column papercut_metadata.context jsonb not null default '{}'::jsonb",
	"column papercut_metadata.duplicate_of bigint",
	"column papercut_metadata.papercut_id bigint not null",
	"column papercut_metadata.resolution resolution",
	"column papercut_metadata.resolution_note text",
	"column papercut_metadata.resolved_at timestamp with time zone",
	"column papercut_metadata.severity severity not null default 'medium'::severity",
	"column papercut_metadata.type papercut_type not null default 'friction'::papercut_type",
	"column papercut_metadata.updated_at timestamp with time zone not null default now()",
	"column papercut_search.current_root_cause text",
	"column papercut_search.current_workaround text",
	"column papercut_search.embedded_version integer",
	"column papercut_search.embedding vector(768)",
	"column papercut_search.embedding_model text",
	"column papercut_search.embedding_version integer not null default 1",
	"column papercut_search.last_seen_at timestamp with time zone not null",
	"column papercut_search.occurrence_count integer not null default 1",
	"column papercut_search.papercut_id bigint not null",
	"column papercut_search.search_tsv tsvector not null",
	"column papercuts.context jsonb not null default '{}'::jsonb",
	"column papercuts.created_at timestamp with time zone not null default now()",
	"column papercuts.description text not null",
	"column papercuts.id bigint not null identity a",
	"column papercuts.title text not null",
	"column papercuts.workaround text",
}

var wantForeignKeys = []string{
	"constraint addendums FOREIGN KEY (papercut_id) REFERENCES papercuts(id) ON DELETE CASCADE",
	"constraint papercut_metadata FOREIGN KEY (duplicate_of) REFERENCES papercuts(id)",
	"constraint papercut_metadata FOREIGN KEY (papercut_id) REFERENCES papercuts(id) ON DELETE CASCADE",
	"constraint papercut_search FOREIGN KEY (papercut_id) REFERENCES papercuts(id) ON DELETE CASCADE",
}

var wantEnums = []string{
	"enum addendum_kind note,workaround,occurrence,state_change,root_cause",
	"enum papercut_type friction,bug",
	"enum resolution fixed,obsolete,duplicate,wont_fix,invalid",
	"enum severity low,medium,high",
}

func TestSchemaShape(t *testing.T) {
	snap := snapshot(t, testdb.New(t, migrations.Options{EmbeddingDimensions: 768}))
	compare(t, "columns", withPrefix(snap, "column "), wantColumns)
	compare(t, "foreign keys", withPrefix(snap, "constraint ", "FOREIGN KEY"), wantForeignKeys)
	compare(t, "enums", withPrefix(snap, "enum "), wantEnums)
}

func TestSchemaIndexes(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	rows, err := pool.Query(ctx, `
		SELECT indexname, indexdef FROM pg_indexes
		WHERE schemaname = 'public' AND tablename <> 'goose_db_version' AND indexname NOT LIKE '%_pkey'`)
	if err != nil {
		t.Fatal(err)
	}
	defs := map[string]string{}
	var names []string
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatal(err)
		}
		defs[name] = def
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	want := []string{
		"addendums_context_idx", "addendums_papercut_idx", "addendums_repo_idx",
		"metadata_context_idx", "metadata_resolved_idx", "metadata_state_idx",
		"papercuts_context_idx", "papercuts_repo_idx", "papercuts_title_trgm_idx",
		"search_embedding_idx", "search_occurrences_idx", "search_seen_idx",
		"search_stale_idx", "search_tsv_idx",
	}
	compare(t, "index names", names, want)

	for name, wantDef := range map[string]string{
		"metadata_resolved_idx":    "ON public.papercut_metadata USING btree (resolution, resolved_at DESC) WHERE (NOT active)",
		"search_stale_idx":         "ON public.papercut_search USING btree (papercut_id) WHERE (embedded_version IS DISTINCT FROM embedding_version)",
		"search_embedding_idx":     "ON public.papercut_search USING hnsw (embedding vector_cosine_ops)",
		"papercuts_title_trgm_idx": "ON public.papercuts USING gin (title gin_trgm_ops)",
		"papercuts_repo_idx":       "ON public.papercuts USING btree (((context ->> 'repo_name'::text)), created_at DESC)",
	} {
		if !strings.HasSuffix(defs[name], wantDef) {
			t.Errorf("%s = %q, want it to end %q", name, defs[name], wantDef)
		}
	}
}

func TestRecordLengthChecks(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	a := strings.Repeat
	ins := func(title, desc string, workaround any) error {
		return exec(t, pool, "INSERT INTO papercuts (title, description, workaround) VALUES ($1, $2, $3)", title, desc, workaround)
	}
	for _, tc := range []struct {
		name        string
		title, desc string
		workaround  any
	}{
		{"empty title", "", "d", nil},
		{"201-character title", a("x", 201), "d", nil},
		{"empty description", "t", "", nil},
		{"8001-character description", "t", a("x", 8001), nil},
		{"8001-character workaround", "t", "d", a("x", 8001)},
	} {
		wantCode(t, tc.name, ins(tc.title, tc.desc, tc.workaround), codeCheck)
	}
	for _, tc := range []struct {
		name        string
		title, desc string
		workaround  any
	}{
		{"200 multi-byte characters in the title", a("é", 200), "d", nil},
		{"200 four-byte characters in the title", a("🙂", 200), "d", nil},
		{"8000-character description and workaround", "t", a("x", 8000), a("x", 8000)},
		{"1-character title and description", "t", "d", nil},
	} {
		if err := ins(tc.title, tc.desc, tc.workaround); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestAddendumBodyCheck(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	id := newRecord(t, pool)
	ins := func(kind string) error {
		return exec(t, pool, "INSERT INTO addendums (papercut_id, kind, body) VALUES ($1, $2, NULL)", id, kind)
	}
	for _, kind := range []string{"note", "workaround", "root_cause"} {
		wantCode(t, kind+" with a NULL body", ins(kind), codeCheck)
	}
	for _, kind := range []string{"occurrence", "state_change"} {
		if err := ins(kind); err != nil {
			t.Errorf("%s with a NULL body: %v", kind, err)
		}
	}
	wantCode(t, "8001-character body", exec(t, pool,
		"INSERT INTO addendums (papercut_id, kind, body) VALUES ($1, 'note', $2)", id, strings.Repeat("x", 8001)), codeCheck)
}

func TestDownThenUpRoundTrip(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: 768})
	before := snapshot(t, pool)

	r := production(t, pool, 768)
	if _, err := r.DownTo(ctx, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if got := appliedVersions(t, pool); len(got) != 0 {
		t.Fatalf("applied after down to 0 = %v", got)
	}
	for _, table := range []string{"papercuts", "addendums", "papercut_metadata", "papercut_search"} {
		if tableExists(t, pool, table) {
			t.Errorf("table %s survived down to 0", table)
		}
	}
	up(t, r)
	compare(t, "schema after down to 0 and up", snapshot(t, pool), before)
}

// compare reports the lines missing from got and the unexpected ones.
func compare(t *testing.T, what string, got, want []string) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("%s: missing %q", what, w)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			t.Errorf("%s: unexpected %q", what, g)
		}
	}
}
