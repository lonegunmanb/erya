//go:build integration

package dbmigrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
)

func TestDBMigrate_PostgresIntegration(t *testing.T) {
	t.Run("postgres_full_lifecycle_with_advisory_lock", testPostgresLifecycle)
	t.Run("postgres_concurrent_migrate_executes_each_version_once", testPostgresConcurrentMigrate)
	t.Run("postgres_status_and_dry_run_bypass_advisory_lock", testPostgresStatusAndDryRunBypassLock)
	t.Run("postgres_shared_table_bootstrap_race", testPostgresSharedTableBootstrapRace)
	t.Run("postgres_advisory_unlock_failure_discards_session", testPostgresAdvisoryUnlockFailureDiscardsSession)
	t.Run("postgres_search_path_rejects_split_tracking_history", testPostgresSearchPathSplitHistory)
}

func testPostgresLifecycle(t *testing.T) {
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx := context.Background()
	component := ComponentBlob
	migrations := []Migration{
		{
			Version: 1,
			Name:    "pg_v1",
			UpPostgres: []string{
				`CREATE TABLE IF NOT EXISTS pg_lifecycle_items (id BIGINT PRIMARY KEY, name TEXT NOT NULL)`,
			},
		},
		{
			Version: 2,
			Name:    "pg_v2",
			UpPostgres: []string{
				`CREATE TABLE IF NOT EXISTS pg_lifecycle_items_v2 (id BIGINT PRIMARY KEY)`,
			},
			UpFunc: func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
				if dialect != pgutil.DialectPostgres {
					return fmt.Errorf("dialect = %q, want postgres", dialect)
				}
				_, err := tx.ExecContext(ctx, `INSERT INTO pg_lifecycle_items (id, name) VALUES (1, 'func')`)
				return err
			},
		},
	}

	status, err := Status(ctx, db, pgutil.DialectPostgres, component, migrations)
	if err != nil {
		t.Fatalf("Status empty PG schema: %v", err)
	}
	wantInitial := MigrationStatus{
		Component:       component,
		Initialized:     false,
		CurrentVersion:  0,
		TargetVersion:   2,
		PendingVersions: []int{1, 2},
		AheadOfBinary:   false,
	}
	if !reflect.DeepEqual(status, wantInitial) {
		t.Fatalf("PG initial status = %+v, want %+v", status, wantInitial)
	}
	if pgTableExists(t, db, schemaMigrationsTable) {
		t.Fatalf("Status must not create %s on PostgreSQL", schemaMigrationsTable)
	}
	if pgTableExists(t, db, "pg_lifecycle_items") {
		t.Fatalf("Status must not create business tables on PostgreSQL")
	}

	report, err := Migrate(ctx, db, pgutil.DialectPostgres, component, migrations[:1], MigrateOptions{})
	if err != nil {
		t.Fatalf("PG migrate v1: %v", err)
	}
	wantV1 := MigrateReport{
		Component:       component,
		PreviousVersion: 0,
		CurrentVersion:  1,
		TargetVersion:   1,
		AppliedVersions: []int{1},
		PendingVersions: []int{},
		Upgraded:        true,
		DryRun:          false,
	}
	if !reflect.DeepEqual(report, wantV1) {
		t.Fatalf("PG v1 report = %+v, want %+v", report, wantV1)
	}

	report, err = Migrate(ctx, db, pgutil.DialectPostgres, component, migrations, MigrateOptions{})
	if err != nil {
		t.Fatalf("PG migrate v2: %v", err)
	}
	wantV2 := MigrateReport{
		Component:       component,
		PreviousVersion: 1,
		CurrentVersion:  2,
		TargetVersion:   2,
		AppliedVersions: []int{2},
		PendingVersions: []int{},
		Upgraded:        true,
		DryRun:          false,
	}
	if !reflect.DeepEqual(report, wantV2) {
		t.Fatalf("PG v2 report = %+v, want %+v", report, wantV2)
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM pg_lifecycle_items WHERE id = 1 AND name = 'func'`); got != 1 {
		t.Fatalf("PG UpFunc row count = %d, want 1", got)
	}

	report, err = Migrate(ctx, db, pgutil.DialectPostgres, component, migrations, MigrateOptions{})
	if err != nil {
		t.Fatalf("PG idempotent migrate: %v", err)
	}
	if report.Upgraded || report.PreviousVersion != 2 || report.CurrentVersion != 2 || len(report.AppliedVersions) != 0 {
		t.Fatalf("PG idempotent report = %+v", report)
	}
	if err := CheckReady(ctx, db, pgutil.DialectPostgres, component, migrations); err != nil {
		t.Fatalf("PG CheckReady: %v", err)
	}

	collabMigrations := []Migration{{
		Version:    1,
		Name:       "pg_collab_v1",
		UpPostgres: []string{`CREATE TABLE IF NOT EXISTS pg_collab_items (id BIGINT PRIMARY KEY)`},
	}}
	collabStatus, err := Status(ctx, db, pgutil.DialectPostgres, ComponentCollab, collabMigrations)
	if err != nil {
		t.Fatalf("PG Status collab: %v", err)
	}
	if collabStatus.Initialized || collabStatus.CurrentVersion != 0 || !slices.Equal(collabStatus.PendingVersions, []int{1}) {
		t.Fatalf("PG collab status leaked blob initialization: %+v", collabStatus)
	}
	if _, err := Migrate(ctx, db, pgutil.DialectPostgres, ComponentCollab, collabMigrations, MigrateOptions{}); err != nil {
		t.Fatalf("PG migrate collab: %v", err)
	}
	if err := CheckReady(ctx, db, pgutil.DialectPostgres, ComponentCollab, collabMigrations); err != nil {
		t.Fatalf("PG CheckReady collab: %v", err)
	}

	appendAheadRow(t, db, component)
	if _, err := Migrate(ctx, db, pgutil.DialectPostgres, component, migrations, MigrateOptions{}); !errors.Is(err, ErrSchemaVersionAhead) {
		t.Fatalf("PG Migrate ahead err = %v, want ErrSchemaVersionAhead", err)
	}
	if err := CheckReady(ctx, db, pgutil.DialectPostgres, component, migrations); !errors.Is(err, ErrSchemaVersionAhead) {
		t.Fatalf("PG CheckReady ahead err = %v, want ErrSchemaVersionAhead", err)
	}
	mustExec(t, db, `DELETE FROM erya_schema_migrations WHERE component = $1 AND version = 3`, string(component))

	mustExec(t, db, `UPDATE erya_schema_migrations SET checksum = 'tampered' WHERE component = $1 AND version = 1`, string(component))
	if err := CheckReady(ctx, db, pgutil.DialectPostgres, component, migrations); !errors.Is(err, ErrMigrationChecksumMismatch) {
		t.Fatalf("PG CheckReady tampered err = %v, want ErrMigrationChecksumMismatch", err)
	}
	mustExec(t, db, `UPDATE erya_schema_migrations SET checksum = $1 WHERE component = $2 AND version = 1`,
		migrations[0].Checksum(pgutil.DialectPostgres), string(component))

	failing := append([]Migration{}, migrations...)
	failing = append(failing, Migration{
		Version: 3,
		Name:    "pg_v3_broken",
		UpPostgres: []string{
			`CREATE TABLE IF NOT EXISTS pg_rollback_probe (id BIGINT PRIMARY KEY)`,
			`THIS IS NOT VALID SQL`,
		},
	})
	if _, err := Migrate(ctx, db, pgutil.DialectPostgres, component, failing, MigrateOptions{}); err == nil {
		t.Fatalf("expected PG v3 failure")
	}
	status, err = Status(ctx, db, pgutil.DialectPostgres, component, failing)
	if err != nil {
		t.Fatalf("PG Status after failed v3: %v", err)
	}
	if status.CurrentVersion != 2 || status.TargetVersion != 3 || !slices.Equal(status.PendingVersions, []int{3}) {
		t.Fatalf("PG failed v3 status = %+v", status)
	}
	if pgTableExists(t, db, "pg_rollback_probe") {
		t.Fatalf("failed PostgreSQL version must roll back")
	}

	probeDB, err := pgutil.OpenDB(ctx, schemaDSN, pgutil.PoolOptions{})
	if err != nil {
		t.Fatalf("open advisory lock probe pool: %v", err)
	}
	defer func() { _ = probeDB.Close() }()
	var acquired bool
	if err := probeDB.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, advisoryLockKey(component)).Scan(&acquired); err != nil {
		t.Fatalf("pg_try_advisory_lock: %v", err)
	}
	if !acquired {
		t.Fatalf("advisory lock leaked after Migrate")
	}
	var released bool
	if err := probeDB.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, advisoryLockKey(component)).Scan(&released); err != nil {
		t.Fatalf("pg_advisory_unlock: %v", err)
	}
	if !released {
		t.Fatalf("pg_advisory_unlock returned false")
	}
}

func testPostgresConcurrentMigrate(t *testing.T) {
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx := context.Background()
	component := ComponentBlob

	var v1Runs, v2Runs atomic.Int32
	migrations := []Migration{
		{
			Version: 1,
			Name:    "concurrent_v1",
			UpPostgres: []string{
				`CREATE TABLE IF NOT EXISTS concurrent_probe (id BIGINT PRIMARY KEY, version INTEGER NOT NULL)`,
				`INSERT INTO concurrent_probe (id, version) VALUES (1, 1)`,
			},
			UpFunc: func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
				if dialect != pgutil.DialectPostgres {
					return fmt.Errorf("v1 dialect = %q", dialect)
				}
				v1Runs.Add(1)
				return nil
			},
		},
		{
			Version: 2,
			Name:    "concurrent_v2",
			UpPostgres: []string{
				`INSERT INTO concurrent_probe (id, version) VALUES (2, 2)`,
			},
			UpFunc: func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
				if dialect != pgutil.DialectPostgres {
					return fmt.Errorf("v2 dialect = %q", dialect)
				}
				v2Runs.Add(1)
				return nil
			},
		},
	}

	const workers = 8
	start := make(chan struct{})
	reports := make([]MigrateReport, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			reports[idx], errs[idx] = Migrate(ctx, db, pgutil.DialectPostgres, component, migrations, MigrateOptions{})
		}(i)
	}
	close(start)
	wg.Wait()

	upgraded := 0
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d Migrate error: %v", i, errs[i])
		}
		if reports[i].Upgraded {
			upgraded++
			if !slices.Equal(reports[i].AppliedVersions, []int{1, 2}) || reports[i].PreviousVersion != 0 || reports[i].CurrentVersion != 2 {
				t.Fatalf("upgraded worker %d report = %+v", i, reports[i])
			}
			continue
		}
		if len(reports[i].AppliedVersions) != 0 || reports[i].PreviousVersion != 2 || reports[i].CurrentVersion != 2 || reports[i].TargetVersion != 2 {
			t.Fatalf("idempotent worker %d report = %+v", i, reports[i])
		}
	}
	if upgraded != 1 {
		t.Fatalf("Upgraded reports = %d, want exactly 1", upgraded)
	}
	if got := v1Runs.Load(); got != 1 {
		t.Fatalf("v1 UpFunc ran %d times, want 1", got)
	}
	if got := v2Runs.Load(); got != 1 {
		t.Fatalf("v2 UpFunc ran %d times, want 1", got)
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM concurrent_probe`); got != 2 {
		t.Fatalf("concurrent_probe rows = %d, want 2", got)
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM erya_schema_migrations WHERE component = $1`, string(component)); got != 2 {
		t.Fatalf("erya_schema_migrations rows = %d, want 2", got)
	}

	probeDB, err := pgutil.OpenDB(ctx, schemaDSN, pgutil.PoolOptions{})
	if err != nil {
		t.Fatalf("open advisory probe pool: %v", err)
	}
	defer func() { _ = probeDB.Close() }()
	var acquired bool
	if err := probeDB.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, advisoryLockKey(component)).Scan(&acquired); err != nil {
		t.Fatalf("pg_try_advisory_lock: %v", err)
	}
	if !acquired {
		t.Fatalf("advisory lock leaked after concurrent Migrate")
	}
	var released bool
	if err := probeDB.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, advisoryLockKey(component)).Scan(&released); err != nil {
		t.Fatalf("pg_advisory_unlock: %v", err)
	}
	if !released {
		t.Fatalf("pg_advisory_unlock returned false")
	}
}

func testPostgresStatusAndDryRunBypassLock(t *testing.T) {
	db, _ := pgtest.OpenTestSchemaDB(t)
	ctx := context.Background()
	component := ComponentSearch
	migrations := []Migration{{
		Version:    1,
		Name:       "dry_run_lock_probe",
		UpPostgres: []string{`CREATE TABLE IF NOT EXISTS dry_run_lock_probe (id BIGINT PRIMARY KEY)`},
	}}

	holder, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire advisory holder conn: %v", err)
	}
	defer func() { _ = holder.Close() }()
	key := advisoryLockKey(component)
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		t.Fatalf("hold advisory lock: %v", err)
	}
	guard := &advisoryLockGuard{conn: holder}
	defer func() {
		if err := guard.release(ctx, key, "test advisory lock"); err != nil {
			t.Errorf("release test advisory lock: %v", err)
		}
	}()

	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	status, err := Status(timeoutCtx, db, pgutil.DialectPostgres, component, migrations)
	if err != nil {
		t.Fatalf("Status blocked on advisory lock: %v", err)
	}
	if status.Initialized || status.CurrentVersion != 0 {
		t.Fatalf("unexpected status while locked: %+v", status)
	}
	report, err := Migrate(timeoutCtx, db, pgutil.DialectPostgres, component, migrations, MigrateOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run Migrate blocked on advisory lock: %v", err)
	}
	want := MigrateReport{
		Component:       component,
		PreviousVersion: 0,
		CurrentVersion:  0,
		TargetVersion:   1,
		AppliedVersions: []int{},
		PendingVersions: []int{1},
		Upgraded:        false,
		DryRun:          true,
	}
	if !reflect.DeepEqual(report, want) {
		t.Fatalf("dry-run report = %+v, want %+v", report, want)
	}
	if pgTableExists(t, db, "dry_run_lock_probe") {
		t.Fatalf("dry-run must not create business tables")
	}
}

func testPostgresSharedTableBootstrapRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, schemaDSN := pgtest.OpenTestSchemaDB(t)
	requirePostgresSuperuser(t, ctx, admin)
	schema := postgresCurrentSchema(t, ctx, admin)
	triggerName := "qc_pause_" + schema
	functionName := "pause_bootstrap"
	winnerApp := "qc_winner_" + schema
	loserApp := "qc_loser_" + schema
	pauseKey := advisoryLockKeyFor("erya_dbmigrate:test:pause:" + schema)

	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = admin.ExecContext(cleanupCtx, fmt.Sprintf(`DROP EVENT TRIGGER IF EXISTS "%s"`, triggerName))
		_, _ = admin.ExecContext(cleanupCtx, fmt.Sprintf(`DROP FUNCTION IF EXISTS "%s"."%s"()`, schema, functionName))
	})

	createFunctionSQL := fmt.Sprintf(`CREATE FUNCTION "%s"."%s"() RETURNS event_trigger
LANGUAGE plpgsql AS $fn$
BEGIN
	IF current_setting('application_name') = '%s' AND
		current_query() LIKE 'CREATE TABLE IF NOT EXISTS erya_schema_migrations%%'
	THEN
		PERFORM pg_advisory_xact_lock(%d);
	END IF;
END
$fn$`, schema, functionName, winnerApp, pauseKey)
	if _, err := admin.ExecContext(ctx, createFunctionSQL); err != nil {
		t.Fatalf("create bootstrap pause function: %v", err)
	}
	createTriggerSQL := fmt.Sprintf(`CREATE EVENT TRIGGER "%s" ON ddl_command_end
WHEN TAG IN ('CREATE TABLE') EXECUTE FUNCTION "%s"."%s"()`, triggerName, schema, functionName)
	if _, err := admin.ExecContext(ctx, createTriggerSQL); err != nil {
		t.Fatalf("create bootstrap pause event trigger: %v", err)
	}

	holder, err := admin.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire pause lock holder: %v", err)
	}
	defer func() { _ = holder.Close() }()
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, pauseKey); err != nil {
		t.Fatalf("hold pause advisory lock: %v", err)
	}
	pauseHeld := true
	defer func() {
		if !pauseHeld {
			return
		}
		unlockCtx, unlockCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer unlockCancel()
		_ = unlockPostgresTestLock(unlockCtx, holder, pauseKey)
	}()

	winnerDB := openPostgresTestPool(t, ctx, schemaDSN)
	winnerDB.SetMaxOpenConns(1)
	if _, err := winnerDB.ExecContext(ctx, fmt.Sprintf(`SET application_name = '%s'`, winnerApp)); err != nil {
		t.Fatalf("set winner application_name: %v", err)
	}
	loserDB := openPostgresTestPool(t, ctx, schemaDSN)
	loserDB.SetMaxOpenConns(1)
	if _, err := loserDB.ExecContext(ctx, fmt.Sprintf(`SET application_name = '%s'`, loserApp)); err != nil {
		t.Fatalf("set loser application_name: %v", err)
	}

	blobMigrations := []Migration{{
		Version:    1,
		Name:       "race_blob_v1",
		UpPostgres: []string{`CREATE TABLE IF NOT EXISTS blob_race_items (id BIGINT PRIMARY KEY)`},
	}}
	collabMigrations := []Migration{{
		Version:    1,
		Name:       "race_collab_v1",
		UpPostgres: []string{`CREATE TABLE IF NOT EXISTS collab_race_items (id BIGINT PRIMARY KEY)`},
	}}

	blobResult := make(chan error, 1)
	go func() {
		_, err := Migrate(ctx, winnerDB, pgutil.DialectPostgres, ComponentBlob, blobMigrations, MigrateOptions{})
		blobResult <- err
	}()
	waitForPostgresLockWait(t, ctx, admin, winnerApp)

	collabResult := make(chan error, 1)
	go func() {
		_, err := Migrate(ctx, loserDB, pgutil.DialectPostgres, ComponentCollab, collabMigrations, MigrateOptions{})
		collabResult <- err
	}()
	waitForPostgresLockWait(t, ctx, admin, loserApp)

	if err := unlockPostgresTestLock(ctx, holder, pauseKey); err != nil {
		t.Fatalf("release pause advisory lock: %v", err)
	}
	pauseHeld = false

	blobErr := <-blobResult
	collabErr := <-collabResult
	if blobErr != nil || collabErr != nil {
		t.Fatalf("overlapped bootstrap results: blob=%v collab=%v", blobErr, collabErr)
	}
	if err := CheckReady(ctx, winnerDB, pgutil.DialectPostgres, ComponentBlob, blobMigrations); err != nil {
		t.Fatalf("blob CheckReady after overlapped bootstrap: %v", err)
	}
	if err := CheckReady(ctx, loserDB, pgutil.DialectPostgres, ComponentCollab, collabMigrations); err != nil {
		t.Fatalf("collab CheckReady after overlapped bootstrap: %v", err)
	}
	if got := queryInt(t, admin, `SELECT COUNT(*) FROM erya_schema_migrations WHERE version = 1`); got != 2 {
		t.Fatalf("shared tracking v1 rows = %d, want 2", got)
	}
	if got := queryInt(t, admin, `SELECT COUNT(*) FROM erya_schema_migrations WHERE component = $1 AND version = 1`, string(ComponentBlob)); got != 1 {
		t.Fatalf("blob v1 tracking rows = %d, want 1", got)
	}
	if got := queryInt(t, admin, `SELECT COUNT(*) FROM erya_schema_migrations WHERE component = $1 AND version = 1`, string(ComponentCollab)); got != 1 {
		t.Fatalf("collab v1 tracking rows = %d, want 1", got)
	}
	if got := queryInt(t, admin, `SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, schema, schemaMigrationsTable); got != 1 {
		t.Fatalf("shared tracking relation count = %d, want 1", got)
	}
}

