package papercuts

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Store is the persistence the Service writes through. internal/store
// implements it; this package declares it so that internal/store imports
// internal/papercuts for its types and never the reverse.
//
// Every method that takes a pgx.Tx must be given a transaction from WriteTx.
type Store interface {
	// WriteTx runs fn in one write transaction at READ COMMITTED, whose first
	// statement takes the serve lock shared, and commits when fn returns nil.
	// While maintenance holds the serve lock it returns the store's
	// maintenance error without calling fn.
	WriteTx(ctx context.Context, fn func(pgx.Tx) error) error
	// InsertPapercut writes a report's papercuts, papercut_metadata, and
	// papercut_search rows.
	InsertPapercut(ctx context.Context, tx pgx.Tx, np NewPapercut) (Record, error)
	// LockMetadata locks the metadata rows of ids FOR UPDATE, in ascending id
	// order, and returns those that exist, in that order.
	LockMetadata(ctx context.Context, tx pgx.Tx, ids ...int64) ([]Metadata, error)
	// AppendAddendum inserts an addendum and applies its effect on the
	// projection row, which it locks.
	AppendAddendum(ctx context.Context, tx pgx.Tx, na NewAddendum) (Addendum, error)
	// UpdateMetadata writes every editable column of md, sets updated_at to
	// now, and returns the row as stored.
	UpdateMetadata(ctx context.Context, tx pgx.Tx, md Metadata) (Metadata, error)
	// Get reads the papercuts of q.IDs, each with the page of its addendums
	// q selects, newest first, and its addendum counts, and returns the
	// requested ids that do not exist. It returns ErrAddendumNotOwned when
	// q.AddendumBefore names no addendum of the requested papercut.
	Get(ctx context.Context, q GetQuery) (found []Record, missing []int64, err error)
	// DuplicateRoot follows duplicate_of from id to the first papercut that
	// is not a duplicate. found is false when id does not exist.
	DuplicateRoot(ctx context.Context, id int64) (root int64, found bool, err error)
	// DuplicateRootTx is DuplicateRoot inside a write transaction.
	DuplicateRootTx(ctx context.Context, tx pgx.Tx, id int64) (root int64, found bool, err error)
	// LockDuplicateCheck takes the global duplicate-check lock for the rest
	// of tx, waiting for it (docs/design/mvp.md § 7.4).
	LockDuplicateCheck(ctx context.Context, tx pgx.Tx) error
	// ScoreDuplicates scores every papercut of the duplicate check's two
	// pools against q, exactly, and returns one score per candidate in no
	// particular order.
	ScoreDuplicates(ctx context.Context, tx pgx.Tx, q DedupQuery) ([]DedupScore, error)
	// SummariesTx reads the summaries of ids inside tx, in no particular
	// order; ids that do not exist are left out.
	SummariesTx(ctx context.Context, tx pgx.Tx, ids []int64) ([]Summary, error)
}

// DedupQuery is the new report the duplicate check scores its pools against
// (docs/design/mvp.md § 7.4), already redacted and validated.
type DedupQuery struct {
	// Title is the new report's title, for the trigram and full-text
	// signals.
	Title string
	// Embedding is the new report's vector, or nil when it has none; the
	// vector signal is then absent for every candidate.
	Embedding []float32
	// EmbeddingModel is the model that made Embedding. Only candidates whose
	// vector comes from it get a vector score.
	EmbeddingModel string
	// RegressionWindowDays is DEDUP_REGRESSION_WINDOW_DAYS: papercuts
	// resolved as fixed within that many days form the regression pool.
	RegressionWindowDays int
	// StopWords are the lexemes the full-text signal ignores
	// (DedupStopWords).
	StopWords []string
}

// NewPapercut is a report to store. The store writes it as given; the
// service has already redacted and validated it and applied the default type
// and severity.
type NewPapercut struct {
	Title       string
	Description string
	// Workaround is nil when the report gave none.
	Workaround *string
	// Context is the report's context; nil is stored as an empty object.
	Context map[string]any
	// Type is a Type value, or empty to take the column's default.
	Type Type
	// Severity must be a Severity value; the store does not apply the
	// default.
	Severity Severity
	// Embedding is the vector of the report's embedded text (EmbeddedText),
	// or nil when there is none; the row is then stored stale.
	Embedding []float32
	// EmbeddingModel is the model that made Embedding; it is ignored when
	// Embedding is nil.
	EmbeddingModel string
}

// NewAddendum is an addendum to append. The store writes it as given; the
// service has already redacted and validated it and applied the state rules.
type NewAddendum struct {
	PapercutID int64
	Kind       AddendumKind
	// Body is required for note and workaround, optional for occurrence, and
	// nil for state_change; the schema's CHECK enforces the first.
	Body *string
	// Context is the addendum's context; nil is stored as an empty object.
	Context map[string]any
}

// Record is a papercut as the read tools return it: the report, its
// metadata, its projection values, and its addendums.
type Record struct {
	Papercut   Papercut
	Metadata   Metadata
	Projection Projection
	// DuplicateRoot is the papercut reached by following duplicate_of until
	// a papercut that is not a duplicate (docs/design/mvp.md § 4.5). It is
	// nil when this papercut is not a duplicate.
	DuplicateRoot *int64
	// Addendums are newest first, by descending id (docs/design/mvp.md § 4.2).
	// A read returns the page its GetQuery selects; a write returns none.
	Addendums []Addendum
	// AddendumCounts is the papercut's total number of addendums per kind,
	// with every kind present, whatever page Addendums holds. A write
	// leaves it nil.
	AddendumCounts map[AddendumKind]int
	// AddendumsTruncated is true when more addendums of the selected kinds,
	// older than the last one in Addendums, exist than the read returned.
	AddendumsTruncated bool
	// RecordedVersions maps each key found under a versions context key to
	// its recorded version (docs/design/mvp.md § 4.3), read from the report
	// and every occurrence, whatever page Addendums holds. A read sets it,
	// empty when there is none; a write leaves it nil.
	RecordedVersions map[string]RecordedVersion
	// RecordedCommits maps each repo_name to its recorded commit
	// (docs/design/mvp.md § 4.3), read like RecordedVersions.
	RecordedCommits map[string]RecordedCommit
}

// RecordedVersion is the latest version a report or occurrence context
// recorded for one key under versions, and when that context was written.
type RecordedVersion struct {
	Version string
	SeenAt  time.Time
}

// RecordedCommit is the latest commit a report or occurrence context
// recorded for one repo_name, and when that context was written.
type RecordedCommit struct {
	Commit string
	SeenAt time.Time
}
