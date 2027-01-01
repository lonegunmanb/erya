package dbmigrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/pgutil"
)

func TestDBMigrate(t *testing.T) {
	t.Run("migrate_initializes_empty_db_then_upgrades_incrementally_and_is_idempotent", testMigrateInitializeUpgradeIdempotent)
	t.Run("migrate_dry_run_reports_pending_versions_without_mutating_db", testMigrateDryRun)
	t.Run("migrate_multi_component_isolation_and_legacy_v1_adoption", testMultiComponentIsolationAndLegacyAdoption)
	t.Run("migrate_and_check_ready_fail_closed_on_ahead_version_and_checksum_drift", testAheadVersionAndChecksumDrift)
	t.Run("migrate_rolls_back_failed_version_and_check_ready_rejects_uninitialized_or_outdated", testRollbackAndCheckReady)
	t.Run("migrate_rejects_gapped_applied_history_without_writes", testGappedAppliedHistoryRejected)
	t.Run("validate_migrations_rejects_malformed_definitions", testValidateMigrations)
}

func TestDBMigrate_Adversarial(t *testing.T) {
	// Probe 1 (sibling entrypoints): postgres_concurrent_migrate_executes_each_version_once and postgres_status_and_dry_run_bypass_advisory_lock (integration-tagged).
	// Probe 2 (shared container/key-space collision): postgres_shared_table_bootstrap_race (integration-tagged) plus multi-component isolation in TestDBMigrate.
	// Probe 3 (independent oracle/lifecycle survival): sqlite_failed_initial_migration_can_be_retried verifies persisted state via raw SQL after rollback and retry.
	// Probe 4 (fault-rollback purity): sqlite_failed_initial_migration_can_be_retried and migrate_rolls_back_failed_version_and_check_ready_rejects_uninitialized_or_outdated.
	// Probe 5 (zero-bypass external seam): dialect_isolated_length_prefixed_checksums plus real on-disk SQLite and integration-tagged PostgreSQL fixtures.
	t.Run("dialect_isolated_length_prefixed_checksums", testChecksumAdversarial)
	t.Run("sqlite_failed_initial_migration_can_be_retried", testSQLiteFailedInitialRetry)
}

func testMigrateInitializeUpgradeIdempotent(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	migrations := blobMigrations()

	status, err := Status(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations[:1])
	if err != nil {
		t.Fatalf("Status on empty db: %v", err)
	}
	wantInitial := MigrationStatus{
		Component:       ComponentBlob,
		Initialized:     false,
		CurrentVersion:  0,
		TargetVersion:   1,
		PendingVersions: []int{1},
		AheadOfBinary:   false,
	}
	if !reflect.DeepEqual(status, wantInitial) {
		t.Fatalf("initial status = %+v, want %+v", status, wantInitial)
	}
	if sqliteTableExists(t, db, schemaMigrationsTable) {
		t.Fatalf("Status must not create %s", schemaMigrationsTable)
	}
	if sqliteTableExists(t, db, "blobs") {
		t.Fatalf("Status must not create business tables")
	}

	report, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations[:1], MigrateOptions{})
	if err != nil {
		t.Fatalf("Migrate v1: %v", err)
	}
	wantV1 := MigrateReport{
		Component:       ComponentBlob,
		PreviousVersion: 0,
		CurrentVersion:  1,
		TargetVersion:   1,
		AppliedVersions: []int{1},
		PendingVersions: []int{},
		Upgraded:        true,
		DryRun:          false,
	}
	if !reflect.DeepEqual(report, wantV1) {
		t.Fatalf("v1 report = %+v, want %+v", report, wantV1)
	}
	if !sqliteTableExists(t, db, "blobs") {
		t.Fatalf("v1 must create blobs table")
	}

	status, err = Status(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations[:1])
	if err != nil {
		t.Fatalf("Status after v1: %v", err)
	}
	wantV1Status := MigrationStatus{
		Component:       ComponentBlob,
		Initialized:     true,
		CurrentVersion:  1,
		TargetVersion:   1,
		PendingVersions: []int{},
		AheadOfBinary:   false,
	}
	if !reflect.DeepEqual(status, wantV1Status) {
		t.Fatalf("v1 status = %+v, want %+v", status, wantV1Status)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations[:1]); err != nil {
		t.Fatalf("CheckReady v1: %v", err)
	}

	report, err = Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{})
	if err != nil {
		t.Fatalf("Migrate v2: %v", err)
	}
	wantV2 := MigrateReport{
		Component:       ComponentBlob,
		PreviousVersion: 1,
		CurrentVersion:  2,
		TargetVersion:   2,
		AppliedVersions: []int{2},
		PendingVersions: []int{},
		Upgraded:        true,
		DryRun:          false,
	}
	if !reflect.DeepEqual(report, wantV2) {
		t.Fatalf("v2 report = %+v, want %+v", report, wantV2)
	}
	mustExec(t, db, `INSERT INTO blobs (id, name) VALUES (1, 'spec')`)
	if got := queryInt(t, db, `SELECT COUNT(*) FROM blobs WHERE id = 1 AND note = ''`); got != 1 {
		t.Fatalf("v2 column note missing, count = %d", got)
	}

	report, err = Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{})
	if err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}
	wantIdempotent := MigrateReport{
		Component:       ComponentBlob,
		PreviousVersion: 2,
		CurrentVersion:  2,
		TargetVersion:   2,
		AppliedVersions: []int{},
		PendingVersions: []int{},
		Upgraded:        false,
		DryRun:          false,
	}
	if !reflect.DeepEqual(report, wantIdempotent) {
		t.Fatalf("idempotent report = %+v, want %+v", report, wantIdempotent)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations); err != nil {
		t.Fatalf("CheckReady v2: %v", err)
	}
}

