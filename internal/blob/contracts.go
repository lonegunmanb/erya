// Package blob defines the storage boundary for attachments.
package blob

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
)

var (
	ErrBlobTooLarge         = errors.New("blob: upload exceeds the byte limit")
	ErrUnsupportedMediaType = errors.New("blob: unsupported media type")
	ErrBlobNotFound         = errors.New("blob: not found")
)

// Supported metadata storage backends.
const (
	BackendSQLite   = "sqlite"
	BackendPostgres = "postgresql"
)

// StoreOptions configures attachment metadata persistence and migrations.
// Backend defaults to sqlite when empty, and AutoMigrate defaults to true when
// nil. Binary blob content always stays in <StateDir>/blobs.
type StoreOptions struct {
	StateDir    string
	Backend     string
	PostgresDSN string
	AutoMigrate *bool
}

// BlobMeta describes an attachment in one authorization scope. BlobID identifies
// this attachment. Deduplicated backing bytes can be shared by different IDs.
type BlobMeta struct {
	BlobID        string            `json:"blob_id"`
	SpacePath     string            `json:"space_path"`
	Visibility    domain.Visibility `json:"visibility"`
	Filename      string            `json:"filename"`
	Title         string            `json:"title,omitempty"`
	ContentType   string            `json:"content_type"`
	MediaCategory string            `json:"media_category"`
	SizeBytes     int64             `json:"size_bytes"`
	CreatedAt     time.Time         `json:"created_at"`
}

// UploadOptions carries server-authorized space, visibility, and a positive
// byte limit. Filename is display metadata; a trimmed .txt/.md/.markdown
// extension gates bounded UTF-8 text sniffing once no binary magic matches.
// The store otherwise determines the media type strictly from the bytes.
type UploadOptions struct {
	SpacePath  string
	Visibility domain.Visibility
	Filename   string
	Title      string
	MaxBytes   int64
}

// BlobStore streams attachments. The caller authorizes the upload scope and
// checks Stat metadata before opening a blob for download.
type BlobStore interface {
	Put(ctx context.Context, src io.Reader, opts UploadOptions) (BlobMeta, error)
	Stat(ctx context.Context, blobID string) (BlobMeta, error)
	// Open returns a seekable reader positioned at the start. The caller closes it.
	Open(ctx context.Context, blobID string) (io.ReadSeekCloser, error)
	Close() error
}

// UploadStage is a temporary staging file owned by a BlobStore. Staging under
// the configured blob storage keeps uploads working when the system temp
// directory is unavailable or RAM-backed. Discard removes the staging file.
type UploadStage interface {
	io.ReadWriteSeeker
	Discard() error
}

// UploadStager is implemented by stores that can stage multipart uploads under
// their own root before committing metadata. CommitUploadStage sniffs and
// publishes the same staged file without copying it into a second backing file.
type UploadStager interface {
	CreateUploadStage() (UploadStage, error)
	CommitUploadStage(ctx context.Context, stage UploadStage, opts UploadOptions) (BlobMeta, error)
}
