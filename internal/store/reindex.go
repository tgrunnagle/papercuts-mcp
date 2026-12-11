package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrServerRunning is returned by Reindex, and by reembed, when it cannot
// take the serve key exclusively: a serve process holds it shared, or
// another reindex or reembed holds it.
var ErrServerRunning = errors.New("a papercuts-mcp server is running; stop it first (or wait for the reembed or reindex that holds the serve lock)")

// ReindexResult counts what one reindex changed.
type ReindexResult struct {
	// Updated is the number of projection rows that differed from the record
	// and were rewritten.
	Updated int64
	// Inserted is the number of missing projection rows that were created,
	// stale.
	Inserted int64
	// MarkedStale is the number of updated rows whose current_workaround or
	// current_root_cause changed, so their embedding_version was raised.
	MarkedStale int64
}

// derivedSQL computes, per papercut, the projection fields reindex rebuilds
// (docs/design/mvp.md § 4.6), as the columns id, cw, rc, oc, ls, and tsv.
var derivedSQL = `
	SELECT p.id, d.cw, d.rc, d.oc, d.ls, ` + searchTSVSQL("d.cw", "d.rc") + ` AS tsv
	FROM papercuts p
	CROSS JOIN LATERAL (
	  SELECT
	    coalesce((SELECT a.body FROM addendums a
	              WHERE a.papercut_id = p.id AND a.kind = 'workaround'
	              ORDER BY a.id DESC LIMIT 1), p.workaround) AS cw,
	    (SELECT a.body FROM addendums a
	     WHERE a.papercut_id = p.id AND a.kind = 'root_cause'
	     ORDER BY a.id DESC LIMIT 1) AS rc,
	    1 + (SELECT count(*) FROM addendums a
	         WHERE a.papercut_id = p.id AND a.kind = 'occurrence')::int AS oc,
	    GREATEST(p.created_at, (SELECT max(a.created_at) FROM addendums a
	                            WHERE a.papercut_id = p.id AND a.kind = 'occurrence')) AS ls
	) d`

// Reindex rebuilds papercut_search from papercuts and addendums, except the
// vectors (docs/design/mvp.md § 4.6). It must run on a dedicated *pgx.Conn,
// outside any pool.
//
// It first takes the serve key exclusively as a session lock, without
// waiting; when that is refused it returns ErrServerRunning and changes
// nothing. It releases the lock before it returns; a command that exits
// right after releases it by closing the connection either way.
//
// In one READ COMMITTED transaction it then updates in place every row whose
// current_workaround, current_root_cause, occurrence_count, last_seen_at, or
// search_tsv differs from the record, and inserts any missing row as stale.
// It keeps embedding, embedding_model, embedding_version, and
// embedded_version, except that it raises embedding_version by 1 where
// current_workaround or current_root_cause changed: the embedded text
// (papercuts.EmbeddedText) depends on nothing else that can change. Its
// writes do not use WriteTx, whose shared lock would be refused against its
// own exclusive one.
func Reindex(ctx context.Context, conn *pgx.Conn) (ReindexResult, error) {
	granted, err := TryServeLockExclusive(ctx, conn)
	if err != nil {
		return ReindexResult{}, err
	}
	if !granted {
		return ReindexResult{}, ErrServerRunning
	}
	defer UnlockServeLockExclusive(context.WithoutCancel(ctx), conn)

	var res ReindexResult
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			WITH d AS (`+derivedSQL+`),
			u AS (
			  UPDATE papercut_search s
			  SET current_workaround = x.cw,
			      current_root_cause = x.rc,
			      occurrence_count = x.oc,
			      last_seen_at = x.ls,
			      search_tsv = x.tsv,
			      embedding_version = s.embedding_version + CASE WHEN x.text_changed THEN 1 ELSE 0 END
			  FROM (
			    SELECT d.*, (s0.current_workaround IS DISTINCT FROM d.cw
			                 OR s0.current_root_cause IS DISTINCT FROM d.rc) AS text_changed
			    FROM d JOIN papercut_search s0 ON s0.papercut_id = d.id
			    WHERE s0.current_workaround IS DISTINCT FROM d.cw
			       OR s0.current_root_cause IS DISTINCT FROM d.rc
			       OR s0.occurrence_count <> d.oc
			       OR s0.last_seen_at <> d.ls
			       OR s0.search_tsv <> d.tsv
			  ) x
			  WHERE s.papercut_id = x.id
			  RETURNING x.text_changed
			)
			SELECT count(*), count(*) FILTER (WHERE text_changed) FROM u`,
		).Scan(&res.Updated, &res.MarkedStale)
		if err != nil {
			return fmt.Errorf("update projection rows: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO papercut_search
			  (papercut_id, current_workaround, current_root_cause, occurrence_count, last_seen_at, search_tsv,
			   embedding_version, embedded_version)
			SELECT d.id, d.cw, d.rc, d.oc, d.ls, d.tsv, 1, NULL
			FROM (`+derivedSQL+`) d
			WHERE NOT EXISTS (SELECT 1 FROM papercut_search s WHERE s.papercut_id = d.id)`)
		if err != nil {
			return fmt.Errorf("insert missing projection rows: %w", err)
		}
		res.Inserted = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return ReindexResult{}, err
	}
	return res, nil
}
