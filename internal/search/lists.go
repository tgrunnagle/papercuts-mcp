package search

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ListLimit is the most ids one retrieval list returns (docs/design/mvp.md
// § 7.1).
const ListLimit = 50

// DefaultTrigramThreshold is the SEARCH_TRIGRAM_THRESHOLD default.
const DefaultTrigramThreshold = 0.3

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

func collectIDs(rows pgx.Rows, err error) ([]int64, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
