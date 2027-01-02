package blob

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
	_ "modernc.org/sqlite"
)

var errStoreClosed = errors.New("blob: store is not open")

const blobDBFilename = "blobmeta.sqlite"

type hashGuard struct {
	mu   sync.Mutex
	refs int
}

type store struct {
	mu          sync.RWMutex
	closed      bool
	root        *os.Root
	db          *sql.DB
	blobDir     string
	lockRelease func()
	dialect     pgutil.Dialect

	hashMu sync.Mutex
	hashes map[string]*hashGuard
}

// OpenStore opens the SQLite-backed attachment store rooted at stateDir.
func OpenStore(stateDir string) (BlobStore, error) {
	return OpenStoreWithOptions(context.Background(), StoreOptions{StateDir: stateDir, Backend: BackendSQLite})
}

// OpenStoreWithOptions opens the attachment store using the configured metadata
// backend. Binary blob content remains in <StateDir>/blobs for both backends.
func OpenStoreWithOptions(ctx context.Context, opts StoreOptions) (BlobStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	backend, err := validateStoreOptions(opts)
	if err != nil {
		return nil, err
	}
	autoMigrate := opts.AutoMigrate == nil || *opts.AutoMigrate
	opened, err := openStore(ctx, opts.StateDir, backend, opts.PostgresDSN, autoMigrate)
	if err != nil {
		if backend == BackendPostgres {
			return nil, pgutil.SanitizeError(err, opts.PostgresDSN)
		}
		return nil, err
	}
	return opened, nil
}

func validateStoreOptions(opts StoreOptions) (string, error) {
	if opts.StateDir == "" {
		return "", errors.New("blob: state dir is required")
	}
	backend := opts.Backend
	if backend == "" {
		backend = BackendSQLite
	}
	switch backend {
	case BackendSQLite:
		return backend, nil
	case BackendPostgres:
		if strings.TrimSpace(opts.PostgresDSN) == "" {
			return "", fmt.Errorf("blob: PostgreSQL DSN is required for %s backend", BackendPostgres)
		}
		return backend, nil
	default:
		return "", fmt.Errorf("blob: unsupported backend %q", opts.Backend)
	}
}

func openStore(ctx context.Context, stateDir, backend, dsn string, autoMigrate bool) (BlobStore, error) {
	if err := os.MkdirAll(stateDir, 0o750); err != nil {
		return nil, fmt.Errorf("blob: create state dir: %w", err)
	}
	lockRelease, err := acquireStoreLock(stateDir)
	if err != nil {
		return nil, err
	}
	releaseLock := true
	defer func() {
		if releaseLock {
			lockRelease()
		}
	}()
	blobDir := filepath.Join(stateDir, "blobs")
	if err := os.MkdirAll(blobDir, 0o750); err != nil {
		return nil, fmt.Errorf("blob: create blob dir: %w", err)
	}
	root, err := os.OpenRoot(blobDir)
	if err != nil {
		return nil, fmt.Errorf("blob: open blob root: %w", err)
	}
	releaseRoot := true
	defer func() {
		if releaseRoot {
			_ = root.Close()
		}
	}()
	var (
		db      *sql.DB
		dialect pgutil.Dialect
	)
	if backend == BackendPostgres {
		dialect = pgutil.DialectPostgres
		db, err = openPostgresMetadataDB(ctx, dsn, autoMigrate)
	} else {
		dialect = pgutil.DialectSQLite
		db, err = openSQLiteMetadataDB(ctx, stateDir, autoMigrate)
	}
	if err != nil {
		return nil, err
	}
	releaseRoot = false
	releaseLock = false
	return &store{
		root: root, db: db, blobDir: blobDir, lockRelease: lockRelease,
		dialect: dialect,
		hashes:  make(map[string]*hashGuard),
	}, nil
}

