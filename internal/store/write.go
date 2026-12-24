package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// NewAddendum is an addendum to append (papercuts.NewAddendum). The store
// writes it as given; the caller has already validated and redacted it and
// applied the state rules.
type NewAddendum = papercuts.NewAddendum

// LockMetadata locks the metadata rows of ids with SELECT … FOR UPDATE, in
// ascending id order, and returns their current values in that order. Ids
// that do not exist are left out of the result. It is the first statement
// after the serve lock in every service write (docs/design/mvp.md § 4.5,
// "Lock order"), and tx must come from WriteTx.
func (s *Store) LockMetadata(ctx context.Context, tx pgx.Tx, ids ...int64) ([]papercuts.Metadata, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+metadataColumns+`
		FROM papercut_metadata
		WHERE papercut_id = ANY($1)
		ORDER BY papercut_id
		FOR UPDATE`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []papercuts.Metadata
	for rows.Next() {
		md, err := scanMetadata(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, md)
	}
	return out, rows.Err()
}

// AppendAddendum inserts an addendum and, in the same transaction, locks the
// papercut's projection row FOR UPDATE and applies the kind's effect
// (docs/design/mvp.md § 4.2, § 4.6):
//
//   - note: search_tsv is recomputed.
//   - workaround: current_workaround becomes the body of the papercut's
//     highest-id workaround addendum (this one, when the caller holds the
//     metadata lock), search_tsv is recomputed, and embedding_version
//     increases by 1, so the row is stale.
//   - root_cause: current_root_cause becomes the body of the papercut's
//     highest-id root_cause addendum, the same way, search_tsv is
//     recomputed, and embedding_version increases by 1.
//   - occurrence: occurrence_count increases by 1 and last_seen_at becomes
//     GREATEST(last_seen_at, the addendum's created_at).
//   - state_change: the projection is unchanged.
//
// tx must come from WriteTx, and the caller should hold the papercut's
// metadata row lock (LockMetadata) so addendum ids follow commit order
// (docs/design/mvp.md § 4.2). It returns ErrNotFound when the papercut does
// not exist, and an error when its projection row is missing; either way
// the caller's transaction must not commit.
func (s *Store) AppendAddendum(ctx context.Context, tx pgx.Tx, na NewAddendum) (papercuts.Addendum, error) {
	a, err := scanAddendum(tx.QueryRow(ctx, `
		INSERT INTO addendums (papercut_id, kind, body, context)
		VALUES ($1, $2::text::addendum_kind, $3, $4)
		RETURNING `+addendumColumns,
		na.PapercutID, string(na.Kind), na.Body, orEmpty(na.Context)))
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23503" && pe.ConstraintName == "addendums_papercut_id_fkey" {
			return papercuts.Addendum{}, fmt.Errorf("append addendum to papercut %d: %w", na.PapercutID, ErrNotFound)
		}
		return papercuts.Addendum{}, fmt.Errorf("insert addendum: %w", err)
	}

	var locked bool
	err = tx.QueryRow(ctx, `SELECT true FROM papercut_search WHERE papercut_id = $1 FOR UPDATE`, a.PapercutID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return papercuts.Addendum{}, fmt.Errorf("papercut %d has no search projection row; run papercuts-mcp reindex", a.PapercutID)
	}
	if err != nil {
		return papercuts.Addendum{}, fmt.Errorf("lock projection: %w", err)
	}

	var update string
	var args []any
	switch a.Kind {
	case papercuts.AddendumNote:
		update = `UPDATE papercut_search s
			SET search_tsv = (SELECT ` + searchTSVSQL("s.current_workaround", "s.current_root_cause") + ` FROM papercuts p WHERE p.id = s.papercut_id)
			WHERE s.papercut_id = $1`
		args = []any{a.PapercutID}
	case papercuts.AddendumWorkaround:
		// current_workaround is the body of the highest-id workaround, as
		// reindex derives it, rather than this addendum's body: ids are
		// assigned before the projection lock, so without the caller's
		// metadata lock a lower id could commit last. SET expressions see the
		// old row, so search_tsv is built from w.body.
		update = `UPDATE papercut_search s
			SET current_workaround = w.body,
			    embedding_version = s.embedding_version + 1,
			    search_tsv = (SELECT ` + searchTSVSQL("w.body", "s.current_root_cause") + ` FROM papercuts p WHERE p.id = s.papercut_id)
			FROM (SELECT a.body FROM addendums a
			      WHERE a.papercut_id = $1 AND a.kind = 'workaround'
			      ORDER BY a.id DESC LIMIT 1) w
			WHERE s.papercut_id = $1`
		args = []any{a.PapercutID}
	case papercuts.AddendumRootCause:
		// As for a workaround: the highest-id root_cause body, which may be
		// one written before a down and re-up of migration 0003.
		update = `UPDATE papercut_search s
			SET current_root_cause = r.body,
			    embedding_version = s.embedding_version + 1,
			    search_tsv = (SELECT ` + searchTSVSQL("s.current_workaround", "r.body") + ` FROM papercuts p WHERE p.id = s.papercut_id)
			FROM (SELECT a.body FROM addendums a
			      WHERE a.papercut_id = $1 AND a.kind = 'root_cause'
			      ORDER BY a.id DESC LIMIT 1) r
			WHERE s.papercut_id = $1`
		args = []any{a.PapercutID}
	case papercuts.AddendumOccurrence:
		update = `UPDATE papercut_search
			SET occurrence_count = occurrence_count + 1,
			    last_seen_at = GREATEST(last_seen_at, $2)
			WHERE papercut_id = $1`
		args = []any{a.PapercutID, a.CreatedAt}
	case papercuts.AddendumStateChange:
		return a, nil
	default:
		// The insert's enum cast has already rejected any other kind.
		return papercuts.Addendum{}, fmt.Errorf("append addendum: unknown kind %q", a.Kind)
	}
	if _, err := tx.Exec(ctx, update, args...); err != nil {
		return papercuts.Addendum{}, fmt.Errorf("update projection: %w", err)
	}
	return a, nil
}

// UpdateMetadata writes every editable column of md (type, severity, active,
// resolution, resolution_note, duplicate_of, resolved_at, and context) to
// the metadata row of md.PapercutID, sets updated_at to now, and returns the
// row as stored. It applies no rule of its own: the caller computes md from
// the row LockMetadata returned. tx must come from WriteTx. It returns
// ErrNotFound when the papercut does not exist.
func (s *Store) UpdateMetadata(ctx context.Context, tx pgx.Tx, md papercuts.Metadata) (papercuts.Metadata, error) {
	var res *string
	if md.Resolution != nil {
		res = new(string(*md.Resolution))
	}
	out, err := scanMetadata(tx.QueryRow(ctx, `
		UPDATE papercut_metadata
		SET severity = $2::text::severity,
		    active = $3,
		    resolution = $4::text::resolution,
		    resolution_note = $5,
		    duplicate_of = $6,
		    resolved_at = $7,
		    context = $8,
		    type = $9::text::papercut_type,
		    updated_at = now()
		WHERE papercut_id = $1
		RETURNING `+metadataColumns,
		md.PapercutID, string(md.Severity), md.Active, res, md.ResolutionNote,
		md.DuplicateOf, md.ResolvedAt, orEmpty(md.Context), string(md.Type)))
	if errors.Is(err, pgx.ErrNoRows) {
		return papercuts.Metadata{}, fmt.Errorf("update metadata of papercut %d: %w", md.PapercutID, ErrNotFound)
	}
	if err != nil {
		return papercuts.Metadata{}, fmt.Errorf("update metadata: %w", err)
	}
	return out, nil
}
