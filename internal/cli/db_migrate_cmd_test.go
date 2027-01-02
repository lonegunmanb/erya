package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
)

type dbStatusJSON struct {
	Store      string              `json:"store"`
	StateDir   string              `json:"state_dir"`
	Components []dbStatusComponent `json:"components"`
}

type dbStatusComponent struct {
	Component       string `json:"component"`
	Initialized     bool   `json:"initialized"`
	CurrentVersion  int    `json:"current_version"`
	TargetVersion   int    `json:"target_version"`
	PendingVersions []int  `json:"pending_versions"`
	AheadOfBinary   bool   `json:"ahead_of_binary"`
}

type dbMigrateJSON struct {
	Store      string               `json:"store"`
	StateDir   string               `json:"state_dir"`
	DryRun     bool                 `json:"dry_run"`
	Upgraded   bool                 `json:"upgraded"`
	Components []dbMigrateComponent `json:"components"`
}

type dbMigrateComponent struct {
	Component       string `json:"component"`
	PreviousVersion int    `json:"previous_version"`
	CurrentVersion  int    `json:"current_version"`
	TargetVersion   int    `json:"target_version"`
	AppliedVersions []int  `json:"applied_versions"`
	PendingVersions []int  `json:"pending_versions"`
	Upgraded        bool   `json:"upgraded"`
	DryRun          bool   `json:"dry_run"`
}

func decodeDBStatusJSON(t *testing.T, raw string) dbStatusJSON {
	t.Helper()
	var out dbStatusJSON
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode status json: %v; raw=%q", err, raw)
	}
	return out
}

func decodeDBMigrateJSON(t *testing.T, raw string) dbMigrateJSON {
	t.Helper()
	var out dbMigrateJSON
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode migrate json: %v; raw=%q", err, raw)
	}
	return out
}

func requireDBStatusComponent(t *testing.T, out dbStatusJSON, name string) dbStatusComponent {
	t.Helper()
	for _, component := range out.Components {
		if component.Component == name {
			return component
		}
	}
	t.Fatalf("status json missing component %q: %+v", name, out.Components)
	return dbStatusComponent{}
}

func requireDBMigrateComponent(t *testing.T, out dbMigrateJSON, name string) dbMigrateComponent {
	t.Helper()
	for _, component := range out.Components {
		if component.Component == name {
			return component
		}
	}
	t.Fatalf("migrate json missing component %q: %+v", name, out.Components)
	return dbMigrateComponent{}
}

