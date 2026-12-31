package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/lonegunmanb/erya/internal/domain"
)

type storeUploadStage struct {
	store  *store
	name   string
	file   *os.File
	size   int64
	closed bool
}

func (s *store) CreateUploadStage() (UploadStage, error) {
	name, file, err := s.createTemp()
	if err != nil {
		return nil, err
	}
	return &storeUploadStage{store: s, name: name, file: file}, nil
}

func (u *storeUploadStage) Read(p []byte) (int, error) {
	return u.file.Read(p)
}

func (u *storeUploadStage) Write(p []byte) (int, error) {
	n, err := u.file.Write(p)
	u.size += int64(n)
	return n, err
}

func (u *storeUploadStage) Seek(offset int64, whence int) (int64, error) {
	return u.file.Seek(offset, whence)
}

func (u *storeUploadStage) Close() error {
	if u.closed {
		return nil
	}
	u.closed = true
	return u.file.Close()
}

func (u *storeUploadStage) Discard() error {
	closeErr := u.Close()
	u.store.removeTempBestEffort(u.name)
	return closeErr
}

// CommitUploadStage publishes the staged file in place, avoiding a second full
// copy on the configured volume. The stage is consumed on both success and
// failure.
func (s *store) CommitUploadStage(ctx context.Context, stage UploadStage, opts UploadOptions) (BlobMeta, error) {
	u, ok := stage.(*storeUploadStage)
	if !ok || u == nil || u.store != s {
		return BlobMeta{}, fmt.Errorf("%w: unknown upload stage", domain.ErrInvalidInput)
	}
	if opts.MaxBytes <= 0 {
		return BlobMeta{}, fmt.Errorf("%w: max bytes must be positive", domain.ErrInvalidInput)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := u.finish(); err != nil {
		_ = u.Discard()
		return BlobMeta{}, err
	}
	if u.size > opts.MaxBytes {
		_ = u.Discard()
		return BlobMeta{}, ErrBlobTooLarge
	}
	shaHex, err := s.hashTemp(u.name, u.size)
	if err != nil {
		_ = u.Discard()
		return BlobMeta{}, err
	}
	contentType, category, err := s.sniffTemp(u.name, u.size, opts.Filename)
	if err != nil {
		_ = u.Discard()
		return BlobMeta{}, err
	}
	releaseHash := s.lockHash(shaHex)
	meta, err := s.commitAndInsert(ctx, u.name, shaHex, opts, u.size, contentType, category)
	releaseHash()
	if err != nil {
		_ = u.Discard()
		return BlobMeta{}, err
	}
	return meta, nil
}

func (u *storeUploadStage) finish() error {
	if !u.closed {
		if err := u.file.Sync(); err != nil {
			return fmt.Errorf("blob: sync upload stage: %w", err)
		}
		if err := u.file.Close(); err != nil {
			return fmt.Errorf("blob: close upload stage: %w", err)
		}
		u.closed = true
	}
	return nil
}

func (s *store) hashTemp(tmpName string, size int64) (string, error) {
	s.mu.RLock()
	if s.closed || s.root == nil {
		s.mu.RUnlock()
		return "", errStoreClosed
	}
	probe, err := s.root.Open(tmpName)
	s.mu.RUnlock()
	if err != nil {
		return "", fmt.Errorf("blob: open temp file for hashing: %w", err)
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(hasher, probe)
	closeErr := probe.Close()
	if copyErr != nil {
		return "", fmt.Errorf("blob: hash temp file: %w", copyErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("blob: close temp hash probe: %w", closeErr)
	}
	if written != size {
		return "", errors.New("blob: staged size mismatch")
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
