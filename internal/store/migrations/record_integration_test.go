//go:build integration

package migrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// wantInsertOnly fails unless err is the insert-only trigger's error for
// table.
func wantInsertOnly(t *testing.T, what string, err error, table string) {
	t.Helper()
	wantCode(t, what, err, codeRestrict)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && !strings.Contains(pe.Message, table+" is insert-only") {
		t.Errorf("%s: message %q does not name %s as insert-only", what, pe.Message, table)
	}
}

// rowText returns the whole row as text, to check it is unchanged.
func rowText(t *testing.T, pool *pgxpool.Pool, table string, id int64) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), "SELECT t::text FROM "+table+" t WHERE id = $1", id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func rowExists(t *testing.T, pool *pgxpool.Pool, table string, id int64) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE id = $1)", id).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestPapercutsRejectUpdate(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	id := newRecord(t, pool)
	before := rowText(t, pool, "papercuts", id)
	for col, set := range map[string]string{
		"title":      "title = 'changed'",
		"context":    `context = '{"repo_name": "x"}'`,
		"created_at": "created_at = now() - interval '1 day'",
	} {
		wantInsertOnly(t, "update "+col, exec(t, pool, "UPDATE papercuts SET "+set+" WHERE id = $1", id), "papercuts")
	}
	if after := rowText(t, pool, "papercuts", id); after != before {
		t.Errorf("row changed from %s to %s", before, after)
	}
}

func TestAddendumsRejectUpdate(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{})
	pc := newRecord(t, pool)
	var id int64
	if err := pool.QueryRow(ctx,
		"INSERT INTO addendums (papercut_id, kind, body) VALUES ($1, 'note', 'a note') RETURNING id", pc).Scan(&id); err != nil {
		t.Fatal(err)
	}
	before := rowText(t, pool, "addendums", id)
	for col, set := range map[string]string{
		"body":    "body = 'changed'",
		"kind":    "kind = 'workaround'",
		"context": `context = '{"repo_name": "x"}'`,
	} {
		wantInsertOnly(t, "update "+col, exec(t, pool, "UPDATE addendums SET "+set+" WHERE id = $1", id), "addendums")
	}
	if after := rowText(t, pool, "addendums", id); after != before {
		t.Errorf("row changed from %s to %s", before, after)
	}
}

func TestDeleteCascades(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t, migrations.Options{})
	id := newPapercut(t, pool)
	keep := newPapercut(t, pool)
	for _, pc := range []int64{id, keep} {
		mustExec(t, pool, "INSERT INTO addendums (papercut_id, kind) VALUES ($1, 'occurrence')", pc)
	}

	mustExec(t, pool, "DELETE FROM papercuts WHERE id = $1", id)

	for _, table := range []string{"addendums", "papercut_metadata", "papercut_search"} {
		var gone, kept int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FILTER (WHERE papercut_id = $1), count(*) FILTER (WHERE papercut_id = $2) FROM "+table,
			id, keep).Scan(&gone, &kept); err != nil {
			t.Fatal(err)
		}
		if gone != 0 || kept != 1 {
			t.Errorf("%s: %d rows left for the deleted papercut and %d for the other; want 0 and 1", table, gone, kept)
		}
	}
}

func TestDeleteDuplicateTargetFails(t *testing.T) {
	pool := testdb.New(t, migrations.Options{})
	target := newPapercut(t, pool)
	dup := newRecord(t, pool)
	mustExec(t, pool, `INSERT INTO papercut_metadata (papercut_id, active, resolution, resolution_note, duplicate_of, resolved_at)
		VALUES ($1, false, 'duplicate', 'same as the target', $2, now())`, dup, target)

	wantCode(t, "delete the target of a duplicate", exec(t, pool, "DELETE FROM papercuts WHERE id = $1", target), codeForeignKey)
	if !rowExists(t, pool, "papercuts", target) {
		t.Error("the duplicate target was deleted")
	}
}
