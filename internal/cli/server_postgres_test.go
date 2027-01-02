package cli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/daprhost"
	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/spf13/cobra"
)

var forbiddenSQLiteAppFiles = map[string]struct{}{
	"erya-state.db":   {},
	"nib-kv-state.db": {},
	"blobmeta.sqlite": {},
	"collab.sqlite":   {},
	"search.sqlite":   {},
}

func newPostgresTestServerInstance(t *testing.T, opts serverOptions) *serverInstance {
	t.Helper()
	cmd := &cobra.Command{Use: "server"}
	cmd.SetErr(&bytes.Buffer{})
	return &serverInstance{
		cmd:     cmd,
		rt:      &Runtime{},
		opts:    opts,
		secrets: serverSecrets(opts),
	}
}

func postgresServerOptions(stateDir, dsn string) serverOptions {
	return serverOptions{
		ListenAddr:         "127.0.0.1:0",
		StateDir:           stateDir,
		Store:              serverStorePostgres,
		PostgresDSN:        dsn,
		AutoMigrate:        true,
		BootstrapAdmin:     serverDefaultBootstrapAdmin,
		EventPollInterval:  serverDefaultEventPoll,
		SearchPollInterval: serverDefaultSearchPoll,
		DisableNib:         true,
	}
}

func sqliteServerOptions(stateDir string) serverOptions {
	return serverOptions{
		ListenAddr:         "127.0.0.1:0",
		StateDir:           stateDir,
		Store:              serverDefaultStore,
		AutoMigrate:        true,
		BootstrapAdmin:     serverDefaultBootstrapAdmin,
		EventPollInterval:  serverDefaultEventPoll,
		SearchPollInterval: serverDefaultSearchPoll,
		DisableNib:         true,
	}
}

func newTestMemCluster(t *testing.T) *actorhost.MemCluster {
	t.Helper()
	cluster, err := actorhost.NewMemCluster(serverDefaultBootstrapAdmin)
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("MemCluster.Close: %v", closeErr)
		}
	})
	return cluster
}

func openAllTestServerStores(t *testing.T, inst *serverInstance, invoker relay.ActorInvoker) {
	t.Helper()
	ctx := context.Background()
	collabStore, err := inst.openCollabStore(ctx)
	if err != nil {
		t.Fatalf("openCollabStore: %v", err)
	}
	inst.collabStore = collabStore
	if err := inst.openBlobStore(ctx); err != nil {
		t.Fatalf("openBlobStore: %v", err)
	}
	backend, err := inst.openSearchBackend(ctx, invoker)
	if err != nil {
		t.Fatalf("openSearchBackend: %v", err)
	}
	if backend == nil {
		t.Fatal("openSearchBackend returned a nil backend")
	}
}

