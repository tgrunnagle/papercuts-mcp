package migrations

import "embed"

//go:embed *.sql
var sqlFiles embed.FS

// Embedded returns the production migration set: the embedded SQL files and
// migration 0002, which takes Options.EmbeddingDimensions.
func Embedded() Source {
	return Source{
		FS: sqlFiles,
		Go: func(o Options) []GoMigration {
			return []GoMigration{embeddingMigration(o.EmbeddingDimensions)}
		},
	}
}
