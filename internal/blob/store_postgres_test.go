package blob_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
)

func TestBlobPostgresStore(t *testing.T) {
	t.Run("blob_postgres_store_put_stage_stat_open_and_zero_sqlite_file", testBlobPostgresPutStageStatOpen)
	t.Run("blob_postgres_dedup_bytes_scope_metadata_and_canceled_insert", testBlobPostgresDedupAndCanceledInsert)
	t.Run("blob_postgres_auto_migrate_false_and_check_ready", testBlobPostgresAutoMigrateFalse)
}

func TestBlobSQLiteAutoMigrateFalseAndLegacyAdoption(t *testing.T) {
	t.Parallel()
	migrations := blob.Migrations()
	if len(migrations) != 1 || migrations[0].Version != 1 || migrations[0].Name == "" {
		t.Fatalf("Migrations() = %+v, want one named v1 migration", migrations)
	}
	sqliteDDL := strings.Join(migrations[0].UpSQLite, "\n")
	postgresDDL := strings.Join(migrations[0].UpPostgres, "\n")
	if !strings.Contains(sqliteDDL, "CREATE TABLE IF NOT EXISTS blobs") ||
		!strings.Contains(sqliteDDL, "size_bytes INTEGER NOT NULL") ||
		!strings.Contains(sqliteDDL, "created_at_ns INTEGER NOT NULL") {
		t.Fatalf("SQLite DDL = %q", sqliteDDL)
	}
	if !strings.Contains(postgresDDL, "CREATE TABLE IF NOT EXISTS blobs") ||
		!strings.Contains(postgresDDL, "blob_id TEXT PRIMARY KEY") ||
		!strings.Contains(postgresDDL, "size_bytes BIGINT NOT NULL") ||
		!strings.Contains(postgresDDL, "created_at_ns BIGINT NOT NULL") {
		t.Fatalf("PostgreSQL DDL = %q", postgresDDL)
	}

	falseVal := false
	emptyDir := t.TempDir()
	opened, err := blob.OpenStoreWithOptions(context.Background(), blob.StoreOptions{
		StateDir: emptyDir, Backend: blob.BackendSQLite, AutoMigrate: &falseVal,
	})
	if opened != nil {
		_ = opened.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("AutoMigrate=false on empty dir err = %v, want ErrSchemaNotInitialized", err)
	}
	assertNoSQLiteMetadataFile(t, emptyDir)

	defaultDir := t.TempDir()
	//nolint:staticcheck // exercises the documented nil-context fallback
	defaultStore, err := blob.OpenStoreWithOptions(nil, blob.StoreOptions{StateDir: defaultDir})
	if err != nil {
		t.Fatalf("OpenStoreWithOptions(nil ctx, default backend): %v", err)
	}
	putTestBlob(t, defaultStore, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/source", Filename: "default.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	})
	if err := defaultStore.Close(); err != nil {
		t.Fatalf("Close default backend store: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(defaultDir, "blobmeta.sqlite")); statErr != nil {
		t.Fatalf("default backend must create blobmeta.sqlite: %v", statErr)
	}

	legacyDir := t.TempDir()
	legacyMeta := seedLegacySQLiteBlob(t, legacyDir)
	adopted := openTestBlobStore(t, legacyDir)
	gotLegacy, err := adopted.Stat(t.Context(), legacyMeta.BlobID)
	if err != nil {
		t.Fatalf("Stat legacy blob after adoption: %v", err)
	}
	if !gotLegacy.CreatedAt.Equal(legacyMeta.CreatedAt) {
		t.Fatalf("legacy CreatedAt = %v, want %v", gotLegacy.CreatedAt, legacyMeta.CreatedAt)
	}
	gotLegacy.CreatedAt = legacyMeta.CreatedAt
	if gotLegacy != legacyMeta {
		t.Fatalf("legacy metadata after adoption = %+v, want %+v", gotLegacy, legacyMeta)
	}
	assertStoredBytes(t, adopted, legacyMeta.BlobID, []byte(storePDF))
	newMeta := putTestBlob(t, adopted, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/new", Filename: "new.pdf", Visibility: domain.VisibilityPrivate, MaxBytes: 4096,
	})
	if err := adopted.Close(); err != nil {
		t.Fatalf("close adopted store: %v", err)
	}

	reopened, err := blob.OpenStoreWithOptions(t.Context(), blob.StoreOptions{StateDir: legacyDir, AutoMigrate: &falseVal})
	if err != nil {
		t.Fatalf("AutoMigrate=false reopen after legacy adoption: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	for _, want := range []blob.BlobMeta{legacyMeta, newMeta} {
		got, statErr := reopened.Stat(t.Context(), want.BlobID)
		if statErr != nil {
			t.Fatalf("Stat(%q) after adoption reopen: %v", want.BlobID, statErr)
		}
		if !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("Stat(%q).CreatedAt after adoption reopen = %v, want %v", want.BlobID, got.CreatedAt, want.CreatedAt)
		}
		got.CreatedAt = want.CreatedAt
		if got != want {
			t.Fatalf("Stat(%q) after adoption reopen = %+v, want %+v", want.BlobID, got, want)
		}
	}
}