func assertNoSQLiteAppFiles(t *testing.T, stateDir string) {
	t.Helper()
	err := filepath.WalkDir(stateDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if _, forbidden := forbiddenSQLiteAppFiles[entry.Name()]; forbidden {
			t.Errorf("unexpected SQLite application file in PostgreSQL mode: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk state dir %s: %v", stateDir, err)
	}
}

func assertSQLiteAppFilesPresent(t *testing.T, stateDir string) {
	t.Helper()
	for _, name := range []string{"blobmeta.sqlite", "collab.sqlite", "search.sqlite"} {
		if _, err := os.Stat(filepath.Join(stateDir, name)); err != nil {
			t.Errorf("SQLite mode missing %s: %v", name, err)
		}
	}
}

func assertDaprPostgresManifests(t *testing.T, stateDir string) {
	t.Helper()
	componentsDir := filepath.Join(stateDir, "components")
	statestore, err := os.ReadFile(filepath.Join(componentsDir, "statestore.yaml"))
	if err != nil {
		t.Fatalf("read statestore.yaml: %v", err)
	}
	statestoreText := string(statestore)
	for _, want := range []string{"state.postgresql", "version: v2", "actorStateStore"} {
		if !strings.Contains(statestoreText, want) {
			t.Fatalf("statestore.yaml missing %q:\n%s", want, statestoreText)
		}
	}
	if strings.Contains(statestoreText, "state.sqlite") || strings.Contains(statestoreText, "erya-state.db") {
		t.Fatalf("statestore.yaml still references SQLite:\n%s", statestoreText)
	}
	nibStore, err := os.ReadFile(filepath.Join(componentsDir, "nib-statestore.yaml"))
	if err != nil {
		t.Fatalf("read nib-statestore.yaml: %v", err)
	}
	nibText := string(nibStore)
	for _, want := range []string{"state.postgresql", "version: v2", "nib_", "nib_metadata"} {
		if !strings.Contains(nibText, want) {
			t.Fatalf("nib-statestore.yaml missing %q:\n%s", want, nibText)
		}
	}
	for _, forbidden := range []string{"state.sqlite", "nib-kv-state.db"} {
		if strings.Contains(nibText, forbidden) {
			t.Fatalf("nib-statestore.yaml still references %q:\n%s", forbidden, nibText)
		}
	}
}

func TestServerPostgres_OpensAllStoresWithZeroSQLiteAppFiles(t *testing.T) {
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	stateDir := t.TempDir()
	if _, err := daprhost.NewManager(daprhost.Options{
		AppID:                 "erya-server",
		StateDir:              stateDir,
		Store:                 daprhost.StorePostgreSQL,
		PostgresConnectionStr: schemaDSN,
		EnableEmbeddedNib:     true,
	}); err != nil {
		t.Fatalf("daprhost.NewManager: %v", err)
	}
	assertDaprPostgresManifests(t, stateDir)

	opts := postgresServerOptions(stateDir, schemaDSN)
	inst := newPostgresTestServerInstance(t, opts)
	cluster := newTestMemCluster(t)
	openAllTestServerStores(t, inst, cluster.Invoker())
	inst.cleanupResources()
	assertNoSQLiteAppFiles(t, stateDir)
}

func TestServerPostgres_AutoMigrateFalseSucceedsAfterMigrateOnSQLiteAndPostgres(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		stateDir := t.TempDir()
		cluster := newTestMemCluster(t)

		migrateInst := newPostgresTestServerInstance(t, sqliteServerOptions(stateDir))
		openAllTestServerStores(t, migrateInst, cluster.Invoker())
		migrateInst.cleanupResources()

		strictOpts := sqliteServerOptions(stateDir)
		strictOpts.AutoMigrate = false
		strictInst := newPostgresTestServerInstance(t, strictOpts)
		openAllTestServerStores(t, strictInst, cluster.Invoker())
		strictInst.cleanupResources()
	})

	t.Run("postgres", func(t *testing.T) {
		_, schemaDSN := pgtest.OpenTestSchemaDB(t)
		stateDir := t.TempDir()
		cluster := newTestMemCluster(t)

		migrateInst := newPostgresTestServerInstance(t, postgresServerOptions(stateDir, schemaDSN))
		openAllTestServerStores(t, migrateInst, cluster.Invoker())
		migrateInst.cleanupResources()

		strictOpts := postgresServerOptions(stateDir, schemaDSN)
		strictOpts.AutoMigrate = false
		strictInst := newPostgresTestServerInstance(t, strictOpts)
		openAllTestServerStores(t, strictInst, cluster.Invoker())
		strictInst.cleanupResources()
		assertNoSQLiteAppFiles(t, stateDir)
	})
}

func TestServerPostgres_DefaultSQLiteModeRemainsUnchanged(t *testing.T) {
	cmd := newServerCmd(&Runtime{})
	if err := cmd.ParseFlags([]string{"--in-memory"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	opts, err := resolveServerOptions(cmd, func(string) string { return "" })
	if err != nil {
		t.Fatalf("resolveServerOptions: %v", err)
	}
	if opts.Store != serverDefaultStore {
		t.Fatalf("default store = %q, want %q", opts.Store, serverDefaultStore)
	}
	if !opts.AutoMigrate {
		t.Fatal("default auto-migrate = false, want true")
	}

	stateDir := t.TempDir()
	inst := newPostgresTestServerInstance(t, sqliteServerOptions(stateDir))
	cluster := newTestMemCluster(t)
	openAllTestServerStores(t, inst, cluster.Invoker())
	inst.cleanupResources()
	assertSQLiteAppFilesPresent(t, stateDir)
}

func TestServerPostgres_RejectsConflictingFlagsAndMissingDSN(t *testing.T) {
	const dsn = "postgres://u:p@127.0.0.1:1/erya"
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{
			name: "in_memory_with_postgresql",
			args: []string{"--in-memory", "--store", "postgresql", "--postgres-dsn", dsn},
		},
		{
			name: "in_memory_with_auto_migrate_false",
			args: []string{"--in-memory", "--auto-migrate=false"},
		},
		{
			name: "postgresql_with_search_db_flag",
			args: []string{"--store", "postgresql", "--postgres-dsn", dsn, "--search-db", "/tmp/erya-search.sqlite"},
		},
		{
			name: "postgresql_with_search_db_env",
			env: map[string]string{
				envServerStore:       "postgresql",
				envServerPostgresDSN: dsn,
				envServerSearchDB:    "/tmp/erya-search.sqlite",
			},
		},
		{
			name: "postgresql_missing_dsn",
			args: []string{"--store", "postgresql"},
		},
		{
			name: "postgresql_blank_dsn",
			args: []string{"--store", "postgresql", "--postgres-dsn", "   "},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			serverAssertUsage(t, tc.args)
		})
	}
}

