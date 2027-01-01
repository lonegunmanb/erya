package dbmigrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/pgutil"
)

const (
	schemaMigrationsTable = "erya_schema_migrations"
	advisoryLockPrefix    = "erya_dbmigrate:"
	bootstrapLockPrefix   = "erya_dbmigrate-bootstrap:"
	advisoryUnlockTimeout = 5 * time.Second

	sqliteTableExistsSQL           = `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'erya_schema_migrations' LIMIT 1`
	postgresTableExistsSQL         = `SELECT to_regclass('erya_schema_migrations') IS NOT NULL`
	postgresTrackingSchemaSQL      = `SELECT current_schema(), (SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.oid = to_regclass('erya_schema_migrations')::oid)`
	createSchemaMigrationsTableSQL = `CREATE TABLE IF NOT EXISTS erya_schema_migrations (
	component TEXT NOT NULL,
	version INTEGER NOT NULL,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	applied_at TEXT NOT NULL,
	PRIMARY KEY (component, version)
)`
	selectAppliedMigrationsSQL = `SELECT version, checksum FROM erya_schema_migrations WHERE component = ? ORDER BY version ASC`
	insertAppliedMigrationSQL  = `INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES (?, ?, ?, ?, ?)`
)

type queryExecutor interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type migrationExecutor interface {
	queryExecutor
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

type appliedMigration struct {
	version  int
	checksum string
}

type schemaState struct {
	applied        []appliedMigration
	initialized    bool
	currentVersion int
}

// Status returns the read-only migration state for component. It never
// creates tables or writes data.
func Status(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, component Component, migrations []Migration) (MigrationStatus, error) {
	if err := validateMigrations(component, dialect, migrations); err != nil {
		return MigrationStatus{}, err
	}
	ctx, db, err := normalizeContext(ctx, db)
	if err != nil {
		return MigrationStatus{}, err
	}
	state, err := readState(ctx, db, dialect, component)
	if err != nil {
		return MigrationStatus{}, err
	}
	return newMigrationStatus(component, len(migrations), state), nil
}

// Migrate applies pending migrations for component to db. With DryRun set it
// only validates checksums and reports pending versions without mutating db or
// acquiring the PostgreSQL advisory lock.
func Migrate(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, component Component, migrations []Migration, opts MigrateOptions) (MigrateReport, error) {
	if err := validateMigrations(component, dialect, migrations); err != nil {
		return MigrateReport{}, err
	}
	ctx, db, err := normalizeContext(ctx, db)
	if err != nil {
		return MigrateReport{}, err
	}
	if opts.DryRun {
		return migrateDryRun(ctx, db, dialect, component, migrations)
	}
	if dialect == pgutil.DialectPostgres {
		return migratePostgres(ctx, db, component, migrations)
	}
	return applyMigrations(ctx, db, dialect, component, migrations, nil)
}

// CheckReady verifies that component is initialized, checksum-clean, and
// exactly at the binary's target version.
func CheckReady(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, component Component, migrations []Migration) error {
	if err := validateMigrations(component, dialect, migrations); err != nil {
		return err
	}
	ctx, db, err := normalizeContext(ctx, db)
	if err != nil {
		return err
	}
	state, err := readState(ctx, db, dialect, component)
	if err != nil {
		return err
	}
	return checkStateReady(state, dialect, component, migrations)
}

func normalizeContext(ctx context.Context, db *sql.DB) (context.Context, *sql.DB, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if db == nil {
		return nil, nil, errors.New("dbmigrate: database handle is required")
	}
	return ctx, db, nil
}

func validateMigrations(component Component, dialect pgutil.Dialect, migrations []Migration) error {
	if strings.TrimSpace(string(component)) == "" {
		return fmt.Errorf("%w: component is required", ErrInvalidMigration)
	}
	if len(migrations) == 0 {
		return fmt.Errorf("%w: at least one migration is required", ErrInvalidMigration)
	}
	if dialect != pgutil.DialectSQLite && dialect != pgutil.DialectPostgres {
		return fmt.Errorf("%w: unsupported dialect %q", ErrInvalidMigration, dialect)
	}
	for index, migration := range migrations {
		wantVersion := index + 1
		if migration.Version != wantVersion {
			return fmt.Errorf("%w: migration at index %d has version %d, want %d", ErrInvalidMigration, index, migration.Version, wantVersion)
		}
		if strings.TrimSpace(migration.Name) == "" {
			return fmt.Errorf("%w: migration version %d has empty name", ErrInvalidMigration, migration.Version)
		}
		if !hasSQLStatements(migration.statementsFor(dialect)) && migration.UpFunc == nil {
			return fmt.Errorf("%w: migration version %d has no %s statements and no UpFunc", ErrInvalidMigration, migration.Version, dialect)
		}
	}
	return nil
}

func hasSQLStatements(statements []string) bool {
	for _, statement := range statements {
		if strings.TrimSpace(statement) != "" {
			return true
		}
	}
	return false
}

func readState(ctx context.Context, queryer queryExecutor, dialect pgutil.Dialect, component Component) (schemaState, error) {
	exists, err := migrationTableExists(ctx, queryer, dialect)
	if err != nil {
		return schemaState{}, err
	}
	if !exists {
		return schemaState{}, nil
	}
	applied, err := loadAppliedMigrations(ctx, queryer, dialect, component)
	if err != nil {
		return schemaState{}, err
	}
	state := schemaState{
		applied:     applied,
		initialized: len(applied) > 0,
	}
	for _, row := range applied {
		if row.version > state.currentVersion {
			state.currentVersion = row.version
		}
	}
	return state, nil
}

func migrationTableExists(ctx context.Context, queryer queryExecutor, dialect pgutil.Dialect) (bool, error) {
	switch dialect {
	case pgutil.DialectSQLite:
		var probe int
		err := queryer.QueryRowContext(ctx, sqliteTableExistsSQL).Scan(&probe)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("dbmigrate: probe migration table: %w", err)
		}
		return true, nil
	case pgutil.DialectPostgres:
		var exists bool
		if err := queryer.QueryRowContext(ctx, postgresTableExistsSQL).Scan(&exists); err != nil {
			return false, fmt.Errorf("dbmigrate: probe migration table: %w", err)
		}
		return exists, nil
	default:
		return false, fmt.Errorf("%w: unsupported dialect %q", ErrInvalidMigration, dialect)
	}
}