func TestBlobOpenStoreWithOptionsFailsClosedBeforeMkdirAndRedactsDSN(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	for _, tc := range []struct {
		name string
		opts blob.StoreOptions
	}{
		{"empty_state_dir", blob.StoreOptions{Backend: blob.BackendSQLite}},
		{"invalid_backend", blob.StoreOptions{StateDir: filepath.Join(parent, "invalid-backend"), Backend: "mysql"}},
		{"postgres_missing_dsn", blob.StoreOptions{StateDir: filepath.Join(parent, "missing-dsn"), Backend: blob.BackendPostgres}},
		{"postgres_blank_dsn", blob.StoreOptions{StateDir: filepath.Join(parent, "blank-dsn"), Backend: blob.BackendPostgres, PostgresDSN: "  \t "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened, err := blob.OpenStoreWithOptions(context.Background(), tc.opts)
			if opened != nil || err == nil {
				t.Fatalf("OpenStoreWithOptions = (%v, %v), want fail-closed error", opened, err)
			}
			if tc.opts.StateDir != "" {
				if _, statErr := os.Stat(tc.opts.StateDir); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("invalid options created state dir %q, stat err = %v", tc.opts.StateDir, statErr)
				}
			}
		})
	}

	for _, tc := range []struct {
		name   string
		dsn    string
		secret string
	}{
		{"url_unreachable_redacts_password", "postgres://erya:stage10-secret-url@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1", "stage10-secret-url"},
		{"libpq_unreachable_redacts_password", "host=127.0.0.1 port=1 user=erya password=stage10-secret-libpq dbname=erya connect_timeout=1 sslmode=disable", "stage10-secret-libpq"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := filepath.Join(t.TempDir(), "pg-state")
			opened, err := blob.OpenStoreWithOptions(context.Background(), blob.StoreOptions{
				StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: tc.dsn,
			})
			if opened != nil || err == nil {
				t.Fatalf("OpenStoreWithOptions unreachable PG = (%v, %v), want error", opened, err)
			}
			if strings.Contains(err.Error(), tc.secret) || strings.Contains(err.Error(), tc.dsn) {
				t.Fatalf("error leaked PostgreSQL credentials: %v", err)
			}
			assertNoSQLiteMetadataFile(t, stateDir)
			recovery, recoveryErr := blob.OpenStore(stateDir)
			if recoveryErr != nil {
				t.Fatalf("failed PostgreSQL open leaked store lock: %v", recoveryErr)
			}
			if closeErr := recovery.Close(); closeErr != nil {
				t.Fatalf("close recovery store: %v", closeErr)
			}
		})
	}
}