func TestServerPostgres_AutoMigrateFalseFailsClosedWithHintOnUninitializedDB(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		stateDir := t.TempDir()
		res := runCLI(t, []string{
			"server",
			"--store", "sqlite",
			"--state-dir", stateDir,
			"--auto-migrate=false",
			"--disable-nib",
			"--listen", "127.0.0.1:0",
		})
		if res.code == ExitOK {
			t.Fatal("expected uninitialized SQLite database to fail closed")
		}
		if !strings.Contains(res.stderr, "run 'erya db migrate' first") {
			t.Fatalf("stderr missing migrate hint: %q", res.stderr)
		}
		assertNoSQLiteAppFiles(t, stateDir)
	})

	t.Run("sqlite_skips_creating_empty_state_dir", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "nested", "state")
		res := runCLI(t, []string{
			"server",
			"--store", "sqlite",
			"--state-dir", stateDir,
			"--auto-migrate=false",
			"--disable-nib",
			"--listen", "127.0.0.1:0",
		})
		if res.code == ExitOK {
			t.Fatal("expected uninitialized SQLite database to fail closed")
		}
		if !strings.Contains(res.stderr, "run 'erya db migrate' first") {
			t.Fatalf("stderr missing migrate hint: %q", res.stderr)
		}
		if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("auto-migrate=false created empty state dir %s: err=%v", stateDir, err)
		}
	})

	t.Run("search_auto_migrate_false_skips_creating_empty_dir", func(t *testing.T) {
		stateDir := t.TempDir()
		cluster := newTestMemCluster(t)
		ctx := context.Background()

		inst := newPostgresTestServerInstance(t, sqliteServerOptions(stateDir))
		collabStore, err := inst.openCollabStore(ctx)
		if err != nil {
			t.Fatalf("openCollabStore: %v", err)
		}
		inst.collabStore = collabStore
		if err := inst.openBlobStore(ctx); err != nil {
			t.Fatalf("openBlobStore: %v", err)
		}
		inst.cleanupResources()

		strictOpts := sqliteServerOptions(stateDir)
		strictOpts.AutoMigrate = false
		strictOpts.SearchDB = filepath.Join(stateDir, "nested", "search.sqlite")
		strictInst := newPostgresTestServerInstance(t, strictOpts)
		_, err = strictInst.openSearchBackend(ctx, cluster.Invoker())
		if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
			t.Fatalf("openSearchBackend err = %v, want ErrSchemaNotInitialized", err)
		}
		wrapped := strictInst.wrapError("failed to open search backend", err)
		if !strings.Contains(wrapped.Error(), "run 'erya db migrate' first") {
			t.Fatalf("wrapped error missing migrate hint: %q", wrapped.Error())
		}
		if _, statErr := os.Stat(filepath.Dir(strictOpts.SearchDB)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("auto-migrate=false created empty search dir: err=%v", statErr)
		}
	})

	t.Run("postgres", func(t *testing.T) {
		_, schemaDSN := pgtest.OpenTestSchemaDB(t)
		stateDir := t.TempDir()
		res := runCLI(t, []string{
			"server",
			"--store", "postgresql",
			"--postgres-dsn", schemaDSN,
			"--state-dir", stateDir,
			"--auto-migrate=false",
			"--disable-nib",
			"--listen", "127.0.0.1:0",
		})
		if res.code == ExitOK {
			t.Fatal("expected uninitialized PostgreSQL schema to fail closed")
		}
		if !strings.Contains(res.stderr, "run 'erya db migrate' first") {
			t.Fatalf("stderr missing migrate hint: %q", res.stderr)
		}
		assertNoSQLiteAppFiles(t, stateDir)
	})
}