func openSQLiteMetadataDB(ctx context.Context, stateDir string, autoMigrate bool) (*sql.DB, error) {
	dbPath := filepath.Join(stateDir, blobDBFilename)
	if !autoMigrate {
		if _, err := os.Stat(dbPath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, dbmigrate.ErrSchemaNotInitialized
			}
			return nil, fmt.Errorf("blob: stat metadata database: %w", err)
		}
	}
	if err := ensurePrivateFile(dbPath); err != nil {
		return nil, fmt.Errorf("blob: prepare metadata database: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("blob: open metadata database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 5000`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("blob: configure metadata database: %w", err)
	}
	if err := migrateMetadataDB(ctx, db, pgutil.DialectSQLite, autoMigrate); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("blob: initialize metadata schema: %w", err)
	}
	if err := tightenSQLiteSidecars(dbPath); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("blob: secure metadata database: %w", err)
	}
	return db, nil
}

func openPostgresMetadataDB(ctx context.Context, dsn string, autoMigrate bool) (*sql.DB, error) {
	db, err := pgutil.OpenDB(ctx, dsn, pgutil.PoolOptions{})
	if err != nil {
		return nil, fmt.Errorf("blob: open metadata database: %w", err)
	}
	if err := migrateMetadataDB(ctx, db, pgutil.DialectPostgres, autoMigrate); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("blob: initialize metadata schema: %w", err)
	}
	return db, nil
}

func migrateMetadataDB(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, autoMigrate bool) error {
	migrations := Migrations()
	if autoMigrate {
		_, err := dbmigrate.Migrate(ctx, db, dialect, dbmigrate.ComponentBlob, migrations, dbmigrate.MigrateOptions{})
		return err
	}
	return dbmigrate.CheckReady(ctx, db, dialect, dbmigrate.ComponentBlob, migrations)
}

func ensurePrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("metadata path %q is not a regular file", path)
		}
		if info.Mode().Perm() != 0o600 {
			if err := os.Chmod(path, 0o600); err != nil {
				return err
			}
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path is a metadata file inside the managed store directory
	if err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func tightenSQLiteSidecars(dbPath string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sidecar := dbPath + suffix
		info, err := os.Lstat(sidecar)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := fileChmod(sidecar, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func fileChmod(path string, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // path is a validated metadata file or SQLite sidecar inside the store directory
	if err != nil {
		return err
	}
	chmodErr := file.Chmod(mode)
	closeErr := file.Close()
	if chmodErr != nil {
		return chmodErr
	}
	return closeErr
}

func (s *store) Put(ctx context.Context, src io.Reader, opts UploadOptions) (BlobMeta, error) {
	if err := s.validatePut(src, opts); err != nil {
		return BlobMeta{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tmpName, tmpFile, err := s.createTemp()
	if err != nil {
		return BlobMeta{}, err
	}
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			s.removeTempBestEffort(tmpName)
		}
	}()
	written, shaHex, err := writeUploadTemp(tmpFile, src, opts.MaxBytes)
	if err != nil {
		return BlobMeta{}, err
	}
	contentType, category, err := s.sniffTemp(tmpName, written, opts.Filename)
	if err != nil {
		return BlobMeta{}, err
	}
	releaseHash := s.lockHash(shaHex)
	meta, err := s.commitAndInsert(ctx, tmpName, shaHex, opts, written, contentType, category)
	releaseHash()
	if err != nil {
		return BlobMeta{}, err
	}
	cleanupTemp = false
	return meta, nil
}

func (s *store) commitAndInsert(
	ctx context.Context,
	tmpName string,
	shaHex string,
	opts UploadOptions,
	written int64,
	contentType string,
	category string,
) (BlobMeta, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.root == nil || s.db == nil {
		return BlobMeta{}, errStoreClosed
	}
	newlyStored, err := commitBackingFile(s.root, tmpName, shaHex)
	if err != nil {
		return BlobMeta{}, err
	}
	id, err := randomHex(16)
	if err != nil {
		if newlyStored {
			_ = s.root.Remove(shaHex)
		}
		return BlobMeta{}, err
	}
	meta := BlobMeta{
		BlobID:        id,
		SpacePath:     opts.SpacePath,
		Visibility:    opts.Visibility,
		Filename:      opts.Filename,
		Title:         opts.Title,
		ContentType:   contentType,
		MediaCategory: category,
		SizeBytes:     written,
		CreatedAt:     time.Now().UTC(),
	}
	if err := insertMetadata(ctx, s.db, s.dialect, meta, shaHex); err != nil {
		if newlyStored {
			_ = s.root.Remove(shaHex)
		}
		return BlobMeta{}, err
	}
	return meta, nil
}

func (s *store) lockHash(shaHex string) func() {
	s.hashMu.Lock()
	guard := s.hashes[shaHex]
	if guard == nil {
		guard = &hashGuard{}
		s.hashes[shaHex] = guard
	}
	guard.refs++
	s.hashMu.Unlock()
	guard.mu.Lock()
	return func() {
		guard.mu.Unlock()
		s.hashMu.Lock()
		guard.refs--
		if guard.refs == 0 {
			delete(s.hashes, shaHex)
		}
		s.hashMu.Unlock()
	}
}

func (s *store) validatePut(src io.Reader, opts UploadOptions) error {
	if s == nil {
		return errStoreClosed
	}
	if src == nil {
		return fmt.Errorf("%w: nil source", domain.ErrInvalidInput)
	}
	if opts.MaxBytes <= 0 {
		return fmt.Errorf("%w: max bytes must be positive", domain.ErrInvalidInput)
	}
	s.mu.RLock()
	closed := s.closed || s.root == nil || s.db == nil
	s.mu.RUnlock()
	if closed {
		return errStoreClosed
	}
	return nil
}

func writeUploadTemp(tmpFile *os.File, src io.Reader, maxBytes int64) (int64, string, error) {
	hasher := sha256.New()
	limited := &io.LimitedReader{R: src, N: maxBytes + 1}
	written, copyErr := io.Copy(tmpFile, io.TeeReader(limited, hasher))
	if copyErr != nil {
		_ = tmpFile.Close()
		return 0, "", copyErr
	}
	if written > maxBytes {
		_ = tmpFile.Close()
		return 0, "", ErrBlobTooLarge
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return 0, "", fmt.Errorf("blob: sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return 0, "", fmt.Errorf("blob: close temp file: %w", err)
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

func (s *store) sniffTemp(tmpName string, written int64, filename string) (string, string, error) {
	s.mu.RLock()
	if s.closed || s.root == nil {
		s.mu.RUnlock()
		return "", "", errStoreClosed
	}
	probe, err := s.root.Open(tmpName)
	s.mu.RUnlock()
	if err != nil {
		return "", "", fmt.Errorf("blob: open temp file for sniffing: %w", err)
	}
	contentType, category, sniffErr := sniffContent(probe, written, filename)
	closeErr := probe.Close()
	if sniffErr != nil {
		if errors.Is(sniffErr, ErrUnsupportedMediaType) {
			return "", "", ErrUnsupportedMediaType
		}
		return "", "", sniffErr
	}
	if closeErr != nil {
		return "", "", fmt.Errorf("blob: close temp probe: %w", closeErr)
	}
	return contentType, category, nil
}

func insertMetadata(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, meta BlobMeta, shaHex string) error {
	query := pgutil.Rebind(dialect, `INSERT INTO blobs
		(blob_id, space_path, visibility, filename, title, content_type, media_category, size_bytes, sha256, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := db.ExecContext(ctx, query,
		meta.BlobID, meta.SpacePath, string(meta.Visibility), meta.Filename, meta.Title,
		meta.ContentType, meta.MediaCategory, meta.SizeBytes, shaHex, meta.CreatedAt.UnixNano(),
	)
	if err != nil {
		return fmt.Errorf("blob: persist metadata: %w", err)
	}
	return nil
}

func commitBackingFile(root *os.Root, tmpName, shaHex string) (bool, error) {
	if _, err := root.Stat(shaHex); err == nil {
		if err := root.Remove(tmpName); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("blob: remove duplicate temp file: %w", err)
		}
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("blob: stat backing file: %w", err)
	}
	if err := root.Rename(tmpName, shaHex); err != nil {
		return false, fmt.Errorf("blob: commit backing file: %w", err)
	}
	return true, nil
}

func (s *store) createTemp() (string, *os.File, error) {
	for range 16 {
		name, err := randomHex(12)
		if err != nil {
			return "", nil, err
		}
		tmpName := "tmp-" + name
		s.mu.RLock()
		if s.closed || s.root == nil {
			s.mu.RUnlock()
			return "", nil, errStoreClosed
		}
		file, err := s.root.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		s.mu.RUnlock()
		if err == nil {
			return tmpName, file, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", nil, fmt.Errorf("blob: create temp file: %w", err)
		}
	}
	return "", nil, errors.New("blob: exhausted temp file names")
}

func (s *store) removeTempBestEffort(tmpName string) {
	if s == nil {
		return
	}
	s.mu.RLock()
	if !s.closed && s.root != nil {
		_ = s.root.Remove(tmpName)
		s.mu.RUnlock()
		return
	}
	s.mu.RUnlock()
	if s.blobDir != "" {
		_ = os.Remove(filepath.Join(s.blobDir, tmpName))
	}
}

func (s *store) Stat(ctx context.Context, blobID string) (BlobMeta, error) {
	if s == nil || blobID == "" {
		return BlobMeta{}, ErrBlobNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.db == nil {
		return BlobMeta{}, ErrBlobNotFound
	}
	meta, _, err := lookupMetadata(ctx, s.db, s.dialect, blobID)
	return meta, err
}

func lookupMetadata(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, blobID string) (BlobMeta, string, error) {
	var meta BlobMeta
	var visibility, shaHex string
	var createdNs int64
	query := pgutil.Rebind(dialect, `SELECT blob_id, space_path, visibility, filename, title,
		content_type, media_category, size_bytes, sha256, created_at_ns
		FROM blobs WHERE blob_id = ?`)
	err := db.QueryRowContext(ctx, query, blobID).Scan(
		&meta.BlobID, &meta.SpacePath, &visibility, &meta.Filename, &meta.Title,
		&meta.ContentType, &meta.MediaCategory, &meta.SizeBytes, &shaHex, &createdNs,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return BlobMeta{}, "", ErrBlobNotFound
		}
		return BlobMeta{}, "", fmt.Errorf("blob: read metadata: %w", err)
	}
	meta.Visibility = domain.Visibility(visibility)
	meta.CreatedAt = time.Unix(0, createdNs).UTC()
	return meta, shaHex, nil
}

func (s *store) Open(ctx context.Context, blobID string) (io.ReadSeekCloser, error) {
	if s == nil || blobID == "" {
		return nil, ErrBlobNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.root == nil || s.db == nil {
		return nil, ErrBlobNotFound
	}
	_, shaHex, err := lookupMetadata(ctx, s.db, s.dialect, blobID)
	if err != nil {
		return nil, err
	}
	file, err := s.root.Open(shaHex)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrBlobNotFound
		}
		return nil, fmt.Errorf("blob: open backing file: %w", err)
	}
	return file, nil
}

func (s *store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var errs []error
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			errs = append(errs, err)
		}
		s.db = nil
	}
	if s.root != nil {
		if err := s.root.Close(); err != nil {
			errs = append(errs, err)
		}
		s.root = nil
	}
	if s.lockRelease != nil {
		s.lockRelease()
		s.lockRelease = nil
	}
	return errors.Join(errs...)
}

func randomHex(numBytes int) (string, error) {
	const maxRandomHexBytes = 1024
	if numBytes <= 0 || numBytes > maxRandomHexBytes {
		return "", fmt.Errorf("blob: invalid random byte length %d", numBytes)
	}
	buf := make([]byte, min(numBytes, maxRandomHexBytes))
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("blob: read random bytes: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