func testMigrateDryRun(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	migrations := []Migration{
		{Version: 1, Name: "dry_v1", UpSQLite: []string{`CREATE TABLE IF NOT EXISTS dry_v1 (id INTEGER PRIMARY KEY)`}},
		{Version: 2, Name: "dry_v2", UpSQLite: []string{`CREATE TABLE IF NOT EXISTS dry_v2 (id INTEGER PRIMARY KEY)`}},
	}

	report, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run on empty db: %v", err)
	}
	want := MigrateReport{
		Component:       ComponentBlob,
		PreviousVersion: 0,
		CurrentVersion:  0,
		TargetVersion:   2,
		AppliedVersions: []int{},
		PendingVersions: []int{1, 2},
		Upgraded:        false,
		DryRun:          true,
	}
	if !reflect.DeepEqual(report, want) {
		t.Fatalf("dry-run report = %+v, want %+v", report, want)
	}
	if sqliteTableExists(t, db, schemaMigrationsTable) {
		t.Fatalf("dry-run must not create %s", schemaMigrationsTable)
	}
	if sqliteTableExists(t, db, "dry_v1") || sqliteTableExists(t, db, "dry_v2") {
		t.Fatalf("dry-run must not create business tables")
	}

	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations[:1], MigrateOptions{}); err != nil {
		t.Fatalf("apply v1: %v", err)
	}
	report, err = Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run after v1: %v", err)
	}
	want = MigrateReport{
		Component:       ComponentBlob,
		PreviousVersion: 1,
		CurrentVersion:  1,
		TargetVersion:   2,
		AppliedVersions: []int{},
		PendingVersions: []int{2},
		Upgraded:        false,
		DryRun:          true,
	}
	if !reflect.DeepEqual(report, want) {
		t.Fatalf("dry-run partial report = %+v, want %+v", report, want)
	}
	if sqliteTableExists(t, db, "dry_v2") {
		t.Fatalf("dry-run must not create pending business tables")
	}
}

