package search

import "github.com/lonegunmanb/erya/internal/dbmigrate"

const createSearchDocumentsPostgresSQL = `CREATE TABLE IF NOT EXISTS search_documents (
	doc_id TEXT PRIMARY KEY,
	space_path TEXT NOT NULL,
	kind TEXT NOT NULL,
	entity_id TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL,
	body TEXT NOT NULL,
	stemmed_text TEXT NOT NULL DEFAULT '',
	rev_id BIGINT NOT NULL DEFAULT 0,
	updated_cursor BIGINT NOT NULL DEFAULT 0,
	search_tsv TSVECTOR GENERATED ALWAYS AS (to_tsvector('simple', stemmed_text)) STORED
)`

const createSearchDocumentsTSVIndexPostgresSQL = `CREATE INDEX IF NOT EXISTS idx_search_documents_tsv
	ON search_documents USING GIN (search_tsv)`

const createSearchDocumentsSpaceKindIndexPostgresSQL = `CREATE INDEX IF NOT EXISTS idx_search_documents_space_kind
	ON search_documents (space_path, kind)`

const createProjectionCheckpointPostgresSQL = `CREATE TABLE IF NOT EXISTS projection_checkpoint (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	journal_epoch BIGINT NOT NULL,
	last_cursor BIGINT NOT NULL
)`

// Migrations returns the versioned search projection schema migrations.
func Migrations() []dbmigrate.Migration {
	return []dbmigrate.Migration{
		{
			Version:  1,
			Name:     "create_search_projection",
			UpSQLite: schemaStatements,
			UpPostgres: []string{
				createSearchDocumentsPostgresSQL,
				createSearchDocumentsTSVIndexPostgresSQL,
				createSearchDocumentsSpaceKindIndexPostgresSQL,
				createProjectionCheckpointPostgresSQL,
			},
		},
	}
}