func TestBlobPostgresStore_Adversarial(t *testing.T) {
	// Probe 1 (sibling-method interference): close_contract drives Put, CreateUploadStage,
	// CommitUploadStage, Stat, Open, and Close in one store lifecycle.
	// Probe 2 (key/space collision): concurrent_put_same_sha256 shares one SHA-256
	// backing file across distinct scoped metadata rows without error.
	// Probe 3 (weak oracle): blob_postgres_store_put_stage_stat_open_and_zero_sqlite_file
	// inspects PostgreSQL BIGINT column types and migration rows directly.
	// Probe 4 (fault-rollback pollution): blob_postgres_dedup_bytes_scope_metadata_and_canceled_insert
	// cancels metadata insertion after backing-file dedup and verifies bytes survive.
	// Probe 5 (external seam): every PostgreSQL subtest uses the production
	// OpenStoreWithOptions path over pgtest.OpenTestSchemaDB.
	t.Run("concurrent_put_same_sha256", testBlobPostgresConcurrentPutSameSHA)
	t.Run("close_contract", testBlobPostgresCloseContract)
}

func testBlobPostgresPutStageStatOpen(t *testing.T) {
	stateDir := t.TempDir()
	store, db := openPostgresBlobStoreForTest(t, stateDir)
	assertNoSQLiteMetadataFile(t, stateDir)

	for _, column := range []string{"size_bytes", "created_at_ns"} {
		if got := postgresColumnType(t, db, "blobs", column); got != "bigint" {
			t.Fatalf("blobs.%s PostgreSQL type = %q, want bigint", column, got)
		}
	}
	var applied int
	if err := db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM erya_schema_migrations WHERE component = $1 AND version = 1`,
		string(dbmigrate.ComponentBlob)).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("blob migration row count = %d, err = %v; want 1", applied, err)
	}

	pdf := putTestBlob(t, store, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/source", Filename: "report.pdf", Title: "Report",
		Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	})
	if pdf.BlobID == "" || pdf.ContentType != "application/pdf" || pdf.MediaCategory != domain.MediaDocument ||
		pdf.SizeBytes != int64(len(storePDF)) || pdf.CreatedAt.IsZero() {
		t.Fatalf("Put pdf metadata = %+v", pdf)
	}

	markdown := "# 依据\n\nSee notes.\n"
	md, err := uploadViaBlobStage(t, store, markdown, blob.UploadOptions{
		SpacePath: "/media", Filename: "notes.md", Title: "Notes",
		Visibility: domain.VisibilityPrivate, MaxBytes: 4096,
	})
	if err != nil {
		t.Fatalf("CommitUploadStage markdown: %v", err)
	}
	if md.ContentType != "text/markdown; charset=utf-8" || md.MediaCategory != domain.MediaDocument ||
		md.SizeBytes != int64(len(markdown)) || md.CreatedAt.IsZero() {
		t.Fatalf("CommitUploadStage markdown metadata = %+v", md)
	}

	spoofed, err := uploadViaBlobStage(t, store, "const spoofed = true;", blob.UploadOptions{
		SpacePath: "/media", Filename: "spoofed.pdf", Title: "Spoofed",
		Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	})
	if !errors.Is(err, blob.ErrUnsupportedMediaType) || spoofed.BlobID != "" {
		t.Fatalf("spoofed stage CommitUploadStage = (%+v, %v), want unsupported media type", spoofed, err)
	}
	if entries := blobStorageEntries(t, stateDir); len(entries) != 2 {
		t.Fatalf("blob storage entries = %v, want exactly pdf and markdown backing files", entries)
	}

	for _, want := range []blob.BlobMeta{pdf, md} {
		got, statErr := store.Stat(t.Context(), want.BlobID)
		if statErr != nil {
			t.Fatalf("Stat(%q): %v", want.BlobID, statErr)
		}
		if !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("Stat(%q).CreatedAt = %v, want %v", want.BlobID, got.CreatedAt, want.CreatedAt)
		}
		got.CreatedAt = want.CreatedAt
		if got != want {
			t.Fatalf("Stat(%q) = %+v, want %+v", want.BlobID, got, want)
		}
	}
	assertStoredBytes(t, store, pdf.BlobID, []byte(storePDF))
	assertStoredBytes(t, store, md.BlobID, []byte(markdown))
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteMetadataFile(t, stateDir)
}

func testBlobPostgresDedupAndCanceledInsert(t *testing.T) {
	stateDir := t.TempDir()
	store, db := openPostgresBlobStoreForTest(t, stateDir)
	data := []byte(storePDF)
	public := putTestBlob(t, store, data, blob.UploadOptions{
		SpacePath: "/public", Visibility: domain.VisibilityPublic,
		Filename: "public.pdf", Title: "Public title", MaxBytes: 4096,
	})
	vault := putTestBlob(t, store, data, blob.UploadOptions{
		SpacePath: "/vault", Visibility: domain.VisibilityPrivate,
		Filename: "vault.pdf", Title: "Vault title", MaxBytes: 4096,
	})
	if public.BlobID == vault.BlobID || public.SpacePath == vault.SpacePath || public.Visibility == vault.Visibility ||
		public.Filename == vault.Filename || public.Title == vault.Title {
		t.Fatalf("dedup uploads did not keep independent metadata: public=%+v vault=%+v", public, vault)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	assertStorageEntries(t, stateDir, []string{hash})

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	canceledMeta, err := store.Put(canceledCtx, bytes.NewReader(data), blob.UploadOptions{
		SpacePath: "/canceled", Filename: "canceled.pdf", Title: "Canceled",
		Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	})
	if err == nil || canceledMeta.BlobID != "" {
		t.Fatalf("canceled duplicate Put = (%+v, %v), want error and empty BlobID", canceledMeta, err)
	}
	var rows int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM blobs`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("blobs row count after canceled Put = %d, err = %v; want 2", rows, err)
	}
	assertStorageEntries(t, stateDir, []string{hash})
	for _, want := range []blob.BlobMeta{public, vault} {
		got, statErr := store.Stat(t.Context(), want.BlobID)
		if statErr != nil || !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("Stat(%q) after canceled Put = (%+v, %v), want %+v", want.BlobID, got, statErr, want)
		}
		got.CreatedAt = want.CreatedAt
		if got != want {
			t.Fatalf("Stat(%q) after canceled Put = %+v, want %+v", want.BlobID, got, want)
		}
		assertStoredBytes(t, store, want.BlobID, data)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteMetadataFile(t, stateDir)
}