func assertNoSQLiteComponentFiles(t *testing.T, stateDir string) {
	t.Helper()
	for _, name := range []string{"blobmeta.sqlite", "collab.sqlite", "search.sqlite"} {
		if _, err := os.Stat(filepath.Join(stateDir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("unexpected SQLite file %s: err=%v", name, err)
		}
	}
}

func TestDBMigrateCLI_StatusAndMigrateInitializesFreshSQLiteAndIsIdempotent(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "nested", "state")

	res := runCLI(t, []string{"db", "status", "--store", "sqlite", "--state-dir", stateDir, "--json"})
	if res.code != ExitOK {
		t.Fatalf("db status exit code = %d, want %d; stderr=%q", res.code, ExitOK, res.stderr)
	}
	status := decodeDBStatusJSON(t, res.stdout)
	if status.Store != "sqlite" || status.StateDir != stateDir {
		t.Fatalf("status metadata = store:%q state_dir:%q, want sqlite/%q", status.Store, status.StateDir, stateDir)
	}
	if len(status.Components) != 3 {
		t.Fatalf("status components = %d, want 3", len(status.Components))
	}
	for _, name := range []string{"blob", "collab", "search"} {
		component := requireDBStatusComponent(t, status, name)
		if component.Initialized || component.CurrentVersion != 0 || component.AheadOfBinary {
			t.Fatalf("fresh %s status = %+v, want uninitialized v0", name, component)
		}
		if component.TargetVersion < 1 || len(component.PendingVersions) != component.TargetVersion {
			t.Fatalf("fresh %s pending = %v, target=%d", name, component.PendingVersions, component.TargetVersion)
		}
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("db status created state dir %s: err=%v", stateDir, err)
	}

	res = runCLI(t, []string{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--dry-run", "--json"})
	if res.code != ExitOK {
		t.Fatalf("db migrate --dry-run exit code = %d, want %d; stderr=%q", res.code, ExitOK, res.stderr)
	}
	dryRun := decodeDBMigrateJSON(t, res.stdout)
	if !dryRun.DryRun || dryRun.Upgraded || len(dryRun.Components) != 3 {
		t.Fatalf("dry-run output = %+v, want dry_run=true upgraded=false with 3 components", dryRun)
	}
	for _, name := range []string{"blob", "collab", "search"} {
		component := requireDBMigrateComponent(t, dryRun, name)
		if !component.DryRun || component.Upgraded || component.PreviousVersion != 0 || component.CurrentVersion != 0 ||
			component.TargetVersion < 1 || len(component.AppliedVersions) != 0 || len(component.PendingVersions) != component.TargetVersion {
			t.Fatalf("dry-run %s report = %+v", name, component)
		}
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("db migrate --dry-run created state dir %s: err=%v", stateDir, err)
	}

	res = runCLI(t, []string{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--json"})
	if res.code != ExitOK {
		t.Fatalf("db migrate exit code = %d, want %d; stderr=%q", res.code, ExitOK, res.stderr)
	}
	migrated := decodeDBMigrateJSON(t, res.stdout)
	if migrated.DryRun || !migrated.Upgraded || len(migrated.Components) != 3 {
		t.Fatalf("migrate output = %+v, want dry_run=false upgraded=true with 3 components", migrated)
	}
	for _, name := range []string{"blob", "collab", "search"} {
		component := requireDBMigrateComponent(t, migrated, name)
		if component.DryRun || !component.Upgraded || component.PreviousVersion != 0 ||
			component.CurrentVersion != component.TargetVersion || component.TargetVersion < 1 ||
			len(component.AppliedVersions) != component.TargetVersion || len(component.PendingVersions) != 0 {
			t.Fatalf("migrate %s report = %+v", name, component)
		}
	}
	for _, name := range []string{"blobmeta.sqlite", "collab.sqlite", "search.sqlite"} {
		if _, err := os.Stat(filepath.Join(stateDir, name)); err != nil {
			t.Fatalf("migrate missing %s: %v", name, err)
		}
	}
	blobInfo, err := os.Stat(filepath.Join(stateDir, "blobmeta.sqlite"))
	if err != nil {
		t.Fatalf("stat blobmeta.sqlite: %v", err)
	}
	if runtime.GOOS != "windows" && blobInfo.Mode().Perm() != 0o600 {
		t.Fatalf("blobmeta.sqlite mode = %o, want 600", blobInfo.Mode().Perm())
	}

	res = runCLI(t, []string{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--json"})
	if res.code != ExitOK {
		t.Fatalf("idempotent db migrate exit code = %d, want %d; stderr=%q", res.code, ExitOK, res.stderr)
	}
	repeated := decodeDBMigrateJSON(t, res.stdout)
	if repeated.DryRun || repeated.Upgraded {
		t.Fatalf("repeated migrate output = %+v, want upgraded=false", repeated)
	}
	for _, name := range []string{"blob", "collab", "search"} {
		component := requireDBMigrateComponent(t, repeated, name)
		if component.Upgraded || len(component.AppliedVersions) != 0 || len(component.PendingVersions) != 0 ||
			component.PreviousVersion != component.TargetVersion || component.CurrentVersion != component.TargetVersion {
			t.Fatalf("repeated migrate %s report = %+v", name, component)
		}
	}

	res = runCLI(t, []string{"db", "status", "--store", "sqlite", "--state-dir", stateDir, "--json"})
	if res.code != ExitOK {
		t.Fatalf("post-migrate status exit code = %d; stderr=%q", res.code, res.stderr)
	}
	initialized := decodeDBStatusJSON(t, res.stdout)
	for _, name := range []string{"blob", "collab", "search"} {
		component := requireDBStatusComponent(t, initialized, name)
		if !component.Initialized || component.CurrentVersion != component.TargetVersion || len(component.PendingVersions) != 0 || component.AheadOfBinary {
			t.Fatalf("initialized %s status = %+v", name, component)
		}
	}

	res = runCLI(t, []string{"db", "status", "--store", "sqlite", "--state-dir", stateDir})
	if res.code != ExitOK || !strings.Contains(res.stdout, "COMPONENT") || !strings.Contains(res.stdout, "blob") {
		t.Fatalf("text status code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}

	t.Run("search_db_mapping", func(t *testing.T) {
		customStateDir := filepath.Join(t.TempDir(), "state")
		customSearchDB := filepath.Join(t.TempDir(), "custom-search.sqlite")
		res := runCLI(t, []string{
			"db", "migrate", "--store", "sqlite", "--state-dir", customStateDir,
			"--search-db", customSearchDB, "--components", "search", "--json",
		})
		if res.code != ExitOK {
			t.Fatalf("custom search-db migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}
		out := decodeDBMigrateJSON(t, res.stdout)
		if len(out.Components) != 1 || out.Components[0].Component != "search" || !out.Components[0].Upgraded {
			t.Fatalf("custom search-db output = %+v", out)
		}
		if _, err := os.Stat(customSearchDB); err != nil {
			t.Fatalf("custom search db missing: %v", err)
		}
		if _, err := os.Stat(filepath.Join(customStateDir, "search.sqlite")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("default search.sqlite unexpectedly created: err=%v", err)
		}
	})
}

func TestDBMigrateCLI_PostgresSharedPoolAndComponentFilter(t *testing.T) {
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx := context.Background()

	res := runCLI(t, []string{"db", "status", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json"})
	if res.code != ExitOK {
		t.Fatalf("postgres status exit code = %d; stderr=%q", res.code, res.stderr)
	}
	status := decodeDBStatusJSON(t, res.stdout)
	if len(status.Components) != 3 {
		t.Fatalf("postgres status components = %d, want 3", len(status.Components))
	}
	for _, name := range []string{"blob", "collab", "search"} {
		component := requireDBStatusComponent(t, status, name)
		if component.Initialized || component.CurrentVersion != 0 {
			t.Fatalf("fresh postgres %s status = %+v, want uninitialized", name, component)
		}
	}
	if postgresMigrationTableExists(t, schemaDB) {
		t.Fatal("db status created erya_schema_migrations in PostgreSQL")
	}

	res = runCLI(t, []string{"db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--dry-run", "--json"})
	if res.code != ExitOK {
		t.Fatalf("postgres dry-run exit code = %d; stderr=%q", res.code, res.stderr)
	}
	dryRun := decodeDBMigrateJSON(t, res.stdout)
	if !dryRun.DryRun || dryRun.Upgraded {
		t.Fatalf("postgres dry-run output = %+v", dryRun)
	}
	if postgresMigrationTableExists(t, schemaDB) {
		t.Fatal("db migrate --dry-run created erya_schema_migrations in PostgreSQL")
	}

	strictOpts := postgresServerOptions(t.TempDir(), schemaDSN)
	strictOpts.AutoMigrate = false
	strictInst := newPostgresTestServerInstance(t, strictOpts)
	if _, err := strictInst.openCollabStore(ctx); !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("auto-migrate=false on empty schema err = %v, want ErrSchemaNotInitialized", err)
	}

	res = runCLI(t, []string{
		"db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN,
		"--components", "blob", "--json",
	})
	if res.code != ExitOK {
		t.Fatalf("postgres blob-only migrate exit code = %d; stderr=%q", res.code, res.stderr)
	}
	blobOnly := decodeDBMigrateJSON(t, res.stdout)
	if len(blobOnly.Components) != 1 || blobOnly.Components[0].Component != "blob" || !blobOnly.Components[0].Upgraded {
		t.Fatalf("blob-only migrate output = %+v", blobOnly)
	}

	res = runCLI(t, []string{"db", "status", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json"})
	if res.code != ExitOK {
		t.Fatalf("postgres partial status exit code = %d; stderr=%q", res.code, res.stderr)
	}
	partial := decodeDBStatusJSON(t, res.stdout)
	if !requireDBStatusComponent(t, partial, "blob").Initialized {
		t.Fatal("blob should be initialized after blob-only migration")
	}
	for _, name := range []string{"collab", "search"} {
		component := requireDBStatusComponent(t, partial, name)
		if component.Initialized || component.CurrentVersion != 0 {
			t.Fatalf("%s status after blob-only migrate = %+v, want uninitialized", name, component)
		}
	}

	res = runCLI(t, []string{"db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json"})
	if res.code != ExitOK {
		t.Fatalf("postgres full migrate exit code = %d; stderr=%q", res.code, res.stderr)
	}
	full := decodeDBMigrateJSON(t, res.stdout)
	if !full.Upgraded {
		t.Fatalf("postgres full migrate output = %+v, want upgraded=true", full)
	}
	if requireDBMigrateComponent(t, full, "blob").Upgraded {
		t.Fatal("blob should already be migrated and report upgraded=false")
	}
	for _, name := range []string{"collab", "search"} {
		if !requireDBMigrateComponent(t, full, name).Upgraded {
			t.Fatalf("%s should be migrated by full migrate", name)
		}
	}

	res = runCLI(t, []string{"db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json"})
	if res.code != ExitOK {
		t.Fatalf("postgres repeated migrate exit code = %d; stderr=%q", res.code, res.stderr)
	}
	if repeated := decodeDBMigrateJSON(t, res.stdout); repeated.Upgraded {
		t.Fatalf("postgres repeated migrate output = %+v, want upgraded=false", repeated)
	}

	opts := postgresServerOptions(t.TempDir(), schemaDSN)
	opts.AutoMigrate = false
	inst := newPostgresTestServerInstance(t, opts)
	t.Cleanup(inst.cleanupResources)
	cluster := newTestMemCluster(t)
	openAllTestServerStores(t, inst, cluster.Invoker())

	if _, err := schemaDB.ExecContext(ctx, `INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES ('blob', 2, 'future', 'deadbeef', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("inject future migration version: %v", err)
	}
	res = runCLI(t, []string{
		"db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN,
		"--components", "blob", "--json",
	})
	if res.code != ExitGeneral {
		t.Fatalf("postgres ahead migrate exit code = %d, want %d; stderr=%q", res.code, ExitGeneral, res.stderr)
	}
	if !strings.Contains(res.stderr, "SCHEMA_VERSION_AHEAD") {
		t.Fatalf("postgres ahead migrate stderr = %q, want SCHEMA_VERSION_AHEAD", res.stderr)
	}

	aheadInst := newPostgresTestServerInstance(t, opts)
	if err := aheadInst.openBlobStore(ctx); !errors.Is(err, dbmigrate.ErrSchemaVersionAhead) {
		t.Fatalf("auto-migrate=false openBlobStore on ahead schema err = %v, want ErrSchemaVersionAhead", err)
	}
}

func postgresMigrationTableExists(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var exists bool
	if err := db.QueryRowContext(context.Background(), `SELECT to_regclass('erya_schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("probe erya_schema_migrations: %v", err)
	}
	return exists
}

func TestDBMigrateCLI_FailsClosedWithProperExitCodes(t *testing.T) {
	t.Run("missing_postgres_dsn_is_usage", func(t *testing.T) {
		res := runCLI(t, []string{"db", "migrate", "--store", "postgresql", "--json"})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d; stderr=%q", res.code, ExitUsage, res.stderr)
		}
		if !strings.Contains(res.stderr, "postgres-dsn is required") {
			t.Fatalf("stderr = %q, want missing postgres-dsn message", res.stderr)
		}
	})

	t.Run("postgres_search_db_conflict_is_usage", func(t *testing.T) {
		res := runCLI(t, []string{
			"db", "status", "--store", "postgresql",
			"--postgres-dsn", "postgres://erya:topsecret@127.0.0.1:1/erya?sslmode=disable",
			"--search-db", filepath.Join(t.TempDir(), "search.sqlite"), "--json",
		})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d; stderr=%q", res.code, ExitUsage, res.stderr)
		}
		if !strings.Contains(res.stderr, "search-db cannot be combined") {
			t.Fatalf("stderr = %q, want search-db conflict message", res.stderr)
		}
		assertNoCredentialLeak(t, res, "topsecret")
	})

	t.Run("invalid_store_is_usage", func(t *testing.T) {
		res := runCLI(t, []string{"db", "status", "--store", "mysql", "--json"})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d; stderr=%q", res.code, ExitUsage, res.stderr)
		}
	})

	t.Run("ahead_version_and_checksum_drift_are_general_errors", func(t *testing.T) {
		stateDir := t.TempDir()
		res := runCLI(t, []string{
			"db", "migrate", "--store", "sqlite", "--state-dir", stateDir,
			"--components", "blob", "--json",
		})
		if res.code != ExitOK {
			t.Fatalf("initial migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}
		dbPath := filepath.Join(stateDir, "blobmeta.sqlite")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open blobmeta.sqlite: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES ('blob', 2, 'future', 'deadbeef', '2026-01-01T00:00:00Z')`); err != nil {
			_ = db.Close()
			t.Fatalf("inject future version: %v", err)
		}
		_ = db.Close()

		for _, args := range [][]string{
			{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--components", "blob", "--json"},
			{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--components", "blob", "--dry-run", "--json"},
		} {
			res = runCLI(t, args)
			if res.code != ExitGeneral {
				t.Fatalf("ahead migrate %v exit code = %d, want %d; stderr=%q", args, res.code, ExitGeneral, res.stderr)
			}
			if !strings.Contains(res.stderr, "SCHEMA_VERSION_AHEAD") {
				t.Fatalf("ahead migrate stderr = %q, want SCHEMA_VERSION_AHEAD", res.stderr)
			}
			var cliErr *CLIError
			if !errors.As(res.err, &cliErr) || cliErr.Code != ExitGeneral || cliErr.APICode != "SCHEMA_VERSION_AHEAD" {
				t.Fatalf("ahead migrate returned error = %+v, want ExitGeneral SCHEMA_VERSION_AHEAD", res.err)
			}
		}

		res = runCLI(t, []string{
			"db", "status", "--store", "sqlite", "--state-dir", stateDir,
			"--components", "blob", "--json",
		})
		if res.code != ExitOK {
			t.Fatalf("ahead status exit code = %d, want %d; stderr=%q", res.code, ExitOK, res.stderr)
		}
		aheadStatus := requireDBStatusComponent(t, decodeDBStatusJSON(t, res.stdout), "blob")
		if !aheadStatus.AheadOfBinary || aheadStatus.CurrentVersion != 2 || aheadStatus.TargetVersion != 1 || len(aheadStatus.PendingVersions) != 0 {
			t.Fatalf("ahead status = %+v, want ahead_of_binary=true current_version=2 target_version=1", aheadStatus)
		}

		driftDir := t.TempDir()
		res = runCLI(t, []string{
			"db", "migrate", "--store", "sqlite", "--state-dir", driftDir,
			"--components", "blob", "--json",
		})
		if res.code != ExitOK {
			t.Fatalf("drift initial migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}
		driftDB, err := sql.Open("sqlite", filepath.Join(driftDir, "blobmeta.sqlite"))
		if err != nil {
			t.Fatalf("open drift blobmeta.sqlite: %v", err)
		}
		if _, err := driftDB.Exec(`UPDATE erya_schema_migrations SET checksum = 'tampered' WHERE component = 'blob' AND version = 1`); err != nil {
			_ = driftDB.Close()
			t.Fatalf("tamper checksum: %v", err)
		}
		_ = driftDB.Close()

		res = runCLI(t, []string{
			"db", "migrate", "--store", "sqlite", "--state-dir", driftDir,
			"--components", "blob", "--json",
		})
		if res.code != ExitGeneral {
			t.Fatalf("checksum drift exit code = %d, want %d; stderr=%q", res.code, ExitGeneral, res.stderr)
		}
		if !strings.Contains(res.stderr, "MIGRATION_CHECKSUM_MISMATCH") {
			t.Fatalf("checksum drift stderr = %q, want MIGRATION_CHECKSUM_MISMATCH", res.stderr)
		}
		var cliErr *CLIError
		if !errors.As(res.err, &cliErr) || cliErr.Code != ExitGeneral || cliErr.APICode != "MIGRATION_CHECKSUM_MISMATCH" {
			t.Fatalf("checksum drift returned error = %+v, want ExitGeneral MIGRATION_CHECKSUM_MISMATCH", res.err)
		}
	})
}

func TestDBMigrateCLI_RedactsPasswordOnUnreachablePostgres(t *testing.T) {
	const password = "pg-s3cr3t-pass"
	const encodedPassword = "pg-s3cr3t%2Dpass"
	const dsn = "postgres://erya:" + encodedPassword + "@127.0.0.1:1/erya?sslmode=disable"

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "status_flag", args: []string{"db", "status", "--store", "postgresql", "--postgres-dsn", dsn, "--json"}},
		{name: "migrate_flag", args: []string{"db", "migrate", "--store", "postgresql", "--postgres-dsn", dsn, "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, tc.args)
			if res.code == ExitOK {
				t.Fatal("expected unreachable PostgreSQL DSN to fail")
			}
			if res.code == ExitUsage {
				t.Fatalf("unreachable DSN should be a general error, got usage: %s", res.stderr)
			}
			for _, secret := range []string{password, encodedPassword, dsn} {
				assertNoCredentialLeak(t, res, secret)
			}
		})
	}

	t.Run("env_dsn", func(t *testing.T) {
		t.Setenv(envServerStore, serverStorePostgres)
		t.Setenv(envServerPostgresDSN, dsn)
		res := runCLI(t, []string{"db", "status", "--json"})
		if res.code == ExitOK || res.code == ExitUsage {
			t.Fatalf("env unreachable DSN exit code = %d, want general error; stderr=%q", res.code, res.stderr)
		}
		for _, secret := range []string{password, encodedPassword, dsn} {
			assertNoCredentialLeak(t, res, secret)
		}
	})
}

func TestDBMigrateCLI_AutoMigrateFalseReadinessGate(t *testing.T) {
	t.Run("sqlite_uninitialized_fails_closed_then_succeeds_after_cli_migrate", func(t *testing.T) {
		stateDir := t.TempDir()
		res := runCLI(t, []string{
			"server", "--store", "sqlite", "--state-dir", stateDir,
			"--auto-migrate=false", "--disable-nib", "--listen", "127.0.0.1:0",
		})
		if res.code == ExitOK {
			t.Fatal("server --auto-migrate=false should fail closed on uninitialized SQLite state")
		}
		if !strings.Contains(res.stderr, "run 'erya db migrate' first") {
			t.Fatalf("server stderr = %q, want migrate hint", res.stderr)
		}
		assertNoSQLiteComponentFiles(t, stateDir)

		res = runCLI(t, []string{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--json"})
		if res.code != ExitOK {
			t.Fatalf("db migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}

		opts := sqliteServerOptions(stateDir)
		opts.AutoMigrate = false
		inst := newPostgresTestServerInstance(t, opts)
		t.Cleanup(inst.cleanupResources)
		cluster := newTestMemCluster(t)
		openAllTestServerStores(t, inst, cluster.Invoker())
	})

	t.Run("sqlite_ahead_fails_closed_without_auto_migrate", func(t *testing.T) {
		stateDir := t.TempDir()
		res := runCLI(t, []string{"db", "migrate", "--store", "sqlite", "--state-dir", stateDir, "--json"})
		if res.code != ExitOK {
			t.Fatalf("db migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}
		db, err := sql.Open("sqlite", filepath.Join(stateDir, "collab.sqlite"))
		if err != nil {
			t.Fatalf("open collab.sqlite: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES ('collab', 3, 'future', 'deadbeef', '2026-01-01T00:00:00Z')`); err != nil {
			_ = db.Close()
			t.Fatalf("inject future collab version: %v", err)
		}
		_ = db.Close()

		res = runCLI(t, []string{
			"server", "--store", "sqlite", "--state-dir", stateDir,
			"--auto-migrate=false", "--disable-nib", "--listen", "127.0.0.1:0",
		})
		if res.code != ExitGeneral {
			t.Fatalf("server exit code = %d, want %d; stderr=%q", res.code, ExitGeneral, res.stderr)
		}
		if !strings.Contains(res.stderr, "schema version is ahead of binary") {
			t.Fatalf("server stderr = %q, want schema ahead failure", res.stderr)
		}
	})
}

func TestDBMigrateCLI_Adversarial(t *testing.T) {
	t.Run("runs_without_valid_server_config_or_token", func(t *testing.T) {
		t.Setenv(envServer, "://bad-url")
		t.Setenv(envPrincipalKind, "invalid")
		stateDir := filepath.Join(t.TempDir(), "state")
		res := runCLI(t, []string{"db", "status", "--state-dir", stateDir, "--json"})
		if res.code != ExitOK {
			t.Fatalf("db status exit code = %d; stderr=%q", res.code, res.stderr)
		}
		res = runCLI(t, []string{"db", "migrate", "--state-dir", stateDir, "--json"})
		if res.code != ExitOK {
			t.Fatalf("db migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}
	})

	t.Run("invalid_components_rejected_without_touching_database", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "untouched")
		for _, args := range [][]string{
			{"db", "migrate", "--state-dir", stateDir, "--components", "blob,unknown", "--json"},
			{"db", "status", "--state-dir", stateDir, "--components", "", "--json"},
			{"db", "migrate", "--state-dir", stateDir, "--components", "blob,,search", "--json"},
		} {
			res := runCLI(t, args)
			if res.code != ExitUsage {
				t.Fatalf("args %v exit code = %d, want %d; stderr=%q", args, res.code, ExitUsage, res.stderr)
			}
			if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("invalid components created state dir %s: err=%v", stateDir, err)
			}
		}
	})

	t.Run("env_fallbacks_and_flag_precedence", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "env-state")
		envSearchDB := filepath.Join(t.TempDir(), "env-search.sqlite")
		t.Setenv(envServerStateDir, stateDir)
		t.Setenv(envServerStore, serverDefaultStore)
		t.Setenv(envJSON, "true")
		t.Setenv(envServerSearchDB, envSearchDB)

		res := runCLI(t, []string{"db", "migrate"})
		if res.code != ExitOK {
			t.Fatalf("env fallback migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}
		out := decodeDBMigrateJSON(t, res.stdout)
		if out.Store != serverDefaultStore || !out.Upgraded {
			t.Fatalf("env fallback migrate output = %+v", out)
		}
		if _, err := os.Stat(envSearchDB); err != nil {
			t.Fatalf("env search db missing: %v", err)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "search.sqlite")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("default search.sqlite unexpectedly created: err=%v", err)
		}

		t.Setenv(envServerStore, serverStorePostgres)
		t.Setenv(envServerPostgresDSN, "postgres://erya:envsecret@127.0.0.1:1/erya?sslmode=disable")
		flagStateDir := filepath.Join(t.TempDir(), "flag-state")
		res = runCLI(t, []string{
			"db", "status", "--store", "sqlite", "--state-dir", flagStateDir, "--json=false",
		})
		if res.code != ExitOK {
			t.Fatalf("flag precedence status exit code = %d; stderr=%q", res.code, res.stderr)
		}
		if !strings.Contains(res.stdout, "COMPONENT") || !strings.Contains(res.stdout, "blob") {
			t.Fatalf("flag precedence should render text table, got %q", res.stdout)
		}
		assertNoCredentialLeak(t, res, "envsecret")
	})

	t.Run("legacy_blob_sqlite_adopted_without_data_loss", func(t *testing.T) {
		stateDir := t.TempDir()
		dbPath := filepath.Join(stateDir, "blobmeta.sqlite")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open legacy blob db: %v", err)
		}
		if _, err := db.Exec(`CREATE TABLE blobs (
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
		)`); err != nil {
			_ = db.Close()
			t.Fatalf("create legacy blobs table: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO blobs (blob_id, space_path, visibility, filename, title, content_type, media_category, size_bytes, sha256, created_at_ns) VALUES ('legacy-1', '/', 'PUBLIC', 'a.txt', 'A', 'text/plain', 'document', 5, 'abc', 1)`); err != nil {
			_ = db.Close()
			t.Fatalf("insert legacy blob row: %v", err)
		}
		_ = db.Close()

		res := runCLI(t, []string{
			"db", "migrate", "--store", "sqlite", "--state-dir", stateDir,
			"--components", "blob", "--json",
		})
		if res.code != ExitOK {
			t.Fatalf("legacy blob migrate exit code = %d; stderr=%q", res.code, res.stderr)
		}

		checkDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("reopen legacy blob db: %v", err)
		}
		defer func() { _ = checkDB.Close() }()
		var count int
		if err := checkDB.QueryRow(`SELECT COUNT(*) FROM blobs WHERE blob_id = 'legacy-1'`).Scan(&count); err != nil {
			t.Fatalf("count legacy blobs: %v", err)
		}
		if count != 1 {
			t.Fatalf("legacy blob row count = %d, want 1", count)
		}
		var applied int
		if err := checkDB.QueryRow(`SELECT COUNT(*) FROM erya_schema_migrations WHERE component = 'blob' AND version = 1`).Scan(&applied); err != nil {
			t.Fatalf("count blob migration row: %v", err)
		}
		if applied != 1 {
			t.Fatalf("blob migration row count = %d, want 1", applied)
		}
	})
}
