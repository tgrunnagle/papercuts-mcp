package store

import (
	"context"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// LockDuplicateCheck takes the global duplicate-check advisory lock for the
// rest of tx, waiting until it is free (docs/design/mvp.md § 7.4). Every
// report takes it after the shared serve lock and before any row lock
// (§ 4.5, "Lock order"), so the duplicate check and the insert that follows
// it run one report at a time. tx must come from WriteTx: at READ COMMITTED
// each later statement sees every report committed while this one waited.
func (s *Store) LockDuplicateCheck(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", DuplicateCheckLockKey); err != nil {
		return fmt.Errorf("take the duplicate-check lock: %w", err)
	}
	return nil
}

// scoreDuplicatesSQL scores both pools of the duplicate check exactly
// (docs/design/mvp.md § 7.4). Each pool is selected in a MATERIALIZED CTE
// and every row of it is scored, so the HNSW index is never used and
// approximate search cannot drop a real candidate.
//
// $1 is the new title, $2 the stop words, $3 the regression window in days,
// $4 the new report's vector as a pgvector literal (NULL when it has none),
// and $5 the model that made it.
//
// The full-text query ORs every lexeme of the new title. Each lexeme is
// written as a quoted tsquery operand, with its backslashes and quotes
// escaped, so no lexeme can be read as tsquery syntax. A title with no
// lexeme gives a NULL query, which ranks every candidate 0. The stop words
// are removed only from content, the lexemes the shared-lexeme count
// compares.
const scoreDuplicatesSQL = `
	WITH title_lexemes AS MATERIALIZED (
	  SELECT tsvector_to_array(to_tsvector('simple', $1::text)) AS lexemes
	),
	title_query AS MATERIALIZED (
	  SELECT ARRAY(SELECT l FROM unnest(lexemes) AS l WHERE l <> ALL ($2::text[])) AS content,
	         (SELECT string_agg('''' || replace(replace(l, '\', '\\'), '''', '''''') || '''', ' | ')
	          FROM unnest(lexemes) AS l)::tsquery AS q
	  FROM title_lexemes
	),
	active_pool AS MATERIALIZED (
	  SELECT p.id, p.title, s.search_tsv, s.embedding, s.embedding_model
	  FROM papercuts p
	  JOIN papercut_metadata m ON m.papercut_id = p.id
	  JOIN papercut_search s ON s.papercut_id = p.id
	  WHERE m.active
	),
	regression_pool AS MATERIALIZED (
	  SELECT p.id, p.title, s.search_tsv, s.embedding, s.embedding_model
	  FROM papercuts p
	  JOIN papercut_metadata m ON m.papercut_id = p.id
	  JOIN papercut_search s ON s.papercut_id = p.id
	  WHERE NOT m.active AND m.resolution = 'fixed'
	    AND m.resolved_at > now() - make_interval(days => $3::int)
	),
	pools AS (
	  SELECT 'duplicate' AS kind, a.* FROM active_pool a
	  UNION ALL
	  SELECT 'regression' AS kind, r.* FROM regression_pool r
	)
	SELECT c.kind, c.id,
	       CASE WHEN c.embedding_model = $5::text
	            THEN 1 - (c.embedding <=> $4::text::vector) END,
	       similarity(c.title, $1::text),
	       COALESCE(ts_rank_cd(c.search_tsv, t.q), 0),
	       cardinality(ARRAY(
	         SELECT unnest(tsvector_to_array(c.search_tsv))
	         INTERSECT
	         SELECT unnest(t.content)))
	FROM pools c CROSS JOIN title_query t`

