package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// NewPapercut is a report to store (papercuts.NewPapercut). The store writes
// it as given; the caller has already validated and redacted it.
type NewPapercut = papercuts.NewPapercut

// Record is a papercut as the read tools return it (papercuts.Record): the
// report, its metadata, its projection values, its duplicate root, and its
// addendums, newest first.
type Record = papercuts.Record

// Store implements the service's persistence interface.
var _ papercuts.Store = (*Store)(nil)

// MaxGetIDs is the most ids one Get accepts.
const MaxGetIDs = 20

// Create stores a report: its papercuts, papercut_metadata, and
// papercut_search rows, in one write transaction. The projection row has
// embedding_version 1; it is embedded (embedded_version 1, with
// np.Embedding and np.EmbeddingModel) when np.Embedding is set, and stale
// (embedded_version NULL) otherwise. It returns the stored record, which has
// no addendums.
func (s *Store) Create(ctx context.Context, np NewPapercut) (Record, error) {
	var rec Record
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		var err error
		rec, err = s.InsertPapercut(ctx, tx, np)
		return err
	})
	if err != nil {
		return Record{}, err
	}
	return rec, nil
}

// InsertPapercut is Create inside the caller's write transaction: it writes
// the report's three rows and returns the stored record. tx must come from
// WriteTx. The service uses it so that a step it runs before the insert
// shares the insert's transaction.
func (s *Store) InsertPapercut(ctx context.Context, tx pgx.Tx, np NewPapercut) (Record, error) {
	pc := papercuts.Papercut{
		Title:       np.Title,
		Description: np.Description,
		Workaround:  np.Workaround,
		Context:     orEmpty(np.Context),
	}
	err := tx.QueryRow(ctx, `
		INSERT INTO papercuts (title, description, workaround, context)
		VALUES ($1, $2, $3, $4)
		RETURNING id, created_at`,
		pc.Title, pc.Description, pc.Workaround, pc.Context,
	).Scan(&pc.ID, &pc.CreatedAt)
	if err != nil {
		return Record{}, fmt.Errorf("insert papercut: %w", err)
	}

	md, err := scanMetadata(tx.QueryRow(ctx, `
		INSERT INTO papercut_metadata (papercut_id, severity)
		VALUES ($1, $2::text::severity)
		RETURNING `+metadataColumns,
		pc.ID, string(np.Severity)))
	if err != nil {
		return Record{}, fmt.Errorf("insert metadata: %w", err)
	}

	// With a vector the row starts embedded (embedded_version 1); without
	// one, stale (docs/design/mvp.md § 6.3).
	var vec, model *string
	if np.Embedding != nil {
		vec, model = new(vectorLiteral(np.Embedding)), &np.EmbeddingModel
	}
	var pr papercuts.Projection
	err = tx.QueryRow(ctx, `
		INSERT INTO papercut_search
		  (papercut_id, current_workaround, occurrence_count, last_seen_at, search_tsv,
		   embedding_version, embedded_version, embedding, embedding_model)
		SELECT p.id, p.workaround, 1, p.created_at, `+searchTSVSQL("p.workaround")+`,
		       1, CASE WHEN $2::text IS NULL THEN NULL ELSE 1 END, $2::text::vector, $3
		FROM papercuts p
		WHERE p.id = $1
		RETURNING current_workaround, occurrence_count, last_seen_at`,
		pc.ID, vec, model,
	).Scan(&pr.CurrentWorkaround, &pr.OccurrenceCount, &pr.LastSeenAt)
	if err != nil {
		return Record{}, fmt.Errorf("insert projection: %w", err)
	}
	return Record{Papercut: pc, Metadata: md, Projection: pr}, nil
}

// Get reads 1 to MaxGetIDs papercuts by id. It returns the papercuts found,
// in the order their ids were first requested, and the requested ids that do
// not exist; a missing id is not an error. Each record has all of its
// addendums, newest first.
//
// Get takes no lock, so it succeeds while maintenance holds the serve key.
// It reads in one REPEATABLE READ, read-only transaction, so a record and its
// addendums come from the same snapshot.
func (s *Store) Get(ctx context.Context, ids []int64) (found []Record, missing []int64, err error) {
	if len(ids) < 1 || len(ids) > MaxGetIDs {
		return nil, nil, fmt.Errorf("get: want 1 to %d ids, got %d", MaxGetIDs, len(ids))
	}
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			var err error
			found, missing, err = getTx(ctx, tx, ids)
			return err
		})
	if err != nil {
		return nil, nil, err
	}
	return found, missing, nil
}