func testBlobPostgresAutoMigrateFalse(t *testing.T) {
	stateDir := t.TempDir()
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	falseVal := false
	opened, err := blob.OpenStoreWithOptions(t.Context(), blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN, AutoMigrate: &falseVal,
	})
	if opened != nil {
		_ = opened.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("AutoMigrate=false on empty PG schema err = %v, want ErrSchemaNotInitialized", err)
	}
	for _, table := range []string{"erya_schema_migrations", "blobs"} {
		var exists bool
		if err := db.QueryRowContext(t.Context(), `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("probe table %s: %v", table, err)
		}
		if exists {
			t.Fatalf("AutoMigrate=false created table %s", table)
		}
	}
	assertNoSQLiteMetadataFile(t, stateDir)

	store := openBlobStoreWithOptions(t, blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN,
	})
	meta := putTestBlob(t, store, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/source", Filename: "ready.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	})
	if err := store.Close(); err != nil {
		t.Fatalf("Close initialized store: %v", err)
	}
	reopened, err := blob.OpenStoreWithOptions(t.Context(), blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN, AutoMigrate: &falseVal,
	})
	if err != nil {
		t.Fatalf("AutoMigrate=false after initialization: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if _, err := reopened.Stat(t.Context(), meta.BlobID); err != nil {
		t.Fatalf("Stat after AutoMigrate=false reopen: %v", err)
	}
	assertNoSQLiteMetadataFile(t, stateDir)
}

func testBlobPostgresConcurrentPutSameSHA(t *testing.T) {
	stateDir := t.TempDir()
	store, db := openPostgresBlobStoreForTest(t, stateDir)
	data := []byte(storePDF)
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	const workers = 8
	var wg sync.WaitGroup
	metas := make([]blob.BlobMeta, workers)
	errs := make([]error, workers)
	for worker := range workers {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			visibility := domain.VisibilityInternal
			if index%2 == 1 {
				visibility = domain.VisibilityPrivate
			}
			metas[index], errs[index] = store.Put(t.Context(), bytes.NewReader(data), blob.UploadOptions{
				SpacePath:  fmt.Sprintf("/space/%d", index),
				Visibility: visibility,
				Filename:   fmt.Sprintf("shared-%d.pdf", index),
				Title:      fmt.Sprintf("Shared %d", index),
				MaxBytes:   4096,
			})
		}(worker)
	}
	wg.Wait()
	seen := make(map[string]struct{}, workers)
	for index := range workers {
		if errs[index] != nil {
			t.Fatalf("concurrent Put %d: %v", index, errs[index])
		}
		meta := metas[index]
		if meta.BlobID == "" {
			t.Fatalf("concurrent Put %d returned empty BlobID", index)
		}
		if _, duplicate := seen[meta.BlobID]; duplicate {
			t.Fatalf("concurrent Put reused BlobID %q", meta.BlobID)
		}
		seen[meta.BlobID] = struct{}{}
		if meta.SpacePath != fmt.Sprintf("/space/%d", index) || meta.Filename != fmt.Sprintf("shared-%d.pdf", index) ||
			meta.Title != fmt.Sprintf("Shared %d", index) {
			t.Fatalf("concurrent Put %d metadata = %+v", index, meta)
		}
		got, err := store.Stat(t.Context(), meta.BlobID)
		if err != nil || !got.CreatedAt.Equal(meta.CreatedAt) || got.SpacePath != meta.SpacePath ||
			got.Filename != meta.Filename || got.Title != meta.Title || got.Visibility != meta.Visibility {
			t.Fatalf("Stat(%q) after concurrent Put = (%+v, %v), want %+v", meta.BlobID, got, err, meta)
		}
		assertStoredBytes(t, store, meta.BlobID, data)
	}
	assertStorageEntries(t, stateDir, []string{hash})
	var rows int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM blobs`).Scan(&rows); err != nil || rows != workers {
		t.Fatalf("blobs row count = %d, err = %v; want %d", rows, err, workers)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoSQLiteMetadataFile(t, stateDir)
}

func testBlobPostgresCloseContract(t *testing.T) {
	stateDir := t.TempDir()
	store, _ := openPostgresBlobStoreForTest(t, stateDir)
	meta := putTestBlob(t, store, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/source", Filename: "kept.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	})
	stager, ok := store.(blob.UploadStager)
	if !ok {
		t.Fatal("production blob store does not implement UploadStager")
	}
	stage, err := stager.CreateUploadStage()
	if err != nil {
		t.Fatalf("CreateUploadStage: %v", err)
	}
	if _, err := io.WriteString(stage, storePDF); err != nil {
		t.Fatalf("write stage: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := store.Put(t.Context(), bytes.NewReader([]byte(storePDF)), blob.UploadOptions{
		SpacePath: "/source", Filename: "after-close.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	}); err == nil {
		t.Fatal("Put after Close succeeded, want error")
	}
	if _, err := stager.CreateUploadStage(); err == nil {
		t.Fatal("CreateUploadStage after Close succeeded, want error")
	}
	if _, err := stager.CommitUploadStage(t.Context(), stage, blob.UploadOptions{
		SpacePath: "/source", Filename: "committed.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	}); err == nil {
		t.Fatal("CommitUploadStage after Close succeeded, want error")
	}
	if _, err := store.Stat(t.Context(), meta.BlobID); !errors.Is(err, blob.ErrBlobNotFound) {
		t.Fatalf("Stat after Close = %v, want ErrBlobNotFound", err)
	}
	reader, err := store.Open(t.Context(), meta.BlobID)
	if reader != nil {
		_ = reader.Close()
	}
	if !errors.Is(err, blob.ErrBlobNotFound) {
		t.Fatalf("Open after Close = %v, want ErrBlobNotFound", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
	assertNoSQLiteMetadataFile(t, stateDir)
}

func seedLegacySQLiteBlob(t *testing.T, stateDir string) blob.BlobMeta {
	t.Helper()
	dbPath := filepath.Join(stateDir, "blobmeta.sqlite")
	createdAt := time.Unix(0, 1735689600123456789).UTC()
	shaHex := fmt.Sprintf("%x", sha256.Sum256([]byte(storePDF)))
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	if _, err := legacyDB.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS blobs (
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
		_ = legacyDB.Close()
		t.Fatalf("create legacy blobs table: %v", err)
	}
	meta := blob.BlobMeta{
		BlobID: "legacy-blob", SpacePath: "/legacy", Visibility: domain.VisibilityInternal,
		Filename: "legacy.pdf", Title: "Legacy title", ContentType: "application/pdf",
		MediaCategory: domain.MediaDocument, SizeBytes: int64(len(storePDF)), CreatedAt: createdAt,
	}
	if _, err := legacyDB.ExecContext(context.Background(), `INSERT INTO blobs
		(blob_id, space_path, visibility, filename, title, content_type, media_category, size_bytes, sha256, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		meta.BlobID, meta.SpacePath, string(meta.Visibility), meta.Filename, meta.Title,
		meta.ContentType, meta.MediaCategory, meta.SizeBytes, shaHex, meta.CreatedAt.UnixNano(),
	); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("insert legacy blob row: %v", err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatalf("close legacy sqlite: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "blobs"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "blobs", shaHex), []byte(storePDF), 0o600); err != nil {
		t.Fatal(err)
	}
	return meta
}

func openBlobStoreWithOptions(t *testing.T, opts blob.StoreOptions) blob.BlobStore {
	t.Helper()
	opened, err := blob.OpenStoreWithOptions(t.Context(), opts)
	if err != nil {
		t.Fatalf("OpenStoreWithOptions(backend=%q): %v", opts.Backend, err)
	}
	t.Cleanup(func() {
		if err := opened.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return opened
}

func openPostgresBlobStoreForTest(t *testing.T, stateDir string) (blob.BlobStore, *sql.DB) {
	t.Helper()
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	opened := openBlobStoreWithOptions(t, blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN,
	})
	return opened, db
}

func postgresColumnType(t *testing.T, db *sql.DB, table, column string) string {
	t.Helper()
	var dataType string
	if err := db.QueryRowContext(t.Context(),
		`SELECT data_type FROM information_schema.columns
		 WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`,
		table, column).Scan(&dataType); err != nil {
		t.Fatalf("query PostgreSQL type for %s.%s: %v", table, column, err)
	}
	return dataType
}

func assertNoSQLiteMetadataFile(t *testing.T, stateDir string) {
	t.Helper()
	path := filepath.Join(stateDir, "blobmeta.sqlite")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no %s, stat err = %v", path, err)
	}
}

func uploadViaBlobStage(t *testing.T, store blob.BlobStore, body string, opts blob.UploadOptions) (blob.BlobMeta, error) {
	t.Helper()
	stager, ok := store.(blob.UploadStager)
	if !ok {
		t.Fatal("production blob store does not implement UploadStager")
	}
	stage, err := stager.CreateUploadStage()
	if err != nil {
		t.Fatalf("CreateUploadStage: %v", err)
	}
	if _, err := io.WriteString(stage, body); err != nil {
		_ = stage.Discard()
		t.Fatalf("write stage: %v", err)
	}
	return stager.CommitUploadStage(t.Context(), stage, opts)
}
