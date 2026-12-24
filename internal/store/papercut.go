package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
const MaxGetIDs = papercuts.MaxGetIDs

// GetQuery selects the papercuts and the page of addendums Get reads
// (papercuts.GetQuery).
type GetQuery = papercuts.GetQuery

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

	typeValue, args := "DEFAULT", []any{pc.ID, string(np.Severity)}
	if np.Type != "" {
		typeValue, args = "$3::text::papercut_type", append(args, string(np.Type))
	}
	md, err := scanMetadata(tx.QueryRow(ctx, `
		INSERT INTO papercut_metadata (papercut_id, severity, type)
		VALUES ($1, $2::text::severity, `+typeValue+`)
		RETURNING `+metadataColumns, args...))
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
		SELECT p.id, p.workaround, 1, p.created_at, `+searchTSVSQL("p.workaround", "NULL")+`,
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
// not exist; a missing id is not an error.
//
// Each record has the page of its addendums q selects, newest first by id
// (docs/design/mvp.md § 4.2): at most q.AddendumLimit of the kinds in
// q.AddendumKinds (every kind when it is empty), older than
// q.AddendumBefore when that is set. AddendumsTruncated says whether more
// such addendums exist, and AddendumCounts holds the total per kind,
// whatever the page. q.AddendumBefore needs exactly one id, and must name an
// addendum of that papercut when it exists, or Get returns
// papercuts.ErrAddendumNotOwned.
//
// RecordedVersions and RecordedCommits (docs/design/mvp.md § 4.3) are read
// from the report and every occurrence, whatever the page.
//
// Get takes no lock, so it succeeds while maintenance holds the serve key.
// It reads in one REPEATABLE READ, read-only transaction, so a record, its
// addendums, its counts, and its recorded versions and commits come from the
// same snapshot.
func (s *Store) Get(ctx context.Context, q GetQuery) (found []Record, missing []int64, err error) {
	if len(q.IDs) < 1 || len(q.IDs) > MaxGetIDs {
		return nil, nil, fmt.Errorf("get: want 1 to %d ids, got %d", MaxGetIDs, len(q.IDs))
	}
	if q.AddendumLimit < 0 {
		return nil, nil, fmt.Errorf("get: addendum limit must not be negative, got %d", q.AddendumLimit)
	}
	if q.AddendumBefore != nil && len(q.IDs) != 1 {
		return nil, nil, fmt.Errorf("get: addendum_before needs exactly one id, got %d", len(q.IDs))
	}
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			var err error
			found, missing, err = getTx(ctx, tx, q)
			return err
		})
	if err != nil {
		return nil, nil, err
	}
	return found, missing, nil
}

