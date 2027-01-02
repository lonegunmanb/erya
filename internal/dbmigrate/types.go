// Package dbmigrate implements erya's versioned, dialect-aware database
// migration engine for SQLite and PostgreSQL backends.
package dbmigrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"strconv"

	"github.com/lonegunmanb/erya/internal/pgutil"
)

// Component identifies a storage component tracked independently inside the
// shared erya_schema_migrations table.
type Component string

const (
	ComponentBlob   Component = "blob"
	ComponentCollab Component = "collab"
	ComponentSearch Component = "search"
)

// Migration describes a single forward-only schema version. Versions must be
// contiguous starting at 1. UpSQLite and UpPostgres hold the statements for
// the corresponding active dialect; UpFunc is an optional transactional hook
// for idempotent legacy adoption.
type Migration struct {
	Version    int
	Name       string
	UpSQLite   []string
	UpPostgres []string
	UpFunc     func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error
}

// MigrationStatus is the read-only view of a component's schema state.
type MigrationStatus struct {
	Component       Component
	Initialized     bool
	CurrentVersion  int
	TargetVersion   int
	PendingVersions []int
	AheadOfBinary   bool
}

// MigrateOptions configures a Migrate invocation.
type MigrateOptions struct {
	DryRun bool
}

// MigrateReport describes the outcome of a Migrate invocation.
type MigrateReport struct {
	Component       Component
	PreviousVersion int
	CurrentVersion  int
	TargetVersion   int
	AppliedVersions []int
	PendingVersions []int
	Upgraded        bool
	DryRun          bool
}

var (
	// ErrInvalidMigration reports a malformed migration definition.
	ErrInvalidMigration = errors.New("dbmigrate: invalid migration definition")
	// ErrSchemaNotInitialized reports that a component has no applied migrations.
	ErrSchemaNotInitialized = errors.New("dbmigrate: schema is not initialized")
	// ErrSchemaUpgradeRequired reports that the database lags the binary target.
	ErrSchemaUpgradeRequired = errors.New("dbmigrate: schema upgrade required")
	// ErrSchemaVersionAhead reports that the database is newer than the binary.
	ErrSchemaVersionAhead = errors.New("dbmigrate: schema version is ahead of binary")
	// ErrMigrationChecksumMismatch reports drift in an already-applied migration.
	ErrMigrationChecksumMismatch = errors.New("dbmigrate: migration checksum mismatch")
)

// Checksum returns the dialect-isolated, length-prefixed SHA-256 digest of the
// migration's version, name, active-dialect SQL statements, and UpFunc
// presence. Statements for the inactive dialect are deliberately excluded so
// dialect-specific DDL edits never invalidate databases migrated by the other
// backend. Every field is length-prefixed so concatenation boundaries cannot
// collide.
func (m Migration) Checksum(dialect pgutil.Dialect) string {
	digest := sha256.New()
	writeChecksumField(digest, []byte(strconv.Itoa(m.Version)))
	writeChecksumField(digest, []byte(m.Name))
	statements := m.statementsFor(dialect)
	writeChecksumField(digest, uint64Bytes(uint64(len(statements))))
	for _, statement := range statements {
		writeChecksumField(digest, []byte(statement))
	}
	var upFuncMarker byte
	if m.UpFunc != nil {
		upFuncMarker = 1
	}
	writeChecksumField(digest, []byte{upFuncMarker})
	return hex.EncodeToString(digest.Sum(nil))
}

func (m Migration) statementsFor(dialect pgutil.Dialect) []string {
	switch dialect {
	case pgutil.DialectPostgres:
		return m.UpPostgres
	case pgutil.DialectSQLite:
		return m.UpSQLite
	default:
		return nil
	}
}

func writeChecksumField(digest hash.Hash, value []byte) {
	_, _ = digest.Write(uint64Bytes(uint64(len(value))))
	_, _ = digest.Write(value)
}

func uint64Bytes(value uint64) []byte {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], value)
	return encoded[:]
}
