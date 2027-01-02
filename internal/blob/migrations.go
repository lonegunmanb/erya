package blob

import "github.com/lonegunmanb/erya/internal/dbmigrate"

const createBlobsTableSQLiteSQL = `CREATE TABLE IF NOT EXISTS blobs (
	blob_id TEXT PRIMARY KEY,
	space_path TEXT NOT NULL,
	visibility TEXT NOT NULL,
	filename TEXT NOT NULL,
	title TEXT NOT NULL,
	content_type TEXT NOT NULL,
	media_category TEXT NOT NULL,
	size_bytes INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	created_at_ns INTEGER NOT NULL
)`

const createBlobsTablePostgresSQL = `CREATE TABLE IF NOT EXISTS blobs (
	blob_id TEXT PRIMARY KEY,
	space_path TEXT NOT NULL,
	visibility TEXT NOT NULL,
	filename TEXT NOT NULL,
	title TEXT NOT NULL,
	content_type TEXT NOT NULL,
	media_category TEXT NOT NULL,
	size_bytes BIGINT NOT NULL,
	sha256 TEXT NOT NULL,
	created_at_ns BIGINT NOT NULL
)`

// Migrations returns the versioned blob metadata schema migrations.
func Migrations() []dbmigrate.Migration {
	return []dbmigrate.Migration{
		{
			Version:    1,
			Name:       "create_blobs",
			UpSQLite:   []string{createBlobsTableSQLiteSQL},
			UpPostgres: []string{createBlobsTablePostgresSQL},
		},
	}
}