func loadAppliedMigrations(ctx context.Context, queryer queryExecutor, dialect pgutil.Dialect, component Component) ([]appliedMigration, error) {
	query := pgutil.Rebind(dialect, selectAppliedMigrationsSQL)
	rows, err := queryer.QueryContext(ctx, query, string(component))
	if err != nil {
		return nil, fmt.Errorf("dbmigrate: read applied migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	applied := make([]appliedMigration, 0)
	for rows.Next() {
		var row appliedMigration
		if err := rows.Scan(&row.version, &row.checksum); err != nil {
			return nil, fmt.Errorf("dbmigrate: scan applied migration: %w", err)
		}
		applied = append(applied, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("dbmigrate: iterate applied migrations: %w", err)
	}
	return applied, nil
}

func newMigrationStatus(component Component, targetVersion int, state schemaState) MigrationStatus {
	return MigrationStatus{
		Component:       component,
		Initialized:     state.initialized,
		CurrentVersion:  state.currentVersion,
		TargetVersion:   targetVersion,
		PendingVersions: pendingVersionsAfter(state.currentVersion, targetVersion),
		AheadOfBinary:   state.currentVersion > targetVersion,
	}
}

func pendingVersionsAfter(currentVersion, targetVersion int) []int {
	pending := make([]int, 0)
	for version := currentVersion + 1; version <= targetVersion; version++ {
		pending = append(pending, version)
	}
	return pending
}

func migrateDryRun(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, component Component, migrations []Migration) (MigrateReport, error) {
	state, err := readState(ctx, db, dialect, component)
	if err != nil {
		return MigrateReport{}, err
	}
	report := newMigrateReport(component, len(migrations), state, true)
	if err := validateAppliedHistory(component, state.applied); err != nil {
		return report, err
	}
	if err := verifyAppliedChecksums(dialect, component, migrations, state.applied); err != nil {
		return report, err
	}
	if err := ensureNotAhead(component, state.currentVersion, len(migrations)); err != nil {
		return report, err
	}
	return report, nil
}

func newMigrateReport(component Component, targetVersion int, state schemaState, dryRun bool) MigrateReport {
	return MigrateReport{
		Component:       component,
		PreviousVersion: state.currentVersion,
		CurrentVersion:  state.currentVersion,
		TargetVersion:   targetVersion,
		AppliedVersions: make([]int, 0),
		PendingVersions: pendingVersionsAfter(state.currentVersion, targetVersion),
		Upgraded:        false,
		DryRun:          dryRun,
	}
}

func migratePostgres(ctx context.Context, db *sql.DB, component Component, migrations []Migration) (report MigrateReport, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return MigrateReport{}, fmt.Errorf("dbmigrate: acquire dedicated PostgreSQL connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	guard := &advisoryLockGuard{conn: conn}
	lockKey := advisoryLockKey(component)
	description := fmt.Sprintf("component %q", component)
	if err := guard.acquire(ctx, lockKey, description); err != nil {
		return MigrateReport{}, err
	}
	defer func() {
		err = joinCleanupError(err, guard.release(ctx, lockKey, description))
	}()

	if err := validatePostgresTrackingSchema(ctx, conn); err != nil {
		return MigrateReport{}, err
	}

	return applyMigrations(ctx, conn, pgutil.DialectPostgres, component, migrations, guard)
}

func advisoryLockKey(component Component) int64 {
	return advisoryLockKeyFor(advisoryLockPrefix + string(component))
}

func sharedBootstrapLockKey() int64 {
	return advisoryLockKeyFor(bootstrapLockPrefix + schemaMigrationsTable)
}

func advisoryLockKeyFor(scope string) int64 {
	sum := sha256.Sum256([]byte(scope))
	return int64(binary.BigEndian.Uint64(sum[:8])) //nolint:gosec // Advisory lock keys intentionally reinterpret the first 8 SHA-256 bytes as a signed 64-bit int64.
}

type advisoryLockGuard struct {
	conn      *sql.Conn
	discarded bool
}

func (g *advisoryLockGuard) acquire(ctx context.Context, key int64, description string) error {
	if _, err := g.conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		g.discard()
		return fmt.Errorf("dbmigrate: acquire advisory lock for %s: %w", description, err)
	}
	return nil
}

func (g *advisoryLockGuard) release(ctx context.Context, key int64, description string) error {
	if g.discarded {
		return nil
	}
	unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), advisoryUnlockTimeout)
	defer cancel()
	var unlocked bool
	if err := g.conn.QueryRowContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil {
		g.discard()
		return fmt.Errorf("dbmigrate: release advisory lock for %s: %w", description, err)
	}
	if !unlocked {
		g.discard()
		return fmt.Errorf("dbmigrate: release advisory lock for %s: lock was not held", description)
	}
	return nil
}

func (g *advisoryLockGuard) discard() {
	if g.discarded {
		return
	}
	g.discarded = true
	_ = g.conn.Raw(func(any) error { return driver.ErrBadConn })
}

func joinCleanupError(operationErr, cleanupErr error) error {
	if cleanupErr == nil {
		return operationErr
	}
	if operationErr == nil {
		return cleanupErr
	}
	return errors.Join(operationErr, cleanupErr)
}

func validatePostgresTrackingSchema(ctx context.Context, conn *sql.Conn) error {
	var creationSchema sql.NullString
	var trackingSchema sql.NullString
	if err := conn.QueryRowContext(ctx, postgresTrackingSchemaSQL).Scan(&creationSchema, &trackingSchema); err != nil {
		return fmt.Errorf("dbmigrate: resolve PostgreSQL tracking schema: %w", err)
	}
	if !creationSchema.Valid {
		return fmt.Errorf("dbmigrate: PostgreSQL search_path has no existing creation schema")
	}
	if trackingSchema.Valid && trackingSchema.String != creationSchema.String {
		return fmt.Errorf("dbmigrate: PostgreSQL tracking relation %s resolves to schema %q but default creation schema is %q; refusing split migration history", schemaMigrationsTable, trackingSchema.String, creationSchema.String)
	}
	return nil
}

func applyMigrations(ctx context.Context, exec migrationExecutor, dialect pgutil.Dialect, component Component, migrations []Migration, guard *advisoryLockGuard) (MigrateReport, error) {
	state, err := readState(ctx, exec, dialect, component)
	if err != nil {
		return MigrateReport{}, err
	}
	targetVersion := len(migrations)
	report := newMigrateReport(component, targetVersion, state, false)
	if err := validateAppliedHistory(component, state.applied); err != nil {
		return report, err
	}
	if err := verifyAppliedChecksums(dialect, component, migrations, state.applied); err != nil {
		return report, err
	}
	if err := ensureNotAhead(component, state.currentVersion, targetVersion); err != nil {
		return report, err
	}
	if state.currentVersion == targetVersion {
		return report, nil
	}
	if err := ensureSchemaMigrationsTable(ctx, exec, dialect, guard); err != nil {
		return report, err
	}
	byVersion := make(map[int]Migration, len(migrations))
	for _, migration := range migrations {
		byVersion[migration.Version] = migration
	}
	for version := state.currentVersion + 1; version <= targetVersion; version++ {
		if err := applyOneMigration(ctx, exec, dialect, component, byVersion[version]); err != nil {
			return report, err
		}
		report.AppliedVersions = append(report.AppliedVersions, version)
		report.CurrentVersion = version
		report.PendingVersions = pendingVersionsAfter(version, targetVersion)
		report.Upgraded = true
	}
	return report, nil
}

func ensureNotAhead(component Component, currentVersion, targetVersion int) error {
	if currentVersion > targetVersion {
		return fmt.Errorf("%w: component %q database version %d, binary target %d", ErrSchemaVersionAhead, component, currentVersion, targetVersion)
	}
	return nil
}

func verifyAppliedChecksums(dialect pgutil.Dialect, component Component, migrations []Migration, applied []appliedMigration) error {
	byVersion := make(map[int]Migration, len(migrations))
	for _, migration := range migrations {
		byVersion[migration.Version] = migration
	}
	for _, row := range applied {
		migration, known := byVersion[row.version]
		if !known {
			continue
		}
		want := migration.Checksum(dialect)
		if row.checksum != want {
			return fmt.Errorf("%w: component %q version %d stored %q, expected %q", ErrMigrationChecksumMismatch, component, row.version, row.checksum, want)
		}
	}
	return nil
}

func validateAppliedHistory(component Component, applied []appliedMigration) error {
	for index, row := range applied {
		want := index + 1
		if row.version != want {
			return fmt.Errorf("dbmigrate: component %q applied migration history is not contiguous: expected version %d, found %d", component, want, row.version)
		}
	}
	return nil
}

func checkStateReady(state schemaState, dialect pgutil.Dialect, component Component, migrations []Migration) error {
	targetVersion := len(migrations)
	if !state.initialized {
		return fmt.Errorf("%w: component %q", ErrSchemaNotInitialized, component)
	}
	if err := validateAppliedHistory(component, state.applied); err != nil {
		return err
	}
	if err := verifyAppliedChecksums(dialect, component, migrations, state.applied); err != nil {
		return err
	}
	if err := ensureNotAhead(component, state.currentVersion, targetVersion); err != nil {
		return err
	}
	if state.currentVersion < targetVersion {
		return fmt.Errorf("%w: component %q database version %d, binary target %d", ErrSchemaUpgradeRequired, component, state.currentVersion, targetVersion)
	}
	return nil
}

func ensureSchemaMigrationsTable(ctx context.Context, exec queryExecutor, dialect pgutil.Dialect, guard *advisoryLockGuard) (err error) {
	if dialect == pgutil.DialectPostgres {
		if guard == nil {
			return errors.New("dbmigrate: PostgreSQL advisory lock session is required")
		}
		var exists bool
		exists, err = migrationTableExists(ctx, exec, dialect)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
		bootstrapKey := sharedBootstrapLockKey()
		if err := guard.acquire(ctx, bootstrapKey, "shared schema bootstrap"); err != nil {
			return err
		}
		defer func() {
			err = joinCleanupError(err, guard.release(ctx, bootstrapKey, "shared schema bootstrap"))
		}()
		exists, err = migrationTableExists(ctx, exec, dialect)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
	}
	if _, err := exec.ExecContext(ctx, createSchemaMigrationsTableSQL); err != nil {
		return fmt.Errorf("dbmigrate: ensure %s table: %w", schemaMigrationsTable, err)
	}
	return nil
}

func applyOneMigration(ctx context.Context, exec migrationExecutor, dialect pgutil.Dialect, component Component, migration Migration) error {
	tx, err := exec.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("dbmigrate: begin transaction for component %q version %d: %w", component, migration.Version, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := runMigrationSteps(ctx, tx, dialect, migration); err != nil {
		return fmt.Errorf("dbmigrate: component %q version %d (%s): %w", component, migration.Version, migration.Name, err)
	}
	insertQuery := pgutil.Rebind(dialect, insertAppliedMigrationSQL)
	appliedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, insertQuery, string(component), migration.Version, migration.Name, migration.Checksum(dialect), appliedAt); err != nil {
		return fmt.Errorf("dbmigrate: record component %q version %d: %w", component, migration.Version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("dbmigrate: commit component %q version %d: %w", component, migration.Version, err)
	}
	committed = true
	return nil
}

func runMigrationSteps(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect, migration Migration) error {
	for _, statement := range migration.statementsFor(dialect) {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	if migration.UpFunc != nil {
		return migration.UpFunc(ctx, tx, dialect)
	}
	return nil
}