func getTx(ctx context.Context, tx pgx.Tx, ids []int64) ([]Record, []int64, error) {
	rows, err := tx.Query(ctx, `
		SELECT p.id, p.title, p.description, p.workaround, p.context, p.created_at,
		       `+metadataColumnsOf("m")+`,
		       s.papercut_id IS NOT NULL, s.current_workaround, coalesce(s.occurrence_count, 0), coalesce(s.last_seen_at, p.created_at)
		FROM papercuts p
		JOIN papercut_metadata m ON m.papercut_id = p.id
		LEFT JOIN papercut_search s ON s.papercut_id = p.id
		WHERE p.id = ANY($1)`, ids)
	if err != nil {
		return nil, nil, err
	}
	byID := map[int64]*Record{}
	for rows.Next() {
		var r Record
		var hasProjection bool
		pc, md, pr := &r.Papercut, &r.Metadata, &r.Projection
		var sev string
		var res *string
		if err := rows.Scan(&pc.ID, &pc.Title, &pc.Description, &pc.Workaround, &pc.Context, &pc.CreatedAt,
			&md.PapercutID, &sev, &md.Active, &res, &md.ResolutionNote, &md.DuplicateOf, &md.ResolvedAt, &md.Context, &md.UpdatedAt,
			&hasProjection, &pr.CurrentWorkaround, &pr.OccurrenceCount, &pr.LastSeenAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if !hasProjection {
			rows.Close()
			return nil, nil, fmt.Errorf("papercut %d has no search projection row; run papercuts-mcp reindex", pc.ID)
		}
		md.Severity, md.Resolution = papercuts.Severity(sev), toResolution(res)
		byID[pc.ID] = &r
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	if len(byID) > 0 {
		rows, err = tx.Query(ctx, `
			SELECT `+addendumColumns+`
			FROM addendums
			WHERE papercut_id = ANY($1)
			ORDER BY papercut_id, id DESC`, ids)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			a, err := scanAddendum(rows)
			if err != nil {
				rows.Close()
				return nil, nil, err
			}
			r, ok := byID[a.PapercutID]
			if !ok {
				rows.Close()
				return nil, nil, fmt.Errorf("papercut %d has no metadata row", a.PapercutID)
			}
			r.Addendums = append(r.Addendums, a)
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}

	for _, r := range byID {
		if r.Metadata.DuplicateOf == nil {
			continue
		}
		root, ok, err := duplicateRoot(ctx, tx, r.Papercut.ID)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			r.DuplicateRoot = &root
		}
	}

	var found []Record
	var missing []int64
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if r, ok := byID[id]; ok {
			found = append(found, *r)
		} else {
			missing = append(missing, id)
		}
	}
	return found, missing, nil
}

// metadataCols are the papercut_metadata columns, in the order scanMetadata
// reads them.
var metadataCols = []string{"papercut_id", "severity::text", "active", "resolution::text", "resolution_note",
	"duplicate_of", "resolved_at", "context", "updated_at"}

// metadataColumns is the column list that scanMetadata reads.
var metadataColumns = strings.Join(metadataCols, ", ")

// metadataColumnsOf is metadataColumns qualified with a table alias.
func metadataColumnsOf(alias string) string {
	return alias + "." + strings.Join(metadataCols, ", "+alias+".")
}

func scanMetadata(row pgx.Row) (papercuts.Metadata, error) {
	var md papercuts.Metadata
	var sev string
	var res *string
	if err := row.Scan(&md.PapercutID, &sev, &md.Active, &res, &md.ResolutionNote,
		&md.DuplicateOf, &md.ResolvedAt, &md.Context, &md.UpdatedAt); err != nil {
		return papercuts.Metadata{}, err
	}
	md.Severity, md.Resolution = papercuts.Severity(sev), toResolution(res)
	return md, nil
}

// addendumColumns is the addendums column list that scanAddendum reads.
const addendumColumns = `id, papercut_id, kind::text, body, context, created_at`

func scanAddendum(row pgx.Row) (papercuts.Addendum, error) {
	var a papercuts.Addendum
	var kind string
	if err := row.Scan(&a.ID, &a.PapercutID, &kind, &a.Body, &a.Context, &a.CreatedAt); err != nil {
		return papercuts.Addendum{}, err
	}
	a.Kind = papercuts.AddendumKind(kind)
	return a, nil
}

func toResolution(s *string) *papercuts.Resolution {
	if s == nil {
		return nil
	}
	r := papercuts.Resolution(*s)
	return &r
}

// orEmpty stores an omitted context as an empty object: the context columns
// are NOT NULL.
func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
