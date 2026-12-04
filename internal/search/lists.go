package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ListLimit is the most ids one retrieval list returns (docs/design/mvp.md
// § 7.1).
const ListLimit = 50

// Lists runs the three retrieval lists of docs/design/mvp.md § 7.1 over a
// pool. Each list applies a Filter in SQL and returns up to ListLimit
// papercut ids in rank order.
type Lists struct {
	pool *pgxpool.Pool
	// trigramThreshold is SEARCH_TRIGRAM_THRESHOLD, formatted for set_config.
	trigramThreshold string
}

// New returns Lists over pool. trigramThreshold is SEARCH_TRIGRAM_THRESHOLD,
// from 0 to 1; the caller reads it from the configuration.
func New(pool *pgxpool.Pool, trigramThreshold float64) (*Lists, error) {
	if math.IsNaN(trigramThreshold) || trigramThreshold < 0 || trigramThreshold > 1 {
		return nil, fmt.Errorf("search: trigram threshold must be from 0 to 1, got %v", trigramThreshold)
	}
	return &Lists{pool: pool, trigramThreshold: strconv.FormatFloat(trigramThreshold, 'g', -1, 64)}, nil
}

// limitClause ends every list's query.
var limitClause = " LIMIT " + strconv.Itoa(ListLimit)

// FullText returns the ids of the papercuts whose search_tsv matches query,
// ranked by ts_rank_cd (docs/design/mvp.md § 7.1 item 1). The query is read
// by websearch_to_tsquery with the simple configuration (§ 2 D11), after
// StripNegation. A query with no lexemes, such as "!!!", matches nothing.
func (l *Lists) FullText(ctx context.Context, query string, f Filter) ([]int64, error) {
	var a args
	q := a.add(StripNegation(query))
	where, err := f.where(&a)
	if err != nil {
		return nil, err
	}
	sql := `SELECT p.id
		FROM ` + fromClause + `,
		     websearch_to_tsquery('simple', ` + q + `::text) q
		WHERE s.search_tsv @@ q AND ` + where + `
		ORDER BY ts_rank_cd(s.search_tsv, q) DESC, p.id DESC` + limitClause
	ids, err := collectIDs(l.pool.Query(ctx, sql, a...))
	if err != nil {
		return nil, fmt.Errorf("search full-text list: %w", err)
	}
	return ids, nil
}

// Trigram returns the ids of the papercuts whose title has a part that is
// word-similar to query, ranked by word_similarity (docs/design/mvp.md § 7.1
// item 2). It runs in its own transaction, which first sets
// pg_trgm.word_similarity_threshold to the configured threshold with
// set_config(…, true): SET LOCAL takes no bind parameters, and set_config
// with is_local has the same transaction scope, so the setting never stays
// on a pooled connection.
func (l *Lists) Trigram(ctx context.Context, query string, f Filter) ([]int64, error) {
	var a args
	q := a.add(query) + "::text"
	where, err := f.where(&a)
	if err != nil {
		return nil, err
	}
	sql := `SELECT p.id
		FROM ` + fromClause + `
		WHERE ` + q + ` <% p.title AND ` + where + `
		ORDER BY word_similarity(` + q + `, p.title) DESC, p.id DESC` + limitClause
	var ids []int64
	err = pgx.BeginTxFunc(ctx, l.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('pg_trgm.word_similarity_threshold', $1, true)",
			l.trigramThreshold); err != nil {
			return err
		}
		var err error
		ids, err = collectIDs(tx.Query(ctx, sql, a...))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("search trigram list: %w", err)
	}
	return ids, nil
}

// VectorHit is one vector list result: a papercut id and the cosine distance
// of its embedding from the query vector.
type VectorHit struct {
	ID       int64
	Distance float64
}

// iterativeScanSettings let an HNSW scan keep going past ef_search
// candidates when the filter rejects them (docs/design/mvp.md § 7.1 item 3).
// Every vector query is filtered, by model and state at least, so they are
// applied on every call.
var iterativeScanSettings = []string{
	"SET LOCAL hnsw.iterative_scan = relaxed_order",
	"SET LOCAL hnsw.ef_search = 100",
}