func testMultiComponentIsolationAndLegacyAdoption(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	blob := []Migration{{
		Version:  1,
		Name:     "blob_iso_v1",
		UpSQLite: []string{`CREATE TABLE IF NOT EXISTS blob_iso (id INTEGER PRIMARY KEY)`},
	}}
	collab := []Migration{
		{Version: 1, Name: "collab_iso_v1", UpSQLite: []string{`CREATE TABLE IF NOT EXISTS collab_iso (id INTEGER PRIMARY KEY)`}},
		{Version: 2, Name: "collab_iso_v2", UpSQLite: []string{`CREATE TABLE IF NOT EXISTS collab_iso_v2 (id INTEGER PRIMARY KEY)`}},
	}

	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, blob, MigrateOptions{}); err != nil {
		t.Fatalf("migrate blob: %v", err)
	}
	for _, component := range []Component{ComponentCollab, ComponentSearch} {
		status, err := Status(ctx, db, pgutil.DialectSQLite, component, collab)
		if err != nil {
			t.Fatalf("Status %s: %v", component, err)
		}
		if status.Initialized || status.CurrentVersion != 0 || status.TargetVersion != 2 || !slices.Equal(status.PendingVersions, []int{1, 2}) {
			t.Fatalf("component %s leaked initialization from blob: %+v", component, status)
		}
	}
	report, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentCollab, collab, MigrateOptions{})
	if err != nil {
		t.Fatalf("migrate collab: %v", err)
	}
	if !report.Upgraded || report.CurrentVersion != 2 || !slices.Equal(report.AppliedVersions, []int{1, 2}) {
		t.Fatalf("collab report = %+v", report)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentCollab, collab); err != nil {
		t.Fatalf("CheckReady collab: %v", err)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, blob); err != nil {
		t.Fatalf("CheckReady blob: %v", err)
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM erya_schema_migrations`); got != 3 {
		t.Fatalf("shared metadata rows = %d, want 3", got)
	}

	legacyDB := openSQLiteTestDB(t)
	mustExec(t, legacyDB, `CREATE TABLE legacy_blobs (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`)
	mustExec(t, legacyDB, `INSERT INTO legacy_blobs (id, payload) VALUES (1, 'alpha'), (2, 'beta')`)
	if sqliteTableExists(t, legacyDB, schemaMigrationsTable) {
		t.Fatalf("legacy precondition: metadata table must not exist")
	}
	legacy := []Migration{{
		Version:  1,
		Name:     "adopt_legacy_blobs",
		UpSQLite: []string{`CREATE TABLE IF NOT EXISTS legacy_blobs (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`},
	}}
	before, err := Status(ctx, legacyDB, pgutil.DialectSQLite, ComponentBlob, legacy)
	if err != nil {
		t.Fatalf("Status legacy db: %v", err)
	}
	if before.Initialized || before.CurrentVersion != 0 {
		t.Fatalf("legacy db must start uninitialized: %+v", before)
	}
	report, err = Migrate(ctx, legacyDB, pgutil.DialectSQLite, ComponentBlob, legacy, MigrateOptions{})
	if err != nil {
		t.Fatalf("adopt legacy db: %v", err)
	}
	if !report.Upgraded || report.CurrentVersion != 1 || !slices.Equal(report.AppliedVersions, []int{1}) {
		t.Fatalf("legacy adoption report = %+v", report)
	}
	if got := queryInt(t, legacyDB, `SELECT COUNT(*) FROM legacy_blobs`); got != 2 {
		t.Fatalf("legacy rows = %d, want 2", got)
	}
	var payload string
	if err := legacyDB.QueryRowContext(ctx, `SELECT payload FROM legacy_blobs WHERE id = 2`).Scan(&payload); err != nil {
		t.Fatalf("read legacy row: %v", err)
	}
	if payload != "beta" {
		t.Fatalf("legacy payload = %q, want beta", payload)
	}
	after, err := Status(ctx, legacyDB, pgutil.DialectSQLite, ComponentBlob, legacy)
	if err != nil {
		t.Fatalf("Status adopted legacy db: %v", err)
	}
	if !after.Initialized || after.CurrentVersion != 1 {
		t.Fatalf("adopted status = %+v", after)
	}
}

func testAheadVersionAndChecksumDrift(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	migrations := []Migration{
		{
			Version:    1,
			Name:       "drift_v1",
			UpSQLite:   []string{`CREATE TABLE IF NOT EXISTS drift_items (id INTEGER PRIMARY KEY)`},
			UpPostgres: []string{`CREATE TABLE IF NOT EXISTS drift_items (id BIGINT PRIMARY KEY)`},
		},
		{
			Version:    2,
			Name:       "drift_v2",
			UpSQLite:   []string{`CREATE TABLE IF NOT EXISTS drift_items_v2 (id INTEGER PRIMARY KEY)`},
			UpPostgres: []string{`CREATE TABLE IF NOT EXISTS drift_items_v2 (id BIGINT PRIMARY KEY)`},
		},
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{}); err != nil {
		t.Fatalf("seed migrations: %v", err)
	}

	mustExec(t, db, `INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES (?, ?, ?, ?, ?)`,
		string(ComponentBlob), 3, "future_v3", "future-checksum", time.Now().UTC().Format(time.RFC3339Nano))
	aheadStatus, err := Status(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations)
	if err != nil {
		t.Fatalf("Status ahead db: %v", err)
	}
	wantAhead := MigrationStatus{
		Component:       ComponentBlob,
		Initialized:     true,
		CurrentVersion:  3,
		TargetVersion:   2,
		PendingVersions: []int{},
		AheadOfBinary:   true,
	}
	if !reflect.DeepEqual(aheadStatus, wantAhead) {
		t.Fatalf("ahead status = %+v, want %+v", aheadStatus, wantAhead)
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{}); !errors.Is(err, ErrSchemaVersionAhead) {
		t.Fatalf("Migrate ahead err = %v, want ErrSchemaVersionAhead", err)
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{DryRun: true}); !errors.Is(err, ErrSchemaVersionAhead) {
		t.Fatalf("dry-run Migrate ahead err = %v, want ErrSchemaVersionAhead", err)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations); !errors.Is(err, ErrSchemaVersionAhead) {
		t.Fatalf("CheckReady ahead err = %v, want ErrSchemaVersionAhead", err)
	}
	mustExec(t, db, `DELETE FROM erya_schema_migrations WHERE component = ? AND version = 3`, string(ComponentBlob))

	pgOnlyEdit := []Migration{
		{
			Version:    1,
			Name:       "drift_v1",
			UpSQLite:   migrations[0].UpSQLite,
			UpPostgres: []string{`CREATE TABLE IF NOT EXISTS drift_items (id BIGINT PRIMARY KEY, pg_only TEXT)`},
		},
		migrations[1],
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, pgOnlyEdit, MigrateOptions{}); err != nil {
		t.Fatalf("PostgreSQL-only DDL edit must not trip SQLite checksum: %v", err)
	}

	drifted := []Migration{
		{
			Version:    1,
			Name:       "drift_v1",
			UpSQLite:   []string{`CREATE TABLE IF NOT EXISTS drift_items (id INTEGER PRIMARY KEY, extra TEXT)`},
			UpPostgres: migrations[0].UpPostgres,
		},
		migrations[1],
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, drifted, MigrateOptions{}); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("Migrate drifted err = %v, want ErrMigrationChecksumMismatch", err)
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, drifted, MigrateOptions{DryRun: true}); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("dry-run drifted err = %v, want ErrMigrationChecksumMismatch", err)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, drifted); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("CheckReady drifted err = %v, want ErrMigrationChecksumMismatch", err)
	}

	mustExec(t, db, `UPDATE erya_schema_migrations SET checksum = 'tampered' WHERE component = ? AND version = 1`, string(ComponentBlob))
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("CheckReady tampered err = %v, want ErrMigrationChecksumMismatch", err)
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{}); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("Migrate tampered err = %v, want ErrMigrationChecksumMismatch", err)
	}
}

func testRollbackAndCheckReady(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	v1 := Migration{
		Version:  1,
		Name:     "rollback_v1",
		UpSQLite: []string{`CREATE TABLE IF NOT EXISTS rollback_base (id INTEGER PRIMARY KEY)`},
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1}); !errors.Is(err, ErrSchemaNotInitialized) {
		t.Fatalf("CheckReady empty err = %v, want ErrSchemaNotInitialized", err)
	}
	if sqliteTableExists(t, db, schemaMigrationsTable) {
		t.Fatalf("CheckReady must not create %s", schemaMigrationsTable)
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1}, MigrateOptions{}); err != nil {
		t.Fatalf("Migrate v1: %v", err)
	}

	v2FailingSQL := Migration{
		Version: 2,
		Name:    "rollback_v2_sql_failure",
		UpSQLite: []string{
			`CREATE TABLE IF NOT EXISTS rollback_v2_side_effect (id INTEGER PRIMARY KEY)`,
			`THIS IS NOT VALID SQL`,
		},
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1, v2FailingSQL}, MigrateOptions{}); err == nil {
		t.Fatalf("expected v2 SQL failure")
	}
	status, err := Status(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1, v2FailingSQL})
	if err != nil {
		t.Fatalf("Status after failed v2: %v", err)
	}
	if !status.Initialized || status.CurrentVersion != 1 || status.TargetVersion != 2 || !slices.Equal(status.PendingVersions, []int{2}) {
		t.Fatalf("failed v2 status = %+v", status)
	}
	if sqliteTableExists(t, db, "rollback_v2_side_effect") {
		t.Fatalf("failed version must roll back earlier SQL statements")
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM erya_schema_migrations WHERE component = ?`, string(ComponentCollab)); got != 1 {
		t.Fatalf("metadata rows after failed v2 = %d, want 1", got)
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1, v2FailingSQL}); !errors.Is(err, ErrSchemaUpgradeRequired) {
		t.Fatalf("CheckReady outdated err = %v, want ErrSchemaUpgradeRequired", err)
	}

	v2FailingFunc := Migration{
		Version:  2,
		Name:     "rollback_v2_func_failure",
		UpSQLite: []string{`CREATE TABLE IF NOT EXISTS rollback_func_side_effect (id INTEGER PRIMARY KEY)`},
		UpFunc: func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
			if dialect != pgutil.DialectSQLite {
				return fmt.Errorf("dialect = %q, want sqlite", dialect)
			}
			return errors.New("injected upfunc failure")
		},
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1, v2FailingFunc}, MigrateOptions{}); err == nil || !strings.Contains(err.Error(), "injected upfunc failure") {
		t.Fatalf("expected injected UpFunc failure, got %v", err)
	}
	if sqliteTableExists(t, db, "rollback_func_side_effect") {
		t.Fatalf("SQL mutation must roll back when UpFunc fails")
	}

	var observedDialect pgutil.Dialect
	v2OK := Migration{
		Version: 2,
		Name:    "rollback_v2_func_ok",
		UpFunc: func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
			observedDialect = dialect
			_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rollback_func_ok (id INTEGER PRIMARY KEY)`)
			return err
		},
	}
	report, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1, v2OK}, MigrateOptions{})
	if err != nil {
		t.Fatalf("Migrate UpFunc-only v2: %v", err)
	}
	if observedDialect != pgutil.DialectSQLite {
		t.Fatalf("UpFunc dialect = %q, want sqlite", observedDialect)
	}
	if !report.Upgraded || report.CurrentVersion != 2 || !slices.Equal(report.AppliedVersions, []int{2}) {
		t.Fatalf("UpFunc-only report = %+v", report)
	}
	if !sqliteTableExists(t, db, "rollback_func_ok") {
		t.Fatalf("UpFunc transaction work must commit")
	}
	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentCollab, []Migration{v1, v2OK}); err != nil {
		t.Fatalf("CheckReady after UpFunc-only v2: %v", err)
	}
}

func testValidateMigrations(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	validSQL := []string{`CREATE TABLE IF NOT EXISTS validate_probe (id INTEGER PRIMARY KEY)`}
	cases := []struct {
		name       string
		component  Component
		dialect    pgutil.Dialect
		migrations []Migration
	}{
		{
			name:       "empty_component",
			component:  "",
			dialect:    pgutil.DialectSQLite,
			migrations: []Migration{{Version: 1, Name: "v1", UpSQLite: validSQL}},
		},
		{
			name:       "empty_migrations_nil",
			component:  ComponentBlob,
			dialect:    pgutil.DialectSQLite,
			migrations: nil,
		},
		{
			name:       "empty_migrations_slice",
			component:  ComponentBlob,
			dialect:    pgutil.DialectSQLite,
			migrations: []Migration{},
		},
		{
			name:      "version_gap",
			component: ComponentBlob,
			dialect:   pgutil.DialectSQLite,
			migrations: []Migration{
				{Version: 1, Name: "v1", UpSQLite: validSQL},
				{Version: 3, Name: "v3", UpSQLite: validSQL},
			},
		},
		{
			name:       "version_starts_at_two",
			component:  ComponentBlob,
			dialect:    pgutil.DialectSQLite,
			migrations: []Migration{{Version: 2, Name: "v2", UpSQLite: validSQL}},
		},
		{
			name:      "version_duplicate",
			component: ComponentBlob,
			dialect:   pgutil.DialectSQLite,
			migrations: []Migration{
				{Version: 1, Name: "v1", UpSQLite: validSQL},
				{Version: 1, Name: "v1_dup", UpSQLite: validSQL},
			},
		},
		{
			name:      "version_out_of_order",
			component: ComponentBlob,
			dialect:   pgutil.DialectSQLite,
			migrations: []Migration{
				{Version: 2, Name: "v2", UpSQLite: validSQL},
				{Version: 1, Name: "v1", UpSQLite: validSQL},
			},
		},
		{
			name:       "empty_name",
			component:  ComponentBlob,
			dialect:    pgutil.DialectSQLite,
			migrations: []Migration{{Version: 1, Name: "", UpSQLite: validSQL}},
		},
		{
			name:       "unknown_dialect",
			component:  ComponentBlob,
			dialect:    pgutil.Dialect("oracle"),
			migrations: []Migration{{Version: 1, Name: "v1", UpSQLite: validSQL}},
		},
		{
			name:       "sqlite_missing_active_sql_and_func",
			component:  ComponentBlob,
			dialect:    pgutil.DialectSQLite,
			migrations: []Migration{{Version: 1, Name: "v1", UpPostgres: validSQL}},
		},
		{
			name:       "postgres_missing_active_sql_and_func",
			component:  ComponentBlob,
			dialect:    pgutil.DialectPostgres,
			migrations: []Migration{{Version: 1, Name: "v1", UpSQLite: validSQL}},
		},
		{
			name:       "blank_active_sql_without_func",
			component:  ComponentBlob,
			dialect:    pgutil.DialectSQLite,
			migrations: []Migration{{Version: 1, Name: "v1", UpSQLite: []string{"   "}}},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Status(ctx, db, tc.dialect, tc.component, tc.migrations); !errors.Is(err, ErrInvalidMigration) {
				t.Fatalf("Status err = %v, want ErrInvalidMigration", err)
			}
			if _, err := Migrate(ctx, db, tc.dialect, tc.component, tc.migrations, MigrateOptions{}); !errors.Is(err, ErrInvalidMigration) {
				t.Fatalf("Migrate err = %v, want ErrInvalidMigration", err)
			}
			if _, err := Migrate(ctx, db, tc.dialect, tc.component, tc.migrations, MigrateOptions{DryRun: true}); !errors.Is(err, ErrInvalidMigration) {
				t.Fatalf("dry-run Migrate err = %v, want ErrInvalidMigration", err)
			}
			if err := CheckReady(ctx, db, tc.dialect, tc.component, tc.migrations); !errors.Is(err, ErrInvalidMigration) {
				t.Fatalf("CheckReady err = %v, want ErrInvalidMigration", err)
			}
		})
	}
	if sqliteTableExists(t, db, schemaMigrationsTable) {
		t.Fatalf("invalid definitions must not touch the database")
	}

	validFunc := func(context.Context, *sql.Tx, pgutil.Dialect) error { return nil }
	if err := validateMigrations(ComponentBlob, pgutil.DialectSQLite, []Migration{{Version: 1, Name: "func_only", UpFunc: validFunc}}); err != nil {
		t.Fatalf("UpFunc-only migration rejected for SQLite: %v", err)
	}
	if err := validateMigrations(ComponentBlob, pgutil.DialectPostgres, []Migration{{Version: 1, Name: "func_only", UpFunc: validFunc}}); err != nil {
		t.Fatalf("UpFunc-only migration rejected for PostgreSQL: %v", err)
	}
	if err := validateMigrations(ComponentBlob, pgutil.DialectSQLite, []Migration{{Version: 1, Name: "inactive_missing", UpSQLite: validSQL}}); err != nil {
		t.Fatalf("SQLite migration with empty UpPostgres rejected: %v", err)
	}
	if err := validateMigrations(ComponentBlob, pgutil.DialectPostgres, []Migration{{Version: 1, Name: "inactive_missing", UpPostgres: validSQL}}); err != nil {
		t.Fatalf("PostgreSQL migration with empty UpSQLite rejected: %v", err)
	}
}

func testGappedAppliedHistoryRejected(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	migrations := []Migration{
		{Version: 1, Name: "base", UpSQLite: []string{`CREATE TABLE gapped_items (id INTEGER PRIMARY KEY)`}},
		{Version: 2, Name: "auxiliary", UpSQLite: []string{`CREATE TABLE gapped_aux (id INTEGER PRIMARY KEY)`}},
	}
	mustExec(t, db, migrations[1].UpSQLite[0])
	mustExec(t, db, `CREATE TABLE erya_schema_migrations (
		component TEXT NOT NULL,
		version INTEGER NOT NULL,
		name TEXT NOT NULL,
		checksum TEXT NOT NULL,
		applied_at TEXT NOT NULL,
		PRIMARY KEY (component, version)
	)`)
	mustExec(t, db, `INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES (?, ?, ?, ?, ?)`,
		string(ComponentBlob), 2, migrations[1].Name, migrations[1].Checksum(pgutil.DialectSQLite), "2027-01-01T00:00:00Z")

	if err := CheckReady(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations); err == nil {
		t.Fatalf("CheckReady accepted gapped applied history")
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{DryRun: true}); err == nil {
		t.Fatalf("dry-run Migrate accepted gapped applied history")
	}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, migrations, MigrateOptions{}); err == nil {
		t.Fatalf("Migrate accepted gapped applied history")
	}
	if sqliteTableExists(t, db, "gapped_items") {
		t.Fatalf("missing v1 DDL must never execute for a gapped history")
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM erya_schema_migrations`); got != 1 {
		t.Fatalf("tracking rows after gapped history checks = %d, want 1", got)
	}
	var version int
	var checksum string
	if err := db.QueryRowContext(ctx, `SELECT version, checksum FROM erya_schema_migrations WHERE component = ?`, string(ComponentBlob)).Scan(&version, &checksum); err != nil {
		t.Fatalf("read restored tracking row: %v", err)
	}
	if version != 2 || checksum != migrations[1].Checksum(pgutil.DialectSQLite) {
		t.Fatalf("tracking row mutated: version=%d checksum=%q", version, checksum)
	}
}