func testPostgresAdvisoryUnlockFailureDiscardsSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, schemaDSN := pgtest.OpenTestSchemaDB(t)
	requirePostgresSuperuser(t, ctx, admin)
	schema := postgresCurrentSchema(t, ctx, admin)
	roleName := "qc_unlock_" + schema

	if _, err := admin.ExecContext(ctx, fmt.Sprintf(`CREATE ROLE "%s"`, roleName)); err != nil {
		t.Fatalf("create migrator role: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = admin.ExecContext(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS "%s" CASCADE`, schema))
		_, _ = admin.ExecContext(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS "%s"`, roleName))
	})

	shadowUnlockSQL := fmt.Sprintf(`CREATE FUNCTION "%s".pg_advisory_unlock(bigint) RETURNS boolean
LANGUAGE plpgsql AS $fn$
BEGIN
	RAISE EXCEPTION 'permission denied for function pg_advisory_unlock' USING ERRCODE = '42501';
END
$fn$`, schema)
	if _, err := admin.ExecContext(ctx, shadowUnlockSQL); err != nil {
		t.Fatalf("create shadow unlock function: %v", err)
	}
	if _, err := admin.ExecContext(ctx, fmt.Sprintf(`REVOKE EXECUTE ON FUNCTION "%s".pg_advisory_unlock(bigint) FROM PUBLIC`, schema)); err != nil {
		t.Fatalf("revoke shadow unlock execute: %v", err)
	}
	if _, err := admin.ExecContext(ctx, fmt.Sprintf(`GRANT USAGE, CREATE ON SCHEMA "%s" TO "%s"`, schema, roleName)); err != nil {
		t.Fatalf("grant schema privileges to migrator role: %v", err)
	}

	migratorDB := openPostgresTestPool(t, ctx, schemaDSN)
	migratorDB.SetMaxOpenConns(1)
	if _, err := migratorDB.ExecContext(ctx, fmt.Sprintf(`SET ROLE "%s"`, roleName)); err != nil {
		t.Fatalf("set migrator role: %v", err)
	}
	if _, err := migratorDB.ExecContext(ctx, fmt.Sprintf(`SET search_path TO "%s", pg_catalog`, schema)); err != nil {
		t.Fatalf("set migrator search_path: %v", err)
	}
	if _, err := migratorDB.ExecContext(ctx, createSchemaMigrationsTableSQL); err != nil {
		t.Fatalf("pre-create tracking table as migrator: %v", err)
	}

	migrations := []Migration{{
		Version:    1,
		Name:       "unlock_failure_v1",
		UpPostgres: []string{`CREATE TABLE IF NOT EXISTS unlock_failure_items (id BIGINT PRIMARY KEY)`},
	}}
	_, migrateErr := Migrate(ctx, migratorDB, pgutil.DialectPostgres, ComponentBlob, migrations, MigrateOptions{})
	if migrateErr == nil {
		t.Fatalf("Migrate returned nil despite failed pg_advisory_unlock")
	}
	if !strings.Contains(migrateErr.Error(), "release advisory lock") {
		t.Fatalf("Migrate error = %v, want surfaced advisory unlock cleanup failure", migrateErr)
	}
	if got := queryInt(t, admin, `SELECT COUNT(*) FROM erya_schema_migrations WHERE component = $1 AND version = 1`, string(ComponentBlob)); got != 1 {
		t.Fatalf("migration row count = %d, want 1", got)
	}

	probeConn, err := admin.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire independent advisory probe connection: %v", err)
	}
	defer func() { _ = probeConn.Close() }()
	var acquired bool
	if err := probeConn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, advisoryLockKey(ComponentBlob)).Scan(&acquired); err != nil {
		t.Fatalf("pg_try_advisory_lock on independent session: %v", err)
	}
	if !acquired {
		t.Fatalf("advisory lock leaked into the open migrator pool")
	}
	if err := unlockPostgresTestLock(ctx, probeConn, advisoryLockKey(ComponentBlob)); err != nil {
		t.Fatalf("release independent probe lock: %v", err)
	}
}

func testPostgresSearchPathSplitHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fallbackDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	fallbackSchema := postgresCurrentSchema(t, ctx, fallbackDB)
	primarySchema := fallbackSchema + "_primary"
	if _, err := fallbackDB.ExecContext(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, primarySchema)); err != nil {
		t.Fatalf("create primary schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = fallbackDB.ExecContext(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS "%s" CASCADE`, primarySchema))
	})

	newerDB := openPostgresTestPool(t, ctx, schemaDSN)
	newerDB.SetMaxOpenConns(1)
	if _, err := newerDB.ExecContext(ctx, fmt.Sprintf(`SET search_path TO "%s", "%s"`, primarySchema, fallbackSchema)); err != nil {
		t.Fatalf("set newer search_path: %v", err)
	}

	migrations := []Migration{
		{Version: 1, Name: "create_items", UpPostgres: []string{`CREATE TABLE IF NOT EXISTS split_items (id int PRIMARY KEY, legacy text)`}},
		{Version: 2, Name: "rename_legacy", UpPostgres: []string{`ALTER TABLE split_items RENAME COLUMN legacy TO current_body`}},
	}
	if _, err := Migrate(ctx, fallbackDB, pgutil.DialectPostgres, ComponentBlob, migrations[:1], MigrateOptions{}); err != nil {
		t.Fatalf("initialize fallback v1: %v", err)
	}

	_, upgradeErr := Migrate(ctx, newerDB, pgutil.DialectPostgres, ComponentBlob, migrations, MigrateOptions{})
	oldReadyErr := CheckReady(ctx, fallbackDB, pgutil.DialectPostgres, ComponentBlob, migrations[:1])
	if upgradeErr == nil {
		if !errors.Is(oldReadyErr, ErrSchemaVersionAhead) {
			t.Fatalf("split upgrade succeeded but old fallback CheckReady = %v, want ErrSchemaVersionAhead", oldReadyErr)
		}
	} else if oldReadyErr != nil {
		t.Fatalf("rejected split upgrade changed old fallback readiness: %v", oldReadyErr)
	}

	if got := queryInt(t, fallbackDB, `SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, primarySchema, schemaMigrationsTable); got != 0 {
		t.Fatalf("primary schema tracking relations = %d, want 0", got)
	}
	if got := queryInt(t, fallbackDB, `SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, primarySchema, "split_items"); got != 0 {
		t.Fatalf("primary schema business relations = %d, want 0", got)
	}
	if got := queryInt(t, fallbackDB, `SELECT COUNT(*) FROM erya_schema_migrations`); got != 1 {
		t.Fatalf("fallback tracking rows = %d, want 1", got)
	}
	if got := queryInt(t, fallbackDB, `SELECT COALESCE(MAX(version), 0) FROM erya_schema_migrations`); got != 1 {
		t.Fatalf("fallback tracking max version = %d, want 1", got)
	}
	if got := queryInt(t, fallbackDB, `SELECT COUNT(legacy) FROM split_items`); got != 0 {
		t.Fatalf("fallback legacy column row count = %d, want 0", got)
	}
	if got := queryInt(t, fallbackDB, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = $1 AND table_name = 'split_items' AND column_name = 'current_body'`, fallbackSchema); got != 0 {
		t.Fatalf("fallback current_body column count = %d, want 0", got)
	}
}

func requirePostgresSuperuser(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	var superuser bool
	if err := db.QueryRowContext(ctx, `SELECT current_setting('is_superuser') = 'on'`).Scan(&superuser); err != nil {
		t.Fatalf("probe PostgreSQL superuser status: %v", err)
	}
	if !superuser {
		t.Skip("PostgreSQL regression requires a superuser test role")
	}
}

func postgresCurrentSchema(t *testing.T, ctx context.Context, db *sql.DB) string {
	t.Helper()
	var schema string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("query current_schema: %v", err)
	}
	if schema == "" {
		t.Fatalf("current_schema returned empty schema")
	}
	return schema
}

func openPostgresTestPool(t *testing.T, ctx context.Context, dsn string) *sql.DB {
	t.Helper()
	db, err := pgutil.OpenDB(ctx, dsn, pgutil.PoolOptions{})
	if err != nil {
		t.Fatalf("open PostgreSQL test pool: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func waitForPostgresLockWait(t *testing.T, ctx context.Context, db *sql.DB, applicationName string) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock')`, applicationName).Scan(&waiting); err != nil {
			t.Fatalf("poll pg_stat_activity for %q: %v", applicationName, err)
		}
		if waiting {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %q to block on lock: %v", applicationName, ctx.Err())
		case <-ticker.C:
		}
	}
}

func unlockPostgresTestLock(ctx context.Context, conn *sql.Conn, key int64) error {
	var unlocked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil {
		return err
	}
	if !unlocked {
		return fmt.Errorf("advisory lock %d was not held", key)
	}
	return nil
}

func appendAheadRow(t *testing.T, db *sql.DB, component Component) {
	t.Helper()
	mustExec(t, db, `INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES ($1, $2, $3, $4, $5)`,
		string(component), 3, "pg_future", "future", time.Now().UTC().Format(time.RFC3339Nano))
}

func pgTableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var exists bool
	if err := db.QueryRowContext(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
		t.Fatalf("probe postgres relation %q: %v", name, err)
	}
	return exists
}