// Vector returns the papercuts nearest to vec by cosine distance
// (docs/design/mvp.md § 7.1 item 3), nearest first, with id descending
// breaking ties. Only rows embedded by model, the configured model, take
// part: vectors from different models are never compared (§ 6.4). A stale
// row that still holds a vector from model takes part with that vector.
//
// dims is the configured dimension (EMBEDDING_DIMENSIONS). A vec of any
// other length is an error before any SQL runs: pgvector reports a
// dimension mismatch only when it compares a row, so on an empty or fully
// filtered table the query would otherwise return nothing and no error.
//
// It runs in its own transaction with the iterative-scan settings applied by
// SET LOCAL, so they never stay on a pooled connection.
func (l *Lists) Vector(ctx context.Context, vec []float32, model string, dims int, f Filter) ([]VectorHit, error) {
	sql, a, err := vectorQuery(vec, model, dims, f)
	if err != nil {
		return nil, err
	}
	var hits []VectorHit
	err = pgx.BeginTxFunc(ctx, l.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		hits, err = vectorTx(ctx, tx, sql, a)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("search vector list: %w", err)
	}
	return hits, nil
}

// vectorQuery checks the vector list's inputs and returns its SQL and
// arguments.
func vectorQuery(vec []float32, model string, dims int, f Filter) (string, args, error) {
	if dims < 1 {
		return "", nil, fmt.Errorf("search vector list: configured dimension must be positive, got %d", dims)
	}
	if len(vec) != dims {
		return "", nil, fmt.Errorf("search vector list: query vector has %d dimensions, want the configured %d (EMBEDDING_DIMENSIONS)",
			len(vec), dims)
	}
	if !slices.ContainsFunc(vec, func(x float32) bool { return x != 0 }) {
		// Cosine distance from a zero vector is 0/0: pgvector returns NaN,
		// which has no place in a distance order.
		return "", nil, errors.New("search vector list: query vector has zero norm")
	}
	if model == "" {
		return "", nil, errors.New("search vector list: no embedding model configured")
	}
	var a args
	qv := a.add(vectorLiteral(vec)) + "::text::vector"
	m := a.add(model)
	where, err := f.where(&a)
	if err != nil {
		return "", nil, err
	}
	// The ORDER BY is the bare distance, so the HNSW index can serve it; the
	// tie-break on id is applied in Go.
	sql := `SELECT p.id, s.embedding <=> ` + qv + `
		FROM ` + fromClause + `
		WHERE s.embedding IS NOT NULL AND s.embedding_model = ` + m + ` AND ` + where + `
		ORDER BY s.embedding <=> ` + qv + limitClause
	return sql, a, nil
}

// vectorTx runs the vector list's query in tx after applying the
// iterative-scan settings, and returns its rows re-sorted by distance:
// relaxed order can return them slightly out of order.
func vectorTx(ctx context.Context, tx pgx.Tx, sql string, a args) ([]VectorHit, error) {
	for _, s := range iterativeScanSettings {
		if _, err := tx.Exec(ctx, s); err != nil {
			return nil, err
		}
	}
	hits, err := collectHits(tx.Query(ctx, sql, a...))
	if err != nil {
		return nil, err
	}
	sortHits(hits)
	return hits, nil
}

// sortHits orders hits by distance ascending, then id descending.
func sortHits(hits []VectorHit) {
	slices.SortFunc(hits, func(x, y VectorHit) int {
		return cmp.Or(cmp.Compare(x.Distance, y.Distance), cmp.Compare(y.ID, x.ID))
	})
}

// collectIDs reads the id column of a Query result. It takes Query's error
// too, so a call can wrap Query directly.
func collectIDs(rows pgx.Rows, err error) ([]int64, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// collectHits reads the id and distance columns of a vector list Query
// result. It takes Query's error too, so a call can wrap Query directly.
func collectHits(rows pgx.Rows, err error) ([]VectorHit, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (VectorHit, error) {
		var h VectorHit
		err := r.Scan(&h.ID, &h.Distance)
		return h, err
	})
}

// vectorLiteral formats v as a pgvector text literal, such as [0.5,-1].
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 12)
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