func getTx(ctx context.Context, tx pgx.Tx, q GetQuery) ([]Record, []int64, error) {
	ids := q.IDs
	rows, err := tx.Query(ctx, `
		SELECT p.id, p.title, p.description, p.workaround, p.context, p.created_at,
		       `+metadataColumnsOf("m")+`,
		       s.papercut_id IS NOT NULL, s.current_workaround, s.current_root_cause,
		       coalesce(s.occurrence_count, 0), coalesce(s.last_seen_at, p.created_at)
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
		var typ, sev string
		var res *string
		if err := rows.Scan(&pc.ID, &pc.Title, &pc.Description, &pc.Workaround, &pc.Context, &pc.CreatedAt,
			&md.PapercutID, &typ, &sev, &md.Active, &res, &md.ResolutionNote, &md.DuplicateOf, &md.ResolvedAt, &md.Context, &md.UpdatedAt,
			&hasProjection, &pr.CurrentWorkaround, &pr.CurrentRootCause, &pr.OccurrenceCount, &pr.LastSeenAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if !hasProjection {
			rows.Close()
			return nil, nil, fmt.Errorf("papercut %d has no search projection row; run papercuts-mcp reindex", pc.ID)
		}
		md.Type, md.Severity, md.Resolution = papercuts.Type(typ), papercuts.Severity(sev), toResolution(res)
		r.AddendumCounts = map[papercuts.AddendumKind]int{}
		for _, k := range papercuts.AddendumKinds {
			r.AddendumCounts[k] = 0
		}
		r.RecordedVersions = map[string]papercuts.RecordedVersion{}
		r.RecordedCommits = map[string]papercuts.RecordedCommit{}
		byID[pc.ID] = &r
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	if len(byID) > 0 {
		if q.AddendumBefore != nil {
			if err := checkAddendumOwner(ctx, tx, *q.AddendumBefore, ids[0]); err != nil {
				return nil, nil, err
			}
		}
		if err := readAddendums(ctx, tx, q, byID); err != nil {
			return nil, nil, err
		}
		if err := countAddendums(ctx, tx, ids, byID); err != nil {
			return nil, nil, err
		}
		if err := readRecorded(ctx, tx, ids, byID); err != nil {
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

// checkAddendumOwner returns papercuts.ErrAddendumNotOwned unless addendum
// id belongs to papercut owner.
func checkAddendumOwner(ctx context.Context, tx pgx.Tx, id, owner int64) error {
	var got int64
	err := tx.QueryRow(ctx, `SELECT papercut_id FROM addendums WHERE id = $1`, id).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && got != owner) {
		return papercuts.ErrAddendumNotOwned
	}
	return err
}

// readAddendums reads each papercut's page of addendums: at most
// q.AddendumLimit per papercut, newest first by id, of q.AddendumKinds, below
// q.AddendumBefore. It reads one more row per papercut than the limit to
// learn whether the page is truncated; with a limit of 0 that row is the
// only one read.
func readAddendums(ctx context.Context, tx pgx.Tx, q GetQuery, byID map[int64]*Record) error {
	var kinds []string
	for _, k := range q.AddendumKinds {
		kinds = append(kinds, string(k))
	}
	rows, err := tx.Query(ctx, `
		SELECT `+addendumColumns+`
		FROM (
		  SELECT a.*, row_number() OVER (PARTITION BY a.papercut_id ORDER BY a.id DESC) AS rn
		  FROM addendums a
		  WHERE a.papercut_id = ANY($1)
		    AND ($2::text[] IS NULL OR a.kind::text = ANY($2::text[]))
		    AND ($3::bigint IS NULL OR a.id < $3)
		) page
		WHERE rn <= $4
		ORDER BY papercut_id, id DESC`, q.IDs, kinds, q.AddendumBefore, q.AddendumLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAddendum(rows)
		if err != nil {
			return err
		}
		r, ok := byID[a.PapercutID]
		if !ok {
			return fmt.Errorf("papercut %d has no metadata row", a.PapercutID)
		}
		if len(r.Addendums) == q.AddendumLimit {
			r.AddendumsTruncated = true
			continue
		}
		r.Addendums = append(r.Addendums, a)
	}
	return rows.Err()
}

// countAddendums sets each papercut's AddendumCounts to its total number of
// addendums per kind.
func countAddendums(ctx context.Context, tx pgx.Tx, ids []int64, byID map[int64]*Record) error {
	rows, err := tx.Query(ctx, `
		SELECT papercut_id, kind::text, count(*)
		FROM addendums
		WHERE papercut_id = ANY($1)
		GROUP BY papercut_id, kind`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind string
		var n int
		if err := rows.Scan(&id, &kind, &n); err != nil {
			return err
		}
		if r, ok := byID[id]; ok {
			r.AddendumCounts[papercuts.AddendumKind(kind)] = n
		}
	}
	return rows.Err()
}

// readRecorded sets each papercut's RecordedVersions and RecordedCommits
// (docs/design/mvp.md § 4.3) in one query. Only the report context and
// occurrence contexts count, ordered by addendum id with the report first;
// for each versions key holding a string, and for each repo_name holding a
// string beside a commit matching papercuts.CommitPattern, the latest
// context wins.
func readRecorded(ctx context.Context, tx pgx.Tx, ids []int64, byID map[int64]*Record) error {
	rows, err := tx.Query(ctx, `
		WITH c AS (
		  SELECT p.id AS papercut_id, p.context, p.created_at, 0::bigint AS ord
		  FROM papercuts p
		  WHERE p.id = ANY($1)
		  UNION ALL
		  SELECT a.papercut_id, a.context, a.created_at, a.id
		  FROM addendums a
		  WHERE a.papercut_id = ANY($1) AND a.kind = 'occurrence'
		)
		SELECT * FROM (
		  SELECT DISTINCT ON (c.papercut_id, v.key) false, c.papercut_id, v.key, v.value #>> '{}', c.created_at
		  FROM c
		  CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(c.context->'versions') = 'object'
		                                     THEN c.context->'versions' ELSE '{}'::jsonb END) v
		  WHERE jsonb_typeof(v.value) = 'string'
		  ORDER BY c.papercut_id, v.key, c.ord DESC
		) versions
		UNION ALL
		SELECT * FROM (
		  SELECT DISTINCT ON (c.papercut_id, c.context->>'repo_name') true, c.papercut_id, c.context->>'repo_name',
		         c.context->>'commit', c.created_at
		  FROM c
		  WHERE jsonb_typeof(c.context->'repo_name') = 'string'
		    AND jsonb_typeof(c.context->'commit') = 'string'
		    AND c.context->>'commit' ~ '`+papercuts.CommitPattern+`'
		  ORDER BY c.papercut_id, c.context->>'repo_name', c.ord DESC
		) commits`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var isCommit bool
		var id int64
		var key, value string
		var seenAt time.Time
		if err := rows.Scan(&isCommit, &id, &key, &value, &seenAt); err != nil {
			return err
		}
		r, ok := byID[id]
		if !ok {
			continue
		}
		if isCommit {
			r.RecordedCommits[key] = papercuts.RecordedCommit{Commit: value, SeenAt: seenAt}
		} else {
			r.RecordedVersions[key] = papercuts.RecordedVersion{Version: value, SeenAt: seenAt}
		}
	}
	return rows.Err()
}

// metadataCols are the papercut_metadata columns, in the order scanMetadata
// reads them.
var metadataCols = []string{"papercut_id", "type::text", "severity::text", "active", "resolution::text", "resolution_note",
	"duplicate_of", "resolved_at", "context", "updated_at"}

// metadataColumns is the column list that scanMetadata reads.
var metadataColumns = strings.Join(metadataCols, ", ")

// metadataColumnsOf is metadataColumns qualified with a table alias.
func metadataColumnsOf(alias string) string {
	return alias + "." + strings.Join(metadataCols, ", "+alias+".")
}

func scanMetadata(row pgx.Row) (papercuts.Metadata, error) {
	var md papercuts.Metadata
	var typ, sev string
	var res *string
	if err := row.Scan(&md.PapercutID, &typ, &sev, &md.Active, &res, &md.ResolutionNote,
		&md.DuplicateOf, &md.ResolvedAt, &md.Context, &md.UpdatedAt); err != nil {
		return papercuts.Metadata{}, err
	}
	md.Type, md.Severity, md.Resolution = papercuts.Type(typ), papercuts.Severity(sev), toResolution(res)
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
