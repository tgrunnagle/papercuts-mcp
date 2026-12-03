package store

import "strings"

// searchTSVSQL returns the SQL expression for a papercut's search_tsv
// (docs/design/mvp.md § 4.6), using the simple configuration (D11): title at
// weight A, description at B, the current workaround at C, and the bodies of
// the papercut's note and workaround addendums, in id order, at D.
//
// The expression reads the report through the alias p (a papercuts row), and
// takes the current workaround as the SQL expression cw. Every write and
// reindex build search_tsv from this one expression, so an incremental write
// and a rebuild produce the same value.
func searchTSVSQL(cw string) string {
	return strings.ReplaceAll(searchTSVTemplate, "{cw}", cw)
}

// searchTSVTemplate is searchTSVSQL's expression with {cw} in place of the
// current workaround.
const searchTSVTemplate = `(
  setweight(to_tsvector('simple', p.title), 'A') ||
  setweight(to_tsvector('simple', p.description), 'B') ||
  setweight(to_tsvector('simple', coalesce({cw}, '')), 'C') ||
  setweight(to_tsvector('simple', coalesce((
    SELECT string_agg(a.body, ' ' ORDER BY a.id)
    FROM addendums a
    WHERE a.papercut_id = p.id AND a.kind IN ('note', 'workaround')
  ), '')), 'D')
)`