// ScoreDuplicates scores every papercut of the duplicate check's two pools
// against q (docs/design/mvp.md § 7.4) and returns one score per candidate,
// in no particular order:
//
//   - the active pool: every active papercut, Kind MatchDuplicate;
//   - the regression pool: papercuts resolved as fixed within
//     q.RegressionWindowDays, Kind MatchRegression. Other resolutions are
//     never candidates.
//
// The vector score is the cosine similarity to q.Embedding, present only
// when q has a vector and the candidate has one from q.EmbeddingModel. The
// trigram score is similarity() of the whole titles. The full-text score is
// ts_rank_cd of the candidate's search_tsv against q.Title's lexemes
// combined with OR; SharedLexemes counts the lexemes of q.Title, q.StopWords
// removed, that the search_tsv holds. tx should come from WriteTx, after
// LockDuplicateCheck.
func (s *Store) ScoreDuplicates(ctx context.Context, tx pgx.Tx, q papercuts.DedupQuery) ([]papercuts.DedupScore, error) {
	var vector *string
	if q.Embedding != nil {
		vector = new(vectorLiteral(q.Embedding))
	}
	stop := q.StopWords
	if stop == nil {
		stop = []string{}
	}
	rows, err := tx.Query(ctx, scoreDuplicatesSQL, q.Title, stop, q.RegressionWindowDays, vector, q.EmbeddingModel)
	if err != nil {
		return nil, fmt.Errorf("score duplicate candidates: %w", err)
	}
	scores, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (papercuts.DedupScore, error) {
		var (
			sc   papercuts.DedupScore
			kind string
			vec  *float64
		)
		if err := r.Scan(&kind, &sc.ID, &vec, &sc.Trigram, &sc.FullText, &sc.SharedLexemes); err != nil {
			return papercuts.DedupScore{}, err
		}
		sc.Kind = papercuts.MatchKind(kind)
		// An all-zero vector has no direction: pgvector returns NaN for its
		// cosine distance, which is no score at all.
		if vec != nil && !math.IsNaN(*vec) {
			sc.Vector = vec
		}
		return sc, nil
	})
	if err != nil {
		return nil, fmt.Errorf("score duplicate candidates: %w", err)
	}
	return scores, nil
}

// summaryColumns are the columns SummariesTx scans, over summaryFrom, in its
// scan order. They mirror summaryColumns in internal/search/engine.go, so a
// candidate has the same summary fields search returns; change both
// together. root_cause is the projection's current_root_cause. repo_name is
// read only when it is a string; fix_pr_url only while the papercut is active
// and its metadata context's github.pr_url is a string matching
// papercuts.FixPRURLPattern.
const summaryColumns = `p.id, p.title, m.type::text, m.severity::text, m.active, m.resolution::text, m.resolved_at,
	m.duplicate_of, s.current_workaround, s.current_root_cause, s.occurrence_count, s.last_seen_at, p.created_at,
	CASE WHEN jsonb_typeof(p.context->'repo_name') = 'string' THEN p.context->>'repo_name' END,
	CASE WHEN m.active AND jsonb_typeof(m.context->'github'->'pr_url') = 'string'
		AND m.context->'github'->>'pr_url' ~ '` + papercuts.FixPRURLPattern + `'
		THEN m.context->'github'->>'pr_url' END`

const summaryFrom = `papercuts p
	JOIN papercut_metadata m ON m.papercut_id = p.id
	JOIN papercut_search s ON s.papercut_id = p.id`

// SummariesTx reads the summaries of ids inside tx, with the full current
// workaround, in no particular order. Ids that do not exist are left out.
func (s *Store) SummariesTx(ctx context.Context, tx pgx.Tx, ids []int64) ([]papercuts.Summary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT `+summaryColumns+` FROM `+summaryFrom+` WHERE p.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read summaries: %w", err)
	}
	sums, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (papercuts.Summary, error) {
		var (
			sm         papercuts.Summary
			typ        string
			severity   string
			resolution *string
		)
		if err := r.Scan(&sm.ID, &sm.Title, &typ, &severity, &sm.Active, &resolution, &sm.ResolvedAt,
			&sm.DuplicateOf, &sm.CurrentWorkaround, &sm.RootCause, &sm.OccurrenceCount, &sm.LastSeenAt, &sm.CreatedAt, &sm.RepoName, &sm.FixPRURL); err != nil {
			return papercuts.Summary{}, err
		}
		sm.Type, sm.Severity = papercuts.Type(typ), papercuts.Severity(severity)
		sm.Resolution = toResolution(resolution)
		return sm, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read summaries: %w", err)
	}
	return sums, nil
}