func TestServerPostgres_RedactsPasswordInErrorsAndLogs(t *testing.T) {
	const password = "s3cr3t-pg-pass"
	const encodedPassword = "s3cr3t%2Dpg%2Dpass"
	const dsn = "postgres://erya:" + encodedPassword + "@127.0.0.1:1/erya?sslmode=disable"

	inst := newPostgresTestServerInstance(t, postgresServerOptions(t.TempDir(), dsn))
	partialErr := errors.New("dial failed password=" + password + " encoded=" + encodedPassword + " dsn=" + dsn)
	wrapped := inst.wrapError("failed to open collaboration store", partialErr)
	for _, secret := range []string{password, encodedPassword, dsn} {
		if strings.Contains(wrapped.Error(), secret) {
			t.Fatalf("wrapError leaked %q: %s", secret, wrapped.Error())
		}
	}

	var logBuf bytes.Buffer
	cmd := &cobra.Command{Use: "server"}
	cmd.SetErr(&logBuf)
	inst.cmd = cmd
	if _, err := (serverDaprLogWriter{inst: inst}).Write(
		[]byte("dapr dial password=" + password + " encoded=" + encodedPassword),
	); err != nil {
		t.Fatalf("serverDaprLogWriter.Write: %v", err)
	}
	if strings.Contains(logBuf.String(), password) || strings.Contains(logBuf.String(), encodedPassword) {
		t.Fatalf("dapr log writer leaked password: %q", logBuf.String())
	}
	if strings.Contains(inst.sanitize("password="+password+" encoded="+encodedPassword), password) ||
		strings.Contains(inst.sanitize("password="+password+" encoded="+encodedPassword), encodedPassword) {
		t.Fatal("sanitize leaked password material")
	}

	res := runCLI(t, []string{
		"server",
		"--store", "postgresql",
		"--postgres-dsn", dsn,
		"--state-dir", t.TempDir(),
		"--disable-nib",
		"--listen", "127.0.0.1:0",
	})
	if res.code == ExitOK {
		t.Fatal("expected unreachable PostgreSQL DSN to fail")
	}
	for _, secret := range []string{password, encodedPassword, dsn} {
		assertNoCredentialLeak(t, res, secret)
	}
}

type countingBlobStore struct {
	blob.BlobStore
	closes int
}

func (s *countingBlobStore) Close() error {
	s.closes++
	return s.BlobStore.Close()
}

type countingCollabStore struct {
	collab.Store
	closes int
}

func (s *countingCollabStore) Close() error {
	s.closes++
	return s.Store.Close()
}

type countingSearchBackend struct {
	search.ProjectionBackend
	closes int
}

func (b *countingSearchBackend) Close() error {
	b.closes++
	return b.ProjectionBackend.Close()
}

