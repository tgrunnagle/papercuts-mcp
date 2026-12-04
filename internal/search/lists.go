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

func collectIDs(rows pgx.Rows, err error) ([]int64, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