func testChecksumAdversarial(t *testing.T) {
	base := Migration{
		Version:    1,
		Name:       "base",
		UpSQLite:   []string{"CREATE TABLE sqlite_only (id INTEGER)"},
		UpPostgres: []string{"CREATE TABLE pg_only (id BIGINT)"},
	}
	baseSQLite := base.Checksum(pgutil.DialectSQLite)
	basePostgres := base.Checksum(pgutil.DialectPostgres)
	if len(baseSQLite) != 64 || len(basePostgres) != 64 {
		t.Fatalf("checksums must be 64-char sha256 hex: sqlite=%q postgres=%q", baseSQLite, basePostgres)
	}
	if base.Checksum(pgutil.DialectSQLite) != baseSQLite {
		t.Fatalf("checksum must be deterministic")
	}

	pgEdited := base
	pgEdited.UpPostgres = []string{"CREATE TABLE pg_only (id BIGINT, extra TEXT)"}
	if pgEdited.Checksum(pgutil.DialectSQLite) != baseSQLite {
		t.Fatalf("editing UpPostgres changed SQLite checksum")
	}
	if pgEdited.Checksum(pgutil.DialectPostgres) == basePostgres {
		t.Fatalf("editing UpPostgres did not change PostgreSQL checksum")
	}

	sqliteEdited := base
	sqliteEdited.UpSQLite = []string{"CREATE TABLE sqlite_only (id INTEGER, extra TEXT)"}
	if sqliteEdited.Checksum(pgutil.DialectPostgres) != basePostgres {
		t.Fatalf("editing UpSQLite changed PostgreSQL checksum")
	}
	if sqliteEdited.Checksum(pgutil.DialectSQLite) == baseSQLite {
		t.Fatalf("editing UpSQLite did not change SQLite checksum")
	}

	funcEdited := base
	funcEdited.UpFunc = func(context.Context, *sql.Tx, pgutil.Dialect) error { return nil }
	if funcEdited.Checksum(pgutil.DialectSQLite) == baseSQLite || funcEdited.Checksum(pgutil.DialectPostgres) == basePostgres {
		t.Fatalf("toggling UpFunc presence must change both dialect checksums")
	}

	nameEdited := base
	nameEdited.Name = "base_renamed"
	if nameEdited.Checksum(pgutil.DialectSQLite) == baseSQLite {
		t.Fatalf("renaming migration must change checksum")
	}

	versionEdited := base
	versionEdited.Version = 2
	if versionEdited.Checksum(pgutil.DialectSQLite) == baseSQLite {
		t.Fatalf("changing version must change checksum")
	}

	collisionCandidates := []Migration{
		{Version: 1, Name: "ab", UpSQLite: []string{"c"}},
		{Version: 1, Name: "a", UpSQLite: []string{"bc"}},
		{Version: 1, Name: "a", UpSQLite: []string{"b", "c"}},
		{Version: 1, Name: "a", UpSQLite: []string{"b", "cd"}},
		{Version: 1, Name: "a", UpSQLite: []string{"b", "c", ""}},
		{Version: 11, Name: "a", UpSQLite: []string{"b"}},
		{Version: 1, Name: "1a", UpSQLite: []string{"b"}},
	}
	seen := make(map[string]int, len(collisionCandidates))
	for i, candidate := range collisionCandidates {
		sum := candidate.Checksum(pgutil.DialectSQLite)
		if prev, ok := seen[sum]; ok {
			t.Fatalf("checksum collision between candidates %d and %d: %s", prev, i, sum)
		}
		seen[sum] = i
	}
}