func TestServerPostgresWiring_Adversarial(t *testing.T) {
	t.Run("cleanup_resources_closes_stores_on_partial_init_failure", func(t *testing.T) {
		stateDir := t.TempDir()
		opts := sqliteServerOptions(stateDir)
		blocked := filepath.Join(stateDir, "blocked")
		if err := os.WriteFile(blocked, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write blocked file: %v", err)
		}
		opts.SearchDB = filepath.Join(blocked, "search.sqlite")
		inst := newPostgresTestServerInstance(t, opts)
		cluster := newTestMemCluster(t)
		ctx := context.Background()

		collabStore, err := inst.openCollabStore(ctx)
		if err != nil {
			t.Fatalf("openCollabStore: %v", err)
		}
		spyCollab := &countingCollabStore{Store: collabStore}
		inst.collabStore = spyCollab
		if err := inst.openBlobStore(ctx); err != nil {
			t.Fatalf("openBlobStore: %v", err)
		}
		spyBlob := &countingBlobStore{BlobStore: inst.blobStore}
		inst.blobStore = spyBlob

		if _, err := inst.openSearchBackend(ctx, cluster.Invoker()); err == nil {
			t.Fatal("expected search backend to fail when its parent path is a regular file")
		}
		inst.cleanupResources()
		if spyCollab.closes != 1 || spyBlob.closes != 1 {
			t.Fatalf("cleanup close counts = collab:%d blob:%d, want 1/1", spyCollab.closes, spyBlob.closes)
		}
		if inst.collabStore != nil || inst.blobStore != nil || inst.backend != nil {
			t.Fatalf("cleanup left stores set: collab=%v blob=%v backend=%v",
				inst.collabStore != nil, inst.blobStore != nil, inst.backend != nil)
		}
	})

	t.Run("cleanup_closes_search_backend_when_present", func(t *testing.T) {
		stateDir := t.TempDir()
		inst := newPostgresTestServerInstance(t, sqliteServerOptions(stateDir))
		cluster := newTestMemCluster(t)
		openAllTestServerStores(t, inst, cluster.Invoker())
		spyBackend := &countingSearchBackend{ProjectionBackend: inst.backend}
		inst.backend = spyBackend
		inst.cleanupResources()
		if spyBackend.closes != 1 {
			t.Fatalf("search backend close count = %d, want 1", spyBackend.closes)
		}
	})

	t.Run("env_fallback_and_flag_precedence_with_redaction", func(t *testing.T) {
		const envDSN = "postgres://envuser:env-secret-pw@127.0.0.1:1/erya"
		const flagDSN = "postgres://flaguser:flag-secret-pw@127.0.0.1:1/erya"
		t.Setenv(envServerStore, "postgresql")
		t.Setenv(envServerPostgresDSN, envDSN)
		t.Setenv(envServerAutoMigrate, "false")

		cmd := newServerCmd(&Runtime{})
		if err := cmd.ParseFlags([]string{"--disable-nib"}); err != nil {
			t.Fatalf("ParseFlags env: %v", err)
		}
		envOpts, err := resolveServerOptions(cmd, os.Getenv)
		if err != nil {
			t.Fatalf("resolveServerOptions env: %v", err)
		}
		if envOpts.Store != serverStorePostgres || envOpts.PostgresDSN != envDSN || envOpts.AutoMigrate {
			t.Fatalf("env resolution = store:%q dsn:%q auto:%v", envOpts.Store, envOpts.PostgresDSN, envOpts.AutoMigrate)
		}
		envInst := newPostgresTestServerInstance(t, envOpts)
		if strings.Contains(envInst.sanitize("leak env-secret-pw"), "env-secret-pw") {
			t.Fatal("env DSN password not redacted from sanitize")
		}

		overrideCmd := newServerCmd(&Runtime{})
		if err := overrideCmd.ParseFlags([]string{
			"--store", "postgresql",
			"--postgres-dsn", flagDSN,
			"--auto-migrate=true",
			"--disable-nib",
		}); err != nil {
			t.Fatalf("ParseFlags override: %v", err)
		}
		flagOpts, err := resolveServerOptions(overrideCmd, os.Getenv)
		if err != nil {
			t.Fatalf("resolveServerOptions override: %v", err)
		}
		if flagOpts.Store != serverStorePostgres || flagOpts.PostgresDSN != flagDSN || !flagOpts.AutoMigrate {
			t.Fatalf("flag override = store:%q dsn:%q auto:%v", flagOpts.Store, flagOpts.PostgresDSN, flagOpts.AutoMigrate)
		}
		flagInst := newPostgresTestServerInstance(t, flagOpts)
		if strings.Contains(flagInst.sanitize("leak flag-secret-pw"), "flag-secret-pw") {
			t.Fatal("flag DSN password not redacted from sanitize")
		}
	})

	t.Run("wrapped_schema_errors_carry_migrate_hint", func(t *testing.T) {
		inst := newPostgresTestServerInstance(t, sqliteServerOptions(t.TempDir()))
		for _, cause := range []error{
			dbmigrate.ErrSchemaNotInitialized,
			dbmigrate.ErrSchemaUpgradeRequired,
		} {
			err := inst.wrapError("failed to open store", cause)
			if !strings.Contains(err.Error(), "run 'erya db migrate' first") {
				t.Fatalf("wrapError(%v) = %q, missing migrate hint", cause, err.Error())
			}
		}
		other := inst.wrapError("failed to open store", errors.New("boom"))
		if strings.Contains(other.Error(), "run 'erya db migrate' first") {
			t.Fatalf("unrelated error gained migrate hint: %q", other.Error())
		}
	})

	t.Run("sanitize_error_preserves_partial_password_redaction", func(t *testing.T) {
		const dsn = "postgres://u:pw%2Fwith%2Bchars@127.0.0.1:1/erya"
		inst := newPostgresTestServerInstance(t, postgresServerOptions(t.TempDir(), dsn))
		sanitized := inst.sanitize("failed: pw/with+chars and pw%2Fwith%2Bchars and " + dsn)
		for _, secret := range []string{"pw/with+chars", "pw%2Fwith%2Bchars", dsn} {
			if strings.Contains(sanitized, secret) {
				t.Fatalf("sanitize leaked %q: %q", secret, sanitized)
			}
		}
	})
}

func TestServerPostgres_ErrorSanitizeHelperMatchesPgutil(t *testing.T) {
	const dsn = "postgres://u:topsecret@127.0.0.1:1/erya"
	inst := newPostgresTestServerInstance(t, postgresServerOptions(t.TempDir(), dsn))
	got := inst.sanitize("echo topsecret")
	if got == "" || strings.Contains(got, "topsecret") {
		t.Fatalf("sanitize result = %q, want redacted", got)
	}
	want := pgutil.SanitizeError(errors.New("echo topsecret"), dsn).Error()
	if got != want {
		t.Fatalf("sanitize = %q, want pgutil.SanitizeError %q", got, want)
	}
}
