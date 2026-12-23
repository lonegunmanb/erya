//go:build unix

package blob_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
)

func TestBlobStore_MetadataFilePermissions0600(t *testing.T) {
	oldMask := syscall.Umask(0o022)
	defer syscall.Umask(oldMask)
	state := t.TempDir()
	dbPath := filepath.Join(state, "blobmeta.sqlite")
	store, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	assert0600 := func(path string) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", path, info.Mode().Perm())
		}
	}
	assert0600(dbPath)
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(dbPath + suffix); err == nil {
			assert0600(dbPath + suffix)
		}
	}
	putTestBlob(t, store, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/source", Filename: "private.pdf", Title: "private metadata",
		Visibility: domain.VisibilityPrivate, MaxBytes: 1024,
	})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatal(err)
	}
	reopened, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	assert0600(dbPath)
}
