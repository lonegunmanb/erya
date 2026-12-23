package blob_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
)

func TestQC026_CommitUploadStagePublishesStagedFileInPlace(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	store, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	stager, ok := store.(blob.UploadStager)
	if !ok {
		t.Fatal("production blob store does not implement UploadStager")
	}
	stage, err := stager.CreateUploadStage()
	if err != nil {
		t.Fatal(err)
	}
	data := append([]byte("%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n"), bytes.Repeat([]byte("x"), 1<<20)...)
	if _, err := stage.Write(data); err != nil {
		t.Fatal(err)
	}
	beforeEntries := blobDiskNames(t, state)
	if len(beforeEntries) != 1 {
		t.Fatalf("staging entries = %v, want exactly one temp file", beforeEntries)
	}
	tempPath := filepath.Join(state, "blobs", beforeEntries[0])
	beforeInfo, err := os.Stat(tempPath)
	if err != nil {
		t.Fatal(err)
	}

	meta, err := stager.CommitUploadStage(t.Context(), stage, blob.UploadOptions{
		SpacePath:  "/media",
		Visibility: domain.VisibilityInternal,
		Filename:   "large.pdf",
		Title:      "Large PDF",
		MaxBytes:   50 << 20,
	})
	if err != nil {
		t.Fatalf("CommitUploadStage: %v", err)
	}
	if meta.SizeBytes != int64(len(data)) || meta.ContentType != "application/pdf" {
		t.Fatalf("metadata = %+v", meta)
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	finalPath := filepath.Join(state, "blobs", hash)
	afterInfo, err := os.Stat(finalPath)
	if err != nil {
		t.Fatalf("stat published backing file: %v", err)
	}
	if runtime.GOOS != "windows" && !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("CommitUploadStage copied the staged file instead of publishing it in place")
	}
	if entries := blobDiskNames(t, state); len(entries) != 1 || entries[0] != hash {
		t.Fatalf("entries after commit = %v, want [%s]", entries, hash)
	}
	if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging temp file still present after commit: %v", err)
	}
}

func TestQC026_CommitUploadStageCleansUpRejectedStages(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	store, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	stager := store.(blob.UploadStager)

	stage, err := stager.CreateUploadStage()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stage.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	if _, err := stager.CommitUploadStage(t.Context(), stage, blob.UploadOptions{
		SpacePath: "/media", Filename: "too-big.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 1,
	}); !errors.Is(err, blob.ErrBlobTooLarge) {
		t.Fatalf("oversized stage err = %v, want ErrBlobTooLarge", err)
	}
	if entries := blobDiskNames(t, state); len(entries) != 0 {
		t.Fatalf("oversized stage left residue: %v", entries)
	}

	stage, err = stager.CreateUploadStage()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stage.Write([]byte("not a supported media type")); err != nil {
		t.Fatal(err)
	}
	if _, err := stager.CommitUploadStage(t.Context(), stage, blob.UploadOptions{
		SpacePath: "/media", Filename: "bad.bin", Visibility: domain.VisibilityInternal, MaxBytes: 50 << 20,
	}); !errors.Is(err, blob.ErrUnsupportedMediaType) {
		t.Fatalf("unsupported stage err = %v, want ErrUnsupportedMediaType", err)
	}
	if entries := blobDiskNames(t, state); len(entries) != 0 {
		t.Fatalf("unsupported stage left residue: %v", entries)
	}
}

func blobDiskNames(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