func testSQLiteFailedInitialRetry(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteTestDB(t)
	broken := []Migration{{
		Version: 1,
		Name:    "broken_v1",
		UpSQLite: []string{
			`CREATE TABLE IF NOT EXISTS retry_probe (id INTEGER PRIMARY KEY)`,
			`SYNTAX ERROR HERE`,
		},
	}}
	if _, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, broken, MigrateOptions{}); err == nil {
		t.Fatalf("expected broken v1 to fail")
	}
	status, err := Status(ctx, db, pgutil.DialectSQLite, ComponentBlob, broken)
	if err != nil {
		t.Fatalf("Status after failed v1: %v", err)
	}
	if status.Initialized || status.CurrentVersion != 0 || !slices.Equal(status.PendingVersions, []int{1}) {
		t.Fatalf("failed v1 must leave schema uninitialized: %+v", status)
	}
	if sqliteTableExists(t, db, "retry_probe") {
		t.Fatalf("failed v1 must roll back business DDL")
	}
	fixed := []Migration{{
		Version:  1,
		Name:     "fixed_v1",
		UpSQLite: []string{`CREATE TABLE IF NOT EXISTS retry_probe (id INTEGER PRIMARY KEY)`},
	}}
	report, err := Migrate(ctx, db, pgutil.DialectSQLite, ComponentBlob, fixed, MigrateOptions{})
	if err != nil {
		t.Fatalf("retry after failed v1: %v", err)
	}
	if !report.Upgraded || report.CurrentVersion != 1 || !slices.Equal(report.AppliedVersions, []int{1}) {
		t.Fatalf("unexpected retry report: %+v", report)
	}
	if !sqliteTableExists(t, db, "retry_probe") {
		t.Fatalf("retry must create business table")
	}
}

func blobMigrations() []Migration {
	return []Migration{
		{
			Version:    1,
			Name:       "create_blobs",
			UpSQLite:   []string{`CREATE TABLE IF NOT EXISTS blobs (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`},
			UpPostgres: []string{`CREATE TABLE IF NOT EXISTS blobs (id BIGINT PRIMARY KEY, name TEXT NOT NULL)`},
		},
		{
			Version:    2,
			Name:       "add_blob_note",
			UpSQLite:   []string{`ALTER TABLE blobs ADD COLUMN note TEXT NOT NULL DEFAULT ''`},
			UpPostgres: []string{`ALTER TABLE blobs ADD COLUMN IF NOT EXISTS note TEXT NOT NULL DEFAULT ''`},
		},
	}
}

func openSQLiteTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "erya_migrate_test.sqlite"))
	if err != nil {
		t.Fatalf("sql.Open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(context.Background(), `PRAGMA busy_timeout = 5000`); err != nil {
		t.Fatalf("set busy_timeout: %v", err)
	}
	return db
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func queryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRowContext(context.Background(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func sqliteTableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var one int
	err := db.QueryRowContext(context.Background(), `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ? LIMIT 1`, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		t.Fatalf("probe sqlite table %q: %v", name, err)
	}
	return true
}
